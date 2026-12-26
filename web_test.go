package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWebAddress(t *testing.T) {
	for typed, want := range map[string]string{
		"example.com":               "https://example.com",
		" news.site.org/a?b=1 ":     "https://news.site.org/a?b=1",
		"http://192.168.1.5:8080/x": "http://192.168.1.5:8080/x",
		"how to tie a hammock":      "https://www.google.com/search?q=how+to+tie+a+hammock",
		"hammock":                   "https://www.google.com/search?q=hammock",
	} {
		if got, err := webAddress(typed); err != nil || got != want {
			t.Errorf("%q → %q (%v), want %q", typed, got, err, want)
		}
	}
	for _, bad := range []string{"", "file:///etc/passwd", "javascript://x", "chrome://settings"} {
		if got, err := webAddress(bad); err == nil {
			t.Errorf("%q should be refused, got %q", bad, got)
		}
	}
}

// Opening and driving any page is only for the PC itself and for phones
// that scanned its code.
func TestWebControlNeedsPairing(t *testing.T) {
	t.Setenv("HAMMOCK_DATA", t.TempDir())
	cfg := loadConfig()
	rec := &recorder{}
	var opened string
	srv := &Server{cfg: cfg, rules: NewRuleStore(cfg.DataDir), ctl: rec,
		openFn: func(u string) error { opened = u; return nil },
		shotFn: func() ([]byte, error) { return []byte("\x89PNG\r\n\x1a\n"), nil }}
	h := srv.Handler()
	do := func(method, path, body, remote, cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = remote
		req.Header.Set("X-Hammock", "1")
		req.Header.Set("Content-Type", "application/json")
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: "hk", Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	const phone, pc = "192.168.1.50:5000", "127.0.0.1:5000"

	if w := do("POST", "/api/open", `{"url":"example.com"}`, phone, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("an unpaired phone opened a page: %d", w.Code)
	}
	if w := do("POST", "/api/cmd", `{"cmd":"tap","x":0.5,"y":0.5}`, phone, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("an unpaired phone tapped: %d", w.Code)
	}
	if w := do("GET", "/api/view", "", phone, "wrong"); w.Code != http.StatusUnauthorized {
		t.Errorf("an unpaired phone saw the screen: %d", w.Code)
	}
	if w := do("GET", "/qr.png", "", phone, ""); w.Code != http.StatusNotFound {
		t.Errorf("the pairing code must only be shown on the PC: %d", w.Code)
	}
	// Playback controls stay open to the home network as before.
	if w := do("POST", "/api/cmd", `{"cmd":"toggle"}`, phone, ""); w.Code != 200 {
		t.Errorf("toggle: %d", w.Code)
	}

	// Scanning the code sets the cookie and drops the key from the address.
	w := do("GET", "/?k="+cfg.Key, "", phone, "")
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/" || !strings.Contains(w.Header().Get("Set-Cookie"), "hk="+cfg.Key) {
		t.Fatalf("pairing: %d %q %q", w.Code, w.Header().Get("Location"), w.Header().Get("Set-Cookie"))
	}
	if w := do("GET", "/?k=nope", "", phone, ""); strings.Contains(w.Header().Get("Set-Cookie"), "hk=") {
		t.Error("a wrong key must not pair")
	}
	if w := do("POST", "/api/open", `{"url":"example.com"}`, phone, cfg.Key); w.Code != 200 || opened != "example.com" {
		t.Errorf("a paired phone should open pages: %d %q", w.Code, opened)
	}
	if w := do("GET", "/api/view", "", phone, cfg.Key); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Errorf("view: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if w := do("POST", "/api/cmd", `{"cmd":"tap","x":0.5,"y":0.5}`, pc, ""); w.Code != 200 {
		t.Errorf("the PC itself is always allowed: %d", w.Code)
	}
	if w := do("GET", "/api/state", "", phone, cfg.Key); !strings.Contains(w.Body.String(), `"paired":true`) {
		t.Errorf("state should say paired: %s", w.Body.String())
	}
}

