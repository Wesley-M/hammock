package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// Rules describe how to resume playback on each streaming site. They live in
// services.json so a site redesign is a data fix, not a new build: the agent
// refreshes them from the repo and falls back to the embedded copy.

//go:embed services.json
var embeddedRules []byte

const rulesURL = "https://raw.githubusercontent.com/Wesley-M/hammock/main/services.json"

type Step struct {
	Op       string  `json:"op"`             // profile | rail | click | clickText | goto | sleep | key
	Text     string  `json:"text,omitempty"` // regex (rail heading, clickText label)
	Link     string  `json:"link,omitempty"` // regex the tile's href must match (rail)
	Nav      bool    `json:"nav,omitempty"`
	Open     string  `json:"open,omitempty"`     // rail: address to load instead, with $1 from the link pattern's first group      // rail: navigate to the tile's href instead of clicking it
	Selector string  `json:"selector,omitempty"` // css (click)
	URL      string  `json:"url,omitempty"`      // goto
	Key      string  `json:"key,omitempty"`      // key
	Timeout  float64 `json:"timeout,omitempty"`  // seconds
	Optional bool    `json:"optional,omitempty"` // failing this step is not an error
}

type Service struct {
	ID                string      `json:"id"`
	Name              string      `json:"name"`
	Color             string      `json:"color"`
	Glyph             string      `json:"glyph,omitempty"` // letter drawn on the icon
	Icon              *IconColors `json:"icon,omitempty"`
	Home              string      `json:"home"`
	Domains           []string    `json:"domains,omitempty"` // the service's own sites
	AndroidPackage    string      `json:"androidPackage,omitempty"`
	UserAgent         string      `json:"userAgent,omitempty"`
	Seek              string      `json:"seek,omitempty"` // video | netflix | keys
	FullscreenKey     string      `json:"fullscreenKey,omitempty"`
	Cast              bool        `json:"cast,omitempty"`     // playback is started from the phone app (YouTube)
	NoSettle          bool        `json:"noSettle,omitempty"` // skip the wait for the phone's position save
	Steps             []Step      `json:"steps"`
	ResumeText        string      `json:"resumeText,omitempty"`
	SkipText          string      `json:"skipText,omitempty"`
	NextText          string      `json:"nextText,omitempty"`
	StillWatchingText string      `json:"stillWatchingText,omitempty"`
}

// IconColors are the home-screen icon's screen and letter colours.
type IconColors struct {
	Screen string `json:"screen"`
	Ink    string `json:"ink"`
}

type Rules struct {
	Version  int       `json:"version"`
	Services []Service `json:"services"`
}

func (r *Rules) Get(id string) (Service, bool) {
	for _, s := range r.Services {
		if s.ID == id {
			return s, true
		}
	}
	return Service{}, false
}

func parseRules(b []byte) (*Rules, error) {
	var r Rules
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if len(r.Services) == 0 {
		return nil, fmt.Errorf("no services")
	}
	seen := map[string]bool{}
	for _, s := range r.Services {
		if s.ID == "" || s.Name == "" || s.Home == "" {
			return nil, fmt.Errorf("service %q: id, name and home are required", s.ID)
		}
		if !regexp.MustCompile(`^[a-z0-9]+$`).MatchString(s.ID) {
			return nil, fmt.Errorf("service id %q must be lowercase letters and digits", s.ID)
		}
		if seen[s.ID] {
			return nil, fmt.Errorf("duplicate service %q", s.ID)
		}
		seen[s.ID] = true
		pats := []string{s.ResumeText, s.SkipText, s.NextText, s.StillWatchingText}
		for _, st := range s.Steps {
			switch st.Op {
			case "profile", "rail", "click", "clickText", "goto", "sleep", "key":
			default:
				return nil, fmt.Errorf("service %q: unknown step %q", s.ID, st.Op)
			}
			pats = append(pats, st.Text, st.Link)
		}
		for _, p := range pats {
			if _, err := regexp.Compile(p); err != nil {
				return nil, fmt.Errorf("service %q: bad pattern %q: %v", s.ID, p, err)
			}
		}
	}
	return &r, nil
}

// RuleStore holds the active rules and keeps them fresh.
type RuleStore struct {
	mu     sync.RWMutex
	rules  *Rules
	source string
	cache  string
}

func NewRuleStore(dataDir string) *RuleStore {
	rs := &RuleStore{cache: filepath.Join(dataDir, "services.json")}
	rs.rules, _ = parseRules(embeddedRules)
	rs.source = "built-in"
	// A services.json next to the data dir overrides everything (local tweaks);
	// otherwise use the cached download when it is at least as new.
	if b, err := os.ReadFile(filepath.Join(dataDir, "services.local.json")); err == nil {
		if r, err := parseRules(b); err == nil {
			rs.rules, rs.source = r, "services.local.json"
			rs.cache = ""
		}
	} else if b, err := os.ReadFile(rs.cache); err == nil {
		if r, err := parseRules(b); err == nil && r.Version >= rs.rules.Version {
			rs.rules, rs.source = r, "downloaded"
		}
	}
	return rs
}

func (rs *RuleStore) Rules() *Rules {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return rs.rules
}

func (rs *RuleStore) Source() string {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return fmt.Sprintf("v%d (%s)", rs.rules.Version, rs.source)
}

// Refresh downloads the latest rules. Failures are silent: the repo may be
// private or the PC offline, and the current rules keep working.
func (rs *RuleStore) Refresh() {
	if rs.cache == "" {
		return
	}
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Get(rulesURL)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return
	}
	r, err := parseRules(b)
	if err != nil {
		return
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if r.Version < rs.rules.Version {
		return
	}
	rs.rules, rs.source = r, "downloaded"
	_ = os.WriteFile(rs.cache, b, 0o644)
}

func (rs *RuleStore) RefreshLoop() {
	for {
		rs.Refresh()
		time.Sleep(6 * time.Hour)
	}
}
