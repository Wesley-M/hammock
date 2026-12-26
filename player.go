package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed web/inject.js
var injectJS string

// VideoState is what the page reports about its main <video>.
type VideoState struct {
	Has    bool    `json:"has"`
	T      float64 `json:"t"`
	D      float64 `json:"d"`
	Paused bool    `json:"paused"`
	Vol    float64 `json:"vol"`
	Muted  bool    `json:"muted"`
	Ended  bool    `json:"ended"`
	Big    bool    `json:"big"`
	URL    string  `json:"url"`
	Title  string  `json:"title"`
}

// State is what the remote page shows.
type State struct {
	Service     string      `json:"service"`
	ServiceName string      `json:"serviceName"`
	Phase       string      `json:"phase"` // idle | waking | opening | finding | starting | playing | ready | error
	Message     string      `json:"message"`
	Cast        bool        `json:"cast"`
	ResumedAt   float64     `json:"resumedAt"` // seconds, -1 when unknown
	SleepAt     int64       `json:"sleepAt"`   // unix seconds, 0 when no timer
	Volume      int         `json:"volume"`    // 0-100, -1 when unknown
	Muted       bool        `json:"muted"`
	Video       *VideoState `json:"video,omitempty"`
	Full        bool        `json:"full"`               // the page is in full screen
	Profiles    []string    `json:"profiles,omitempty"` // phase "who": the names to choose from
	Hidden      bool        `json:"hidden"`             // the quick way out was pressed: paused, muted, minimized
	Guard       bool        `json:"guard"`              // pop-ups and redirects are being blocked
	Notice      string      `json:"notice,omitempty"`   // something just happened worth a line on the phone
	NoticeAt    int64       `json:"noticeAt,omitempty"`
}

// Cmd is one button press on the remote.
type Cmd struct {
	Name string  `json:"cmd"`
	Arg  float64 `json:"arg"`
	Key  string  `json:"key"`
	X    float64 `json:"x"` // tap and scroll: where, as a fraction of the page
	Y    float64 `json:"y"`
	Text string  `json:"text"`
}

// webCmds act on any page, not only on a player, so only paired phones
// may send them.
var webCmds = map[string]bool{"tap": true, "scroll": true, "text": true, "nav": true, "move": true, "click": true, "wheel": true}

// Controller is what the HTTP server needs; Player is the real one.
type Controller interface {
	Launch(id string) error
	Command(c Cmd) error
	State() State
}

