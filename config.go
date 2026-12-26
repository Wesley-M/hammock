package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
)

// Config is config.json in the data folder. Everything has a default, so the
// file only exists once something is changed from the setup page.
// Favorite is a web page kept on the start screen.
type Favorite struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

type Config struct {
	Favorites     []Favorite        `json:"favorites,omitempty"`
	Port          int               `json:"port"`
	SettleSeconds float64           `json:"settleSeconds"`
	ChromePath    string            `json:"chromePath,omitempty"`
	Kiosk         bool              `json:"kiosk"`
	Key           string            `json:"key,omitempty"`          // phones that scanned the PC's code know it
	NoKeepChrome  bool              `json:"noKeepChrome,omitempty"` // Windows: don't start Chrome in the background
	NoHTTPS       bool              `json:"noHttps,omitempty"`      // never fetch the public home-network certificate
	OwnWindow     bool              `json:"ownWindow,omitempty"`    // a separate, signed-out Chrome instead of the everyday one
	ProfileName   string            `json:"profile,omitempty"`      // picked on any "Who's watching?" screen (loose match)
	Profiles      map[string]string `json:"profiles,omitempty"`     // service id -> a different name for that service

	Headless   bool   `json:"-"`
	DataDir    string `json:"-"`
	ProfileDir string `json:"-"`

	mu sync.Mutex
}

const defaultPort = 7878

func dataDir() string {
	if d := os.Getenv("HAMMOCK_DATA"); d != "" {
		return d
	}
	base, err := os.UserCacheDir() // %LocalAppData% on Windows
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "Hammock")
}

func loadConfig() *Config {
	dir := dataDir()
	_ = os.MkdirAll(dir, 0o755)
	c := &Config{Port: defaultPort, SettleSeconds: 3, Kiosk: true, Profiles: map[string]string{}}
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		_ = json.Unmarshal(b, c)
	}
	if c.Port == 0 {
		c.Port = defaultPort
	}
	if c.Profiles == nil {
		c.Profiles = map[string]string{}
	}
	c.DataDir = dir
	c.ProfileDir = filepath.Join(dir, "chrome-profile")
	if c.Key == "" {
		raw := make([]byte, 16)
		_, _ = rand.Read(raw)
		c.Key = hex.EncodeToString(raw)
		_ = c.Save()
	}
	return c
}

func (c *Config) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(filepath.Join(c.DataDir, "config.json"), b, 0o644)
}

func (c *Config) FavoritesCopy() []Favorite {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Favorite{}, c.Favorites...)
}

// SetFavorite adds a page (or renames it), or removes it when on is false.
func (c *Config) SetFavorite(f Favorite, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.Favorites[:0:0]
	for _, x := range c.Favorites {
		if x.URL != f.URL {
			out = append(out, x)
		}
	}
	if on && len(out) < 40 {
		out = append(out, f)
	}
	c.Favorites = out
}

func (c *Config) Profile(service string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v := c.Profiles[service]; v != "" {
		return v
	}
	return c.ProfileName
}

func (c *Config) DefaultProfile() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ProfileName
}

func (c *Config) SetProfiles(def string, p map[string]string) {
	c.mu.Lock()
	c.ProfileName = def
	c.Profiles = map[string]string{}
	for k, v := range p {
		if v != "" {
			c.Profiles[k] = v
		}
	}
	c.mu.Unlock()
}

func (c *Config) ProfilesCopy() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]string{}
	for k, v := range c.Profiles {
		out[k] = v
	}
	return out
}

// lanIP is the address the phone should use. Dialling UDP sends nothing; it
// only asks the OS which interface it would route through.
func lanIP() string {
	conn, err := net.Dial("udp", "192.0.2.1:9")
	if err == nil {
		defer conn.Close()
		if a, ok := conn.LocalAddr().(*net.UDPAddr); ok && !a.IP.IsLoopback() {
			return a.IP.String()
		}
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			return n.IP.String()
		}
	}
	return "127.0.0.1"
}

func findChrome() string {
	for _, p := range chromeCandidates() {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// Check is one line of the doctor report.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}