// Any page: open it, get a picture, tap a button, type into a field, scroll.
func TestOpenAndDriveAWebPage(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><title>plain</title><body style="margin:0;height:4000px">
<button style="position:fixed;left:0;top:0;width:100vw;height:50vh" onclick="document.title='tapped';document.getElementById('f').focus()">go</button>
<input id="f" style="position:fixed;left:0;top:60vh;width:100vw;height:10vh">`)
	}))
	defer site.Close()
	p := chromePlayer(t)
	if err := p.OpenWeb(site.URL); err != nil {
		t.Fatal(err)
	}
	if st := waitPhase(t, p, "ready", 30*time.Second); st.Service != "web" {
		t.Fatalf("state %+v", st)
	}
	img, err := p.Shot()
	if err != nil || len(img) < 500 {
		t.Fatalf("picture: %v, %d bytes", err, len(img))
	}
	if err := p.Command(Cmd{Name: "tap", X: 0.5, Y: 0.25}); err != nil {
		t.Fatal(err)
	}
	if err := p.Command(Cmd{Name: "text", Text: "olá hammock"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Command(Cmd{Name: "scroll", X: 0.5, Y: 0.9, Arg: 600}); err != nil {
		t.Fatal(err)
	}
	// Mouse mode: the pointer starts in the middle, moves by what was slid, and clicks there.
	if err := p.Command(Cmd{Name: "move", X: 30, Y: -40}); err != nil {
		t.Fatal(err)
	}
	var cur struct{ X, Y, W, H float64 }
	_ = p.eval(p.live(), "", `(() => { const r = document.getElementById('__hcur').getBoundingClientRect(); return {X: r.left + 5, Y: r.top + 3, W: innerWidth, H: innerHeight}; })()`, &cur)
	if !near(cur.X, cur.W/2+30, 2) || !near(cur.Y, cur.H/2-40, 2) {
		t.Errorf("pointer drawn at %.0f,%.0f in a %.0fx%.0f page", cur.X, cur.Y, cur.W, cur.H)
	}
	_ = p.eval(p.live(), "", `(document.title = 'again', true)`, nil)
	if err := p.Command(Cmd{Name: "click"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	var got struct {
		Title, Typed string
		Y            float64
	}
	if err := p.eval(p.live(), "", `({Title: document.title, Typed: document.getElementById('f').value, Y: scrollY})`, &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "tapped" || got.Typed != "olá hammock" || got.Y < 300 {
		t.Fatalf("after tap, type and scroll: %+v", got)
	}
}

// A tab that is taken over gets its service's controls when it's a known
// site, and is a plain web page otherwise.
func TestServiceForATab(t *testing.T) {
	t.Setenv("HAMMOCK_DATA", t.TempDir())
	cfg := loadConfig()
	p := &Player{cfg: cfg, rules: NewRuleStore(cfg.DataDir)}
	if s := p.serviceFor("https://www.netflix.com/watch/123", "Netflix"); s.ID != "netflix" {
		t.Errorf("a Netflix tab should be Netflix, got %q", s.ID)
	}
	if s := p.serviceFor("https://notnetflix.com/x", "Some page"); s.ID != "web" || s.Name != "Some page" {
		t.Errorf("an unknown site should be a web page named after its title, got %+v", s)
	}
}

// Favorites: a paired phone can keep the open page, see it listed, and drop it.
func TestFavorites(t *testing.T) {
	t.Setenv("HAMMOCK_DATA", t.TempDir())
	cfg := loadConfig()
	s := &Server{cfg: cfg, rules: NewRuleStore(cfg.DataDir), ctl: &recorder{},
		pageFn: func() (string, string) { return "https://example.org/show", "A show" }}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	post := func(body string) int {
		req, _ := http.NewRequest("POST", ts.URL+"/api/favorites", strings.NewReader(body))
		req.Header.Set("X-Hammock", "1")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(`{"on":true}`); code != 200 {
		t.Fatalf("keeping the open page: %d", code)
	}
	if fs := loadConfig().FavoritesCopy(); len(fs) != 1 || fs[0].URL != "https://example.org/show" || fs[0].Title != "A show" {
		t.Fatalf("the page should be saved, got %+v", fs)
	}
	if code := post(`{"on":true,"url":"javascript:alert(1)"}`); code == 200 {
		t.Error("only web addresses can be kept")
	}
	if code := post(`{"on":false,"url":"https://example.org/show"}`); code != 200 {
		t.Fatalf("dropping it: %d", code)
	}
	if fs := loadConfig().FavoritesCopy(); len(fs) != 0 {
		t.Fatalf("the page should be gone, got %+v", fs)
	}
}