type point struct {
	Found bool    `json:"found"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Href  string  `json:"href"`
	Heads int     `json:"heads"`
}

type Player struct {
	cfg   *Config
	rules *RuleStore

	mu           sync.Mutex
	svc          Service
	phase        string
	msg          string
	resumedAt    float64
	userPaused   bool
	launchCancel context.CancelFunc
	launchedAt   time.Time
	viewW, viewH float64 // page size at the last Shot
	curX, curY   float64 // the pointer drawn on the page
	curSet       bool
	who          []string // names on a "Who's watching?" screen
	hidden       bool     // the quick way out is on
	hidMuted     bool     // ...and it was Hammock that muted the PC
	guard        bool     // block pop-ups (and, once something plays, redirects)
	guardStrict  bool
	guardOff     bool // the user switched protection off for this page
	notice       string
	noticeAt     time.Time
	full         bool // the page is in full screen
	fullAt       time.Time

	volMu    sync.Mutex
	vol      int
	volMuted bool
	volKnown bool
	volBusy  bool
	volAt    time.Time
	volSetAt time.Time

	br           Browser
	hub          *ExtHub
	videoFrame   frame // where the video is when it isn't the top page
	lastFrameTry time.Time
	sleepTimer   *time.Timer
	sleepAt      time.Time
	cached       *VideoState
	cachedAt     time.Time
}

func NewPlayer(cfg *Config, rules *RuleStore) *Player {
	p := &Player{cfg: cfg, rules: rules, phase: "idle", resumedAt: -1, hub: newExtHub(cfg.DataDir)}
	p.hub.onConnect = p.resume
	go p.watchdog()
	return p
}

func (p *Player) setPhase(phase, msg string) {
	p.mu.Lock()
	p.phase, p.msg = phase, msg
	p.mu.Unlock()
	log.Printf("phase=%s %s", phase, msg)
}

// ---- the browser ----

// live returns the open browser window, or nil.
func (p *Player) live() Browser {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.br != nil && p.br.Alive() {
		return p.br
	}
	return nil
}

// browser returns the open window or prepares a new one. By default that is
// the PC's everyday Chrome, driven through the Hammock extension, because it
// is already signed in everywhere. Tests and "ownWindow" use a separate one.
func (p *Player) browser() Browser {
	if b := p.live(); b != nil {
		return b
	}
	var b Browser
	if p.cfg.Headless || p.cfg.OwnWindow {
		b = &windowBrowser{cfg: p.cfg}
	} else {
		b = &extBrowser{hub: p.hub, cfg: p.cfg}
	}
	p.mu.Lock()
	p.br, p.videoFrame = b, ""
	p.viewW, p.viewH, p.curSet = 0, 0, false
	p.mu.Unlock()
	return b
}

func (p *Player) shutdownBrowser() {
	p.mu.Lock()
	b := p.br
	p.br, p.videoFrame, p.cached = nil, "", nil
	p.mu.Unlock()
	if b != nil {
		b.Close()
	}
}

// eval runs one of the inject.js helpers in the page and decodes its result.
// The helpers stay in the page once loaded, so most calls send one short line.
func (p *Player) eval(b Browser, f frame, expr string, out any) error {
	var raw json.RawMessage
	if err := b.Eval(f, `typeof __h === "undefined" ? "__h?" : (`+expr+`)`, &raw); err != nil {
		return err
	}
	if string(raw) == `"__h?"` {
		raw = nil
		if err := b.Eval(f, injectJS+"\n"+expr, &raw); err != nil {
			return err
		}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func js(fn string, args ...any) string {
	s := "__h." + fn + "("
	for i, a := range args {
		b, _ := json.Marshal(a)
		if i > 0 {
			s += ","
		}
		s += string(b)
	}
	return s + ")"
}

// ---- video state (top page first, then cross-site iframes) ----

func (p *Player) videoState(b Browser) (frame, VideoState) {
	p.mu.Lock()
	vf := p.videoFrame
	p.mu.Unlock()
	var top VideoState
	if vf != "" {
		var st VideoState
		if err := p.eval(b, vf, js("state"), &st); err == nil && st.Has {
			return vf, st
		}
	}
	if err := p.eval(b, "", js("state"), &top); err == nil && top.Has {
		p.mu.Lock()
		p.videoFrame = ""
		p.mu.Unlock()
		return "", top
	}
	// Some players live in an iframe from another site, which Chrome runs
	// separately. Looking is slowish, so do it at most every 3s.
	p.mu.Lock()
	tooSoon := time.Since(p.lastFrameTry) < 3*time.Second
	if !tooSoon {
		p.lastFrameTry = time.Now()
	}
	p.mu.Unlock()
	if tooSoon {
		return "", top
	}
	for _, f := range b.Frames() {
		var st VideoState
		if err := p.eval(b, f, js("state"), &st); err == nil && st.Has {
			st.Title, st.URL = top.Title, top.URL
			st.Big = true
			p.mu.Lock()
			p.videoFrame = f
			p.mu.Unlock()
			return f, st
		}
	}
	return "", top
}

// ---- launching ----

func (p *Player) Launch(id string) error {
	svc, ok := p.rules.Rules().Get(id)
	if !ok {
		return fmt.Errorf("unknown service %q", id)
	}
	p.start(svc)
	return nil
}

// webAddress turns what was typed into an address: a link as it is, a bare
// site name with https, anything else as a search.
func webAddress(typed string) (string, error) {
	typed = strings.TrimSpace(typed)
	if typed == "" {
		return "", errors.New("Type an address or something to search for")
	}
	if strings.Contains(typed, "://") {
		u, err := url.Parse(typed)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", errors.New("Only web addresses can be opened")
		}
		return u.String(), nil
	}
	if !strings.ContainsAny(typed, " \t") && strings.Contains(typed, ".") {
		if u, err := url.Parse("https://" + typed); err == nil && u.Host != "" {
			return u.String(), nil
		}
	}
	return "https://www.google.com/search?q=" + url.QueryEscape(typed), nil
}

// The session is written down so an agent that restarts (an update, a crash)
// picks up the window it had instead of forgetting what is playing.
func (p *Player) sessionFile() string { return filepath.Join(p.cfg.DataDir, "session.json") }

func (p *Player) saveSession(svc *Service) {
	if p.cfg.Headless {
		return
	}
	if svc == nil {
		_ = os.Remove(p.sessionFile())
		return
	}
	b, _ := json.Marshal(svc)
	_ = os.WriteFile(p.sessionFile(), b, 0o600)
}

// serviceFor recognises a known service by a page's address, so a taken-over
// Netflix tab gets Netflix's controls. Anything else is a plain web page.
func (p *Player) serviceFor(address, title string) Service {
	if u, err := url.Parse(address); err == nil {
		host := strings.ToLower(u.Hostname())
		for _, s := range p.rules.Rules().Services {
			if s.Cast {
				continue
			}
			for _, d := range s.Domains {
				if host == d || strings.HasSuffix(host, "."+d) {
					return s
				}
			}
		}
	}
	if title == "" {
		title = "Web page"
	}
	return Service{ID: "web", Name: title, Home: address, NoSettle: true}
}

// takeOver points the player at a tab the extension is now attached to.
func (p *Player) takeOver(b *extBrowser, svc Service) {
	p.mu.Lock()
	if p.launchCancel != nil {
		p.launchCancel()
	}
	p.br, p.videoFrame, p.cached = b, "", nil
	p.viewW, p.viewH, p.curSet = 0, 0, false
	p.svc, p.msg, p.resumedAt, p.userPaused = svc, "", -1, false
	p.phase = "ready"
	if svc.ID != "web" && !svc.Cast {
		p.phase = "playing"
	}
	p.mu.Unlock()
	p.saveSession(&svc)
	b.onNotice = p.note
	p.mu.Lock()
	p.guardOff, p.guard, p.guardStrict = false, false, false
	p.mu.Unlock()
	go p.applyGuard(b, false)
	log.Printf("phase=%s took over %s", p.phase, svc.Name)
}

// Page is the address and title of the page that is open, if any.
func (p *Player) Page() (address, title string) {
	b := p.live()
	if b == nil {
		return "", ""
	}
	var r struct{ URL, Title string }
	_ = b.Eval("", `({URL: location.href, Title: document.title})`, &r)
	return r.URL, r.Title
}

// DevEval runs a script in the open page (dev mode).
func (p *Player) DevEval(expr string) (json.RawMessage, error) {
	b := p.live()
	if b == nil {
		return nil, errors.New("nothing is open")
	}
	var raw json.RawMessage
	err := p.eval(b, "", expr, &raw)
	return raw, err
}

// Tabs lists the pages open in the PC's Chrome.
func (p *Player) Tabs() ([]TabInfo, error) { return p.hub.tabs() }

// Adopt takes control of one of those tabs.
func (p *Player) Adopt(tab int) error {
	old := p.live()
	b := &extBrowser{hub: p.hub, cfg: p.cfg}
	title, address, _, err := b.attachTo(extCmd{Op: "adopt", Tab: tab})
	if err != nil {
		return fmt.Errorf("Couldn't take over that tab: %v", err)
	}
	if ob, ok := old.(*extBrowser); ok && ob != nil {
		ob.mu.Lock()
		ob.open = false // the extension already let the old tab go
		ob.mu.Unlock()
	}
	p.takeOver(b, p.serviceFor(address, title))
	return nil
}

// resume runs when the extension connects: if it still holds a tab from
// before this agent started, carry on with it.
func (p *Player) resume() {
	if cur, ok := p.live().(*extBrowser); ok {
		// Back after a gap: make sure the tab didn't close meanwhile.
		if _, _, open, err := cur.attachTo(extCmd{Op: "status"}); err == nil && !open {
			cur.mu.Lock()
			cur.open = false
			cur.mu.Unlock()
		}
		return
	}
	if p.live() != nil || p.cfg.Headless || p.cfg.OwnWindow {
		return
	}
	raw, err := os.ReadFile(p.sessionFile())
	if err != nil {
		return
	}
	var svc Service
	if json.Unmarshal(raw, &svc) != nil || svc.ID == "" {
		return
	}
	b := &extBrowser{hub: p.hub, cfg: p.cfg}
	if _, _, open, err := b.attachTo(extCmd{Op: "status"}); err != nil || !open {
		if err == nil {
			p.saveSession(nil)
		}
		return
	}
	if p.live() == nil {
		p.takeOver(b, svc)
	}
}

func vfNow(p *Player) frame {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.videoFrame
}

// applyGuard tells the extension how protective to be. Web pages and tabs
// that were taken over are guarded; the big services are left alone.
func (p *Player) applyGuard(b Browser, strict bool) {
	g, ok := b.(interface{ Guard(on, strict bool) error })
	if !ok {
		return
	}
	p.mu.Lock()
	on := p.svc.ID == "web" && !p.guardOff
	p.mu.Unlock()
	if err := g.Guard(on, strict); err != nil {
		return
	}
	p.mu.Lock()
	p.guard, p.guardStrict = on, on && strict
	p.mu.Unlock()
}

func (p *Player) note(kind, host string) {
	msg := "Closed a pop-up"
	if kind == "redirect" {
		msg = "Stopped the page from being sent elsewhere"
	}
	if host != "" {
		msg += " (" + host + ")"
	}
	log.Print(msg)
	p.mu.Lock()
	p.notice, p.noticeAt = msg, time.Now()
	p.mu.Unlock()
}

// setFull puts the player in full screen, or takes it out. Chrome only lets
// a page do that right after someone touched the PC itself, so asking the
// page is tried first and, when Chrome says no, the whole window goes full
// screen and the player is stretched over the page instead. That second way
// needs nobody at the PC.
func (p *Player) setFull(b Browser, on bool) bool {
	win, hasWin := b.(interface {
		Focus()
		WindowFull(on bool) error
	})
	if hasWin && on {
		win.Focus()
	}
	_ = p.eval(b, "", "true", nil) // makes sure the helpers are in the page
	var done bool
	if !on {
		_ = b.Eval("", `Promise.resolve(`+js("full", false)+`)`, nil)
		_ = b.Eval("", js("fill", false), nil)
		if hasWin && !p.cfg.Kiosk {
			_ = win.WindowFull(false)
		}
		done = true
	} else if _ = b.Eval("", `Promise.resolve(`+js("full", true)+`)`, &done); !done && hasWin {
		if err := win.WindowFull(true); err == nil {
			_ = b.Eval("", js("fill", true), &done)
		} else {
			log.Printf("full screen: %v", err)
		}
	}
	if done {
		p.mu.Lock()
		p.full, p.fullAt = on, time.Now()
		p.mu.Unlock()
	}
	return done
}

// OpenWeb shows any web page on the PC, to be driven from the phone.
func (p *Player) OpenWeb(typed string) error {
	addr, err := webAddress(typed)
	if err != nil {
		return err
	}
	p.start(Service{ID: "web", Name: "Web page", Home: addr, NoSettle: true})
	return nil
}

func (p *Player) start(svc Service) {
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	if p.launchCancel != nil {
		p.launchCancel()
	}
	p.launchCancel = cancel
	defer p.saveSession(&svc)
	p.svc, p.phase, p.msg = svc, "waking", ""
	p.resumedAt, p.userPaused, p.cached = -1, false, nil
	p.mu.Unlock()
	go func() {
		defer cancel()
		if err := p.doLaunch(ctx, svc); err != nil && ctx.Err() == nil {
			var who *whoError
			if errors.As(err, &who) {
				p.mu.Lock()
				p.who = who.names
				p.mu.Unlock()
				p.setPhase("who", "")
				return
			}
			p.setPhase("error", err.Error())
		}
	}()
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (p *Player) doLaunch(ctx context.Context, svc Service) error {
	platWake()
	hasRail := false
	for _, st := range svc.Steps {
		hasRail = hasRail || st.Op == "rail"
	}
	p.mu.Lock()
	p.launchedAt = time.Now()
	p.mu.Unlock()
	if !svc.NoSettle && !hasRail && p.cfg.SettleSeconds > 0 {
		// Give the phone app time to save where you stopped.
		if !sleepCtx(ctx, time.Duration(p.cfg.SettleSeconds*float64(time.Second))) {
			return nil
		}
	}
	p.setPhase("opening", "")
	b := p.browser()
	if eb, ok := b.(*extBrowser); ok {
		eb.private = svc.ID == "web" // nothing to be signed in to, so leave no trace
	}
	if err := b.Open(svc.UserAgent, svc.Home); err != nil {
		return err
	}
	platWake()
	if ctx.Err() != nil {
		return nil
	}

	p.setPhase("finding", "")
	for _, st := range svc.Steps {
		if err := p.runStep(ctx, b, svc, st); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if st.Optional {
				continue
			}
			return err
		}
	}
	if svc.Cast {
		p.setPhase("ready", "Open the "+svc.Name+" app on your phone and cast to the PC.")
		return nil
	}
	if svc.ID == "web" {
		if eb, ok := b.(*extBrowser); ok {
			eb.onNotice = p.note
		}
		p.mu.Lock()
		p.guardOff, p.guard, p.guardStrict = false, false, false
		p.mu.Unlock()
		p.applyGuard(b, false)
		p.setPhase("ready", "")
		return nil
	}

	p.setPhase("starting", "")
	st, err := p.waitVideo(ctx, b, svc, 45*time.Second)
	if err != nil {
		return err
	}
	// It is playing on the big screen: fill it.
	if !p.setFull(b, true) && svc.FullscreenKey != "" {
		_ = b.Key(svc.FullscreenKey)
	}
	p.mu.Lock()
	p.resumedAt = st.T
	p.mu.Unlock()
	p.setPhase("playing", "")
	return nil
}

func stepTimeout(st Step, def float64) time.Duration {
	t := st.Timeout
	if t <= 0 {
		t = def
	}
	return time.Duration(t * float64(time.Second))
}

// poll calls find until it reports a hit or the timeout passes.
func (p *Player) poll(ctx context.Context, b Browser, timeout time.Duration, expr string) (point, bool) {
	deadline := time.Now().Add(timeout)
	for {
		var pt point
		if err := p.eval(b, "", expr, &pt); err == nil && pt.Found {
			return pt, true
		}
		if time.Now().After(deadline) || !b.Alive() || !sleepCtx(ctx, 300*time.Millisecond) {
			return pt, false
		}
	}
}

func (p *Player) runStep(ctx context.Context, b Browser, svc Service, st Step) error {
	switch st.Op {
	case "profile":
		p.pickProfile(b, svc)
		return nil
	case "rail":
		// A "Who's watching?" screen can sit in front of the home page, so
		// while the rail is missing, look for the profile tile as well.
		deadline := time.Now().Add(stepTimeout(st, 25))
		var pt point
		var lastPick time.Time
		picks := 0
		began := time.Now()
		for {
			if err := p.eval(b, "", js("rail", st.Text, st.Link), &pt); err == nil && pt.Found {
				break
			}
			// Asked who's watching, and the name isn't known (or isn't one of
			// those offered): let the phone answer.
			if picks == 0 && time.Since(began) > 2500*time.Millisecond {
				if names := p.profilesOnScreen(b); len(names) > 0 && !p.pickProfile(b, svc) {
					return &whoError{names}
				} else if len(names) > 0 {
					picks++
					lastPick = time.Now()
					deadline = deadline.Add(8 * time.Second)
				}
			}
			if picks < 2 && time.Since(lastPick) > 4*time.Second && p.pickProfile(b, svc) {
				picks++
				lastPick = time.Now()
				deadline = deadline.Add(8 * time.Second)
			}
			if time.Now().After(deadline) || !b.Alive() || !sleepCtx(ctx, 300*time.Millisecond) {
				var login bool
				if err := p.eval(b, "", js("login"), &login); err == nil && login {
					return fmt.Errorf("%s is asking you to sign in. Sign in once on the PC; it stays signed in after that.", svc.Name)
				}
				return fmt.Errorf("Couldn't find “Continue Watching” on %s. Check the PC is signed in and the right profile is picked.", svc.Name)
			}
		}
		// The phone needs a moment to save where you stopped. That time has
		// usually passed by now, because the page was loading meanwhile.
		p.mu.Lock()
		wait := time.Duration(p.cfg.SettleSeconds*float64(time.Second)) - time.Since(p.launchedAt)
		p.mu.Unlock()
		if !svc.NoSettle && wait > 0 && !sleepCtx(ctx, wait) {
			return nil
		}
		if st.Open != "" {
			// The tile only names the title; build the address that plays it.
			re, err := regexp.Compile("(?i)" + st.Link)
			if err != nil {
				return fmt.Errorf("%s: bad link pattern: %v", svc.Name, err)
			}
			m := re.FindStringSubmatch(pt.Href)
			if len(m) < 2 {
				return fmt.Errorf("%s: couldn't read the title from its tile", svc.Name)
			}
			if err := b.Navigate(strings.ReplaceAll(st.Open, "$1", m[1])); err != nil && b.Alive() {
				log.Printf("navigate title: %v (continuing)", err)
			}
			return nil
		}
		if st.Nav && pt.Href != "" {
			if err := b.Navigate(pt.Href); err != nil && b.Alive() {
				log.Printf("navigate tile: %v (continuing)", err)
			}
			return nil
		}
		sleepCtx(ctx, 300*time.Millisecond)
		return b.Click(pt.X, pt.Y)
	case "click":
		pt, ok := p.poll(ctx, b, stepTimeout(st, 10), js("css", st.Selector))
		if !ok {
			return fmt.Errorf("%s: couldn't find %s", svc.Name, st.Selector)
		}
		return b.Click(pt.X, pt.Y)
	case "clickText":
		pt, ok := p.poll(ctx, b, stepTimeout(st, 10), js("text", st.Text))
		if !ok {
			return fmt.Errorf("%s: couldn't find a “%s” button", svc.Name, st.Text)
		}
		return b.Click(pt.X, pt.Y)
	case "goto":
		return b.Navigate(st.URL)
	case "sleep":
		sleepCtx(ctx, stepTimeout(st, 1))
		return nil
	case "key":
		return b.Key(st.Key)
	}
	return fmt.Errorf("unknown step %q", st.Op)
}

// Screen is what Hammock's Chrome is showing right now, so a failure can be
// seen from the phone instead of guessed at.
type Screen struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	PNG   []byte `json:"-"`
}

func (p *Player) Screen() (Screen, error) {
	b := p.live()
	if b == nil {
		return Screen{}, errors.New("Nothing is open on the PC")
	}
	return b.Screen()
}

// Shot is a quick picture of the page for the phone to tap on.
func (p *Player) Shot() ([]byte, error) {
	b := p.live()
	if b == nil {
		return nil, errors.New("Nothing is open on the PC")
	}
	img, w, h, err := b.Shot()
	if err == nil {
		p.mu.Lock()
		p.viewW, p.viewH = w, h
		p.mu.Unlock()
	}
	return img, err
}

// whoError means a service is asking who's watching and Hammock doesn't
// know: the phone shows the names and the answer is remembered.
type whoError struct{ names []string }

func (e *whoError) Error() string { return "asking who's watching" }

// profilesOnScreen lists the names on a "Who's watching?" screen, if one is up.
func (p *Player) profilesOnScreen(b Browser) []string {
	var names []string
	_ = p.eval(b, "", js("profiles"), &names)
	return names
}

// ChooseProfile is the phone's answer: remember it and start again.
func (p *Player) ChooseProfile(name string) error {
	name = strings.TrimSpace(name)
	p.mu.Lock()
	svc := p.svc
	p.mu.Unlock()
	if name == "" || svc.ID == "" || svc.ID == "web" {
		return errors.New("Nothing is asking who's watching")
	}
	def, per := p.cfg.DefaultProfile(), p.cfg.ProfilesCopy()
	if def == "" {
		def = name
	} else {
		per[svc.ID] = name
	}
	p.cfg.SetProfiles(def, per)
	if err := p.cfg.Save(); err != nil {
		log.Printf("saving the profile: %v", err)
	}
	return p.Launch(svc.ID)
}

// pickProfile clicks the configured profile if a tile for it is on screen.
func (p *Player) pickProfile(b Browser, svc Service) bool {
	name := p.cfg.Profile(svc.ID)
	if name == "" {
		return false
	}
	var pt point
	if err := p.eval(b, "", js("profile", name), &pt); err != nil || !pt.Found {
		return false
	}
	log.Printf("picking profile %q", name)
	return b.Click(pt.X, pt.Y) == nil
}

// waitVideo waits for the show itself to be playing: a large, unmuted video
// whose clock is moving. Muted hero trailers on browse pages don't count.
func (p *Player) waitVideo(ctx context.Context, b Browser, svc Service, timeout time.Duration) (VideoState, error) {
	deadline := time.Now().Add(timeout)
	var lastT float64 = -1
	var lastClick time.Time
	pausedPolls := 0
	for {
		vf, st := p.videoState(b)
		if st.Has && st.Big && !st.Muted && !st.Paused && st.T > 0 {
			if lastT >= 0 && st.T != lastT {
				return st, nil
			}
			lastT = st.T
		} else {
			lastT = -1
			if st.Has && st.Big && !st.Muted && st.Paused {
				pausedPolls++
				if pausedPolls >= 3 {
					var r struct{ Ok bool }
					_ = p.eval(b, vf, js("cmd", "play", 0, svc.Seek), &r)
					pausedPolls = 0
				}
			} else if svc.ResumeText != "" && time.Since(lastClick) > 3*time.Second {
				// A details page instead of the player: press its Resume button.
				var pt point
				if err := p.eval(b, "", js("text", svc.ResumeText), &pt); err == nil && pt.Found {
					_ = b.Click(pt.X, pt.Y)
					lastClick = time.Now()
				}
			}
		}
		if !b.Alive() {
			return st, errors.New("Chrome was closed")
		}
		if time.Now().After(deadline) {
			return st, fmt.Errorf("Opened %s but playback didn't start. Use the arrows below or try again.", svc.Name)
		}
		if !sleepCtx(ctx, 300*time.Millisecond) {
			return st, ctx.Err()
		}
	}
}

// ---- commands ----

func (p *Player) Command(c Cmd) error {
	switch c.Name {
	case "stop":
		p.stop(c.Arg != 0)
		return nil
	case "displayOff":
		platDisplayOff()
		return nil
	case "sleep":
		p.setSleep(c.Arg)
		return nil
	case "volUp", "volDown", "mute", "volSet":
		if level, muted, ok := p.systemVolume(true); ok {
			switch c.Name {
			case "volUp":
				level, muted = level+6, false
			case "volDown":
				level, muted = level-6, false
			case "volSet":
				level, muted = int(math.Round(c.Arg)), false
			case "mute":
				muted = !muted
			}
			p.setSystemVolume(min(100, max(0, level)), muted)
			return nil
		}
		if dir, ok := map[string]int{"volUp": 1, "volDown": -1, "mute": 0}[c.Name]; ok && platVolumeKeys(dir) {
			return nil
		}
	}

	b := p.live()
	if b == nil {
		return errors.New("Nothing is open on the PC")
	}
	p.mu.Lock()
	svc := p.svc
	p.mu.Unlock()
	var r struct {
		Ok     bool `json:"ok"`
		Paused bool `json:"paused"`
	}
	video := func(name string, arg float64) bool {
		p.mu.Lock()
		vf := p.videoFrame
		p.mu.Unlock()
		r.Ok = false
		if err := p.eval(b, vf, js("cmd", name, arg, svc.Seek), &r); err != nil || !r.Ok {
			vf, _ = p.videoState(b)
			_ = p.eval(b, vf, js("cmd", name, arg, svc.Seek), &r)
		}
		p.mu.Lock()
		p.cached = nil
		p.mu.Unlock()
		return r.Ok
	}
	switch c.Name {
	case "toggle", "play", "pause":
		if video(c.Name, 0) {
			p.mu.Lock()
			p.userPaused = r.Paused
			p.mu.Unlock()
			return nil
		}
		return b.Key("space")
	case "seekBy":
		if svc.Seek != "keys" && video("seekBy", c.Arg) {
			return nil
		}
		// Fall back to the arrow keys, which step 10s on every service.
		key := "right"
		if c.Arg < 0 {
			key = "left"
		}
		n := int(math.Max(1, math.Round(math.Abs(c.Arg)/10)))
		for i := 0; i < n && i < 12; i++ {
			if err := b.Key(key); err != nil {
				return err
			}
		}
		return nil
	case "seekTo":
		if !video("seekTo", c.Arg) {
			return errors.New("Can't jump to a time on this player; use the skip buttons")
		}
		return nil
	case "volSet":
		video("volTo", c.Arg/100)
		return nil
	case "volUp":
		video("volBy", 0.1)
		return nil
	case "volDown":
		video("volBy", -0.1)
		return nil
	case "mute":
		video("mute", 0)
		return nil
	case "key":
		return b.Key(c.Key)
	case "tap", "scroll":
		p.mu.Lock()
		w, h := p.viewW, p.viewH
		p.mu.Unlock()
		if w == 0 || h == 0 {
			return errors.New("The picture of the PC isn't ready yet")
		}
		if c.Name == "tap" {
			return b.Click(c.X*w, c.Y*h)
		}
		return b.Scroll(c.X*w, c.Y*h, c.Arg)
	case "move", "click", "wheel":
		// A pointer drawn on the PC's page, moved like a laptop trackpad.
		p.mu.Lock()
		w, h := p.viewW, p.viewH
		p.mu.Unlock()
		if w == 0 || h == 0 {
			var size struct{ W, H float64 }
			if err := b.Eval("", `({W: innerWidth, H: innerHeight})`, &size); err != nil || size.W == 0 {
				return errors.New("The page isn't ready yet")
			}
			w, h = size.W, size.H
		}
		p.mu.Lock()
		p.viewW, p.viewH = w, h
		if !p.curSet {
			p.curX, p.curY, p.curSet = w/2, h/2, true
		}
		if c.Name == "move" {
			p.curX = min(w-1, max(0, p.curX+c.X))
			p.curY = min(h-1, max(0, p.curY+c.Y))
		}
		x, y := p.curX, p.curY
		p.mu.Unlock()
		_ = p.eval(b, "", js("cursor", x, y), nil)
		switch c.Name {
		case "click":
			return b.Click(x, y)
		case "wheel":
			return b.Scroll(x, y, c.Arg)
		}
		return b.Move(x, y)
	case "hide":
		// The quick way out: pause, mute the PC, and drop the window out of
		// sight. Pressing it again brings everything back, still paused.
		on := c.Arg != 0
		win, hasWin := b.(interface{ Hide(on bool) error })
		if on {
			video("pause", 0)
			p.mu.Lock()
			p.userPaused = true
			p.mu.Unlock()
			if level, muted, ok := p.systemVolume(true); ok {
				if !muted {
					p.setSystemVolume(level, true)
				}
				p.mu.Lock()
				p.hidMuted = !muted
				p.mu.Unlock()
			} else {
				_ = b.Eval(vfNow(p), `(() => { const v = __h.video(); if (v) v.muted = true; return true; })()`, nil)
			}
		}
		if hasWin {
			if err := win.Hide(on); err != nil {
				return err
			}
		}
		p.mu.Lock()
		p.hidden = on
		unmute := !on && p.hidMuted
		if !on {
			p.hidMuted = false
		}
		p.mu.Unlock()
		if unmute {
			if level, _, ok := p.systemVolume(true); ok {
				p.setSystemVolume(level, false)
			}
		}
		return nil
	case "guard":
		p.mu.Lock()
		p.guardOff = c.Arg == 0
		strict := p.cached != nil && p.cached.Has
		p.mu.Unlock()
		p.applyGuard(b, strict)
		return nil
	case "full":
		if !p.setFull(b, c.Arg != 0) {
			return errors.New("This page wouldn't go full screen")
		}
		return nil
	case "text":
		return b.Type(c.Text)
	case "nav":
		script, ok := map[string]string{"back": "history.back()", "forward": "history.forward()", "reload": "location.reload()"}[c.Key]
		if !ok {
			return fmt.Errorf("unknown move %q", c.Key)
		}
		return b.Eval("", script+", true", nil)
	case "skip", "next":
		pat, what := svc.SkipText, "skip"
		if c.Name == "next" {
			pat, what = svc.NextText, "play next"
		}
		var pt point
		if err := p.eval(b, "", js("text", pat), &pt); err != nil || !pt.Found {
			return fmt.Errorf("Nothing to %s right now", what)
		}
		return b.Click(pt.X, pt.Y)
	}
	return fmt.Errorf("unknown command %q", c.Name)
}

// systemVolume returns the computer's volume. The answer is remembered for a
// few seconds; wait says whether to read it now when nothing is remembered.
func (p *Player) systemVolume(wait bool) (level int, muted, ok bool) {
	p.volMu.Lock()
	fresh := time.Since(p.volAt) < 4*time.Second
	level, muted, ok = p.vol, p.volMuted, p.volKnown
	asked := !p.volAt.IsZero()
	p.volMu.Unlock()
	if fresh || (asked && !ok) {
		return
	}
	read := func() (int, bool, bool) {
		l, m, k := platVolumeGet()
		p.volMu.Lock()
		// A change made from the remote meanwhile is newer than this reading.
		if time.Since(p.volSetAt) > 2*time.Second {
			p.vol, p.volMuted, p.volKnown = l, m, k
		}
		p.volAt = time.Now()
		l, m, k = p.vol, p.volMuted, p.volKnown
		p.volMu.Unlock()
		return l, m, k
	}
	if wait && !asked {
		return read()
	}
	p.volMu.Lock()
	p.volAt = time.Now()
	p.volMu.Unlock()
	go read()
	return
}

// setSystemVolume remembers the new level at once and applies it in the
// background; only the latest request is applied.
func (p *Player) setSystemVolume(level int, muted bool) {
	p.volMu.Lock()
	p.vol, p.volMuted, p.volKnown = level, muted, true
	p.volAt, p.volSetAt = time.Now(), time.Now()
	busy := p.volBusy
	p.volBusy = true
	p.volMu.Unlock()
	if busy {
		return
	}
	go func() {
		for {
			p.volMu.Lock()
			l, m := p.vol, p.volMuted
			p.volMu.Unlock()
			platVolumeSet(l, m)
			p.volMu.Lock()
			if p.vol == l && p.volMuted == m {
				p.volBusy = false
				p.volMu.Unlock()
				return
			}
			p.volMu.Unlock()
		}
	}()
}

// stop pauses first so the site saves the position, then closes the window.
func (p *Player) stop(displayOff bool) {
	p.mu.Lock()
	if p.launchCancel != nil {
		p.launchCancel()
	}
	svc := p.svc
	p.mu.Unlock()
	if b := p.live(); b != nil {
		vf, st := p.videoState(b)
		if st.Has && !st.Paused {
			var r struct{ Ok bool }
			_ = p.eval(b, vf, js("cmd", "pause", 0, svc.Seek), &r)
			time.Sleep(1500 * time.Millisecond)
		}
	}
	p.shutdownBrowser()
	p.saveSession(nil)
	p.setSleep(0)
	p.setPhase("idle", "")
	if displayOff {
		platDisplayOff()
	}
}

func (p *Player) setSleep(minutes float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sleepTimer != nil {
		p.sleepTimer.Stop()
		p.sleepTimer = nil
	}
	p.sleepAt = time.Time{}
	if minutes <= 0 {
		return
	}
	d := time.Duration(minutes * float64(time.Minute))
	p.sleepAt = time.Now().Add(d)
	p.sleepTimer = time.AfterFunc(d, func() {
		log.Printf("sleep timer fired")
		_ = p.Command(Cmd{Name: "pause"})
		time.Sleep(1500 * time.Millisecond)
		platDisplayOff()
		p.mu.Lock()
		p.sleepAt, p.sleepTimer = time.Time{}, nil
		p.mu.Unlock()
	})
}

func (p *Player) State() State {
	p.mu.Lock()
	s := State{
		Service: p.svc.ID, ServiceName: p.svc.Name, Cast: p.svc.Cast,
		Phase: p.phase, Message: p.msg, ResumedAt: p.resumedAt, Volume: -1,
	}
	if !p.sleepAt.IsZero() {
		s.SleepAt = p.sleepAt.Unix()
	}
	if p.phase == "who" {
		s.Profiles = p.who
	}
	cached, fresh := p.cached, time.Since(p.cachedAt) < 600*time.Millisecond
	p.mu.Unlock()
	if level, muted, ok := p.systemVolume(false); ok {
		s.Volume, s.Muted = level, muted
	}

	b := p.live()
	if b == nil {
		return s
	}
	if cached == nil || !fresh {
		_, st := p.videoState(b)
		cached = &st
		var full bool
		fullErr := b.Eval("", `!!document.fullscreenElement || !!document.querySelector('[data-hfill]') || matchMedia('(display-mode: fullscreen)').matches`, &full)
		p.mu.Lock()
		p.cached, p.cachedAt = cached, time.Now()
		if fullErr == nil && time.Since(p.fullAt) > 1500*time.Millisecond {
			p.full = full
		}
		p.mu.Unlock()
	}
	p.mu.Lock()
	s.Full = p.full
	needStrict := p.guard && !p.guardStrict && cached.Has && !cached.Paused && cached.T > 3
	s.Guard = p.guard
	s.Hidden = p.hidden
	if time.Since(p.noticeAt) < 8*time.Second {
		s.Notice, s.NoticeAt = p.notice, p.noticeAt.UnixMilli()
	}
	p.mu.Unlock()
	if needStrict {
		go p.applyGuard(b, true) // something is playing: nothing should take the page away now
	}
	if cached.Has {
		s.Video = cached
		if s.Volume < 0 {
			s.Volume, s.Muted = int(math.Round(cached.Vol*100)), cached.Muted
		}
	}
	return s
}

// watchdog notices a closed Chrome window and answers "Are you still
// watching?" prompts so nobody has to walk to the PC.
func (p *Player) watchdog() {
	for {
		time.Sleep(5 * time.Second)
		p.mu.Lock()
		phase, svc, userPaused, hadTab := p.phase, p.svc, p.userPaused, p.br != nil
		p.mu.Unlock()
		b := p.live()
		if b == nil {
			if hadTab && phase != "idle" {
				p.shutdownBrowser()
				p.saveSession(nil)
				p.setPhase("idle", "")
			}
			continue
		}
		if phase != "playing" || userPaused || svc.StillWatchingText == "" {
			continue
		}
		if _, st := p.videoState(b); st.Has && st.Paused && !st.Ended {
			var pt point
			if err := p.eval(b, "", js("text", svc.StillWatchingText), &pt); err == nil && pt.Found {
				log.Printf("dismissing still-watching prompt")
				_ = b.Click(pt.X, pt.Y)
			}
		}
	}
}
