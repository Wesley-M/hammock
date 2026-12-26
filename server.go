package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

//go:embed web
var webFS embed.FS

// buildID changes whenever the app's pages do, so open remotes reload themselves.
var buildID = func() string {
	h := sha256.New()
	_ = fs.WalkDir(webFS, "web", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasSuffix(path, ".png") && !strings.HasSuffix(path, ".woff2") {
			b, _ := webFS.ReadFile(path)
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

var pages = template.Must(template.ParseFS(webFS, "web/remote.html", "web/setup.html"))

type Server struct {
	cfg   *Config
	rules *RuleStore
	ctl   Controller
	// ext is the link to the Hammock extension in the PC's Chrome; nil in tests.
	ext       *ExtHub
	extDir    string
	phoneSeen sync.Once
	// secure is the https side, when a certificate is available.
	secure *secureSite
	// evalFn runs a script in the open page; only wired up in dev mode.
	evalFn func(expr string) (json.RawMessage, error)
	// pageFn gives the open page's address and title; nil in tests.
	pageFn func() (address, title string)
	// whoFn takes the phone's answer to "Who's watching?".
	whoFn func(name string) error
	// tabsFn lists the PC's open tabs and adoptFn takes one over; nil in tests.
	tabsFn  func() ([]TabInfo, error)
	adoptFn func(tab int) error
	// openFn opens any web page and shotFn pictures it; nil in tests.
	openFn func(typed string) error
	shotFn func() ([]byte, error)
	// screenFn shows what Hammock's Chrome is displaying; nil in tests.
	screenFn func() (Screen, error)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /{$}", s.root)
	mux.HandleFunc("GET /r/{id}", s.remote)
	mux.HandleFunc("GET /manifest/{id}", s.manifest)
	mux.HandleFunc("GET /setup", s.setup)
	mux.HandleFunc("GET /qr.png", s.qr)
	mux.HandleFunc("GET /api/state", s.state)
	mux.HandleFunc("GET /api/doctor", s.doctor)
	if s.ext != nil {
		mux.HandleFunc("GET /ext/poll", s.ext.poll)
		mux.HandleFunc("POST /ext/push", s.ext.push)
	}
	mux.HandleFunc("GET /api/ext", s.extInfo)
	mux.HandleFunc("POST /api/ext/show", s.extShow)
	mux.HandleFunc("POST /api/chrome/restart", s.chromeRestart)
	mux.HandleFunc("GET /api/screen", s.screen)
	mux.HandleFunc("GET /api/screen.png", s.screen)
	mux.HandleFunc("POST /api/open", s.open)
	mux.HandleFunc("POST /api/profile", s.profile)
	mux.HandleFunc("GET /api/favorites", s.favorites)
	mux.HandleFunc("POST /api/favorites", s.favorite)
	if devMode && s.evalFn != nil {
		mux.HandleFunc("POST /api/dev/eval", s.devEval)
	}
	mux.HandleFunc("GET /api/tabs", s.tabs)
	mux.HandleFunc("POST /api/adopt", s.adopt)
	mux.HandleFunc("GET /api/view", s.view)
	mux.HandleFunc("GET /manifest.json", s.appManifest)
	mux.HandleFunc("GET /sw.js", s.worker)
	mux.HandleFunc("POST /api/launch", s.launch)
	mux.HandleFunc("POST /api/cmd", s.cmd)
	mux.HandleFunc("POST /api/config", s.saveConfig)
	return mux
}

// baseURL is the address the phone should use: https when it works (the
// phone can then install Hammock with one tap), http otherwise.
func (s *Server) baseURL() string {
	if h := s.secure.host(); h != "" {
		return fmt.Sprintf("https://%s:%d", h, s.cfg.Port)
	}
	return fmt.Sprintf("http://%s:%d", lanIP(), s.cfg.Port)
}

// upgrade moves a phone that arrived over http to https, keeping it paired.
func (s *Server) upgrade(w http.ResponseWriter, r *http.Request) bool {
	if r.TLS != nil || isLocal(r) {
		return false
	}
	h := s.secure.host()
	if h == "" {
		return false
	}
	q := r.URL.Query()
	if s.paired(r) {
		q.Set("k", s.cfg.Key)
	}
	to := fmt.Sprintf("https://%s:%d%s", h, s.cfg.Port, r.URL.Path)
	if enc := q.Encode(); enc != "" {
		to += "?" + enc
	}
	http.Redirect(w, r, to, http.StatusFound)
	return true
}

// appLink opens the service's Android app from the remote page.
func appLink(svc Service) string {
	u, err := url.Parse(svc.Home)
	if err != nil || svc.AndroidPackage == "" {
		return svc.Home
	}
	return fmt.Sprintf("intent://%s%s#Intent;scheme=https;package=%s;S.browser_fallback_url=%s;end",
		u.Host, u.Path, svc.AndroidPackage, url.QueryEscape(svc.Home))
}

type svcView struct {
	Service
	AppLink string
}

func (s *Server) views() []svcView {
	var out []svcView
	for _, svc := range s.rules.Rules().Services {
		out = append(out, svcView{svc, appLink(svc)})
	}
	return out
}

// paired says whether this device may drive any web page: the PC itself, or
// a phone that scanned the code on the PC's setup page.
func (s *Server) paired(r *http.Request) bool {
	if isLocal(r) {
		return true
	}
	c, err := r.Cookie("hk")
	return err == nil && s.cfg.Key != "" && subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.cfg.Key)) == 1
}

// pair accepts the key carried by the scanned code and remembers the phone.
func (s *Server) pair(w http.ResponseWriter, r *http.Request) bool {
	k := r.URL.Query().Get("k")
	if k == "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(k), []byte(s.cfg.Key)) == 1 {
		http.SetCookie(w, &http.Cookie{Name: "hk", Value: k, Path: "/", MaxAge: 10 * 365 * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		if !isLocal(r) { // a phone has connected: the setup page ticks that step
			_ = os.WriteFile(filepath.Join(s.cfg.DataDir, "phone"), []byte("1"), 0o600)
		}
	}
	q := r.URL.Query()
	q.Del("k")
	u := *r.URL
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
	return true
}

// The app: one page that is the remote for whatever the PC is showing, and
// the place to start something when it is showing nothing.
func (s *Server) app(w http.ResponseWriter, r *http.Request, start string) {
	if s.upgrade(w, r) || s.pair(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	_ = pages.ExecuteTemplate(w, "remote.html", map[string]any{"All": s.views(), "Start": start})
}

func (s *Server) root(w http.ResponseWriter, r *http.Request) { s.app(w, r, "") }

// remote is the old per-service icon: the app, starting that service.
func (s *Server) remote(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.rules.Rules().Get(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.app(w, r, svc.ID)
}

func (s *Server) appManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name": "Hammock", "short_name": "Hammock",
		"start_url": "/", "scope": "/", "display": "standalone",
		"background_color": "#080706", "theme_color": "#080706",
		"icons": []map[string]string{
			{"src": "/static/icons/hammock-192.png", "sizes": "192x192", "type": "image/png"},
			{"src": "/static/icons/hammock.png", "sizes": "512x512", "type": "image/png"},
		},
	})
}

// A page needs a service worker to count as an app; this one does nothing.
func (s *Server) worker(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte("self.addEventListener('install', () => self.skipWaiting());\nself.addEventListener('fetch', () => {});\n"))
}

// open shows any web page on the PC.
func (s *Server) open(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if !guard(w, r, &req) {
		return
	}
	if !s.paired(r) {
		fail(w, http.StatusUnauthorized, needPairing)
		return
	}
	if s.openFn == nil {
		fail(w, 503, "Not available")
		return
	}
	if err := s.openFn(req.URL); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) privateOK() bool {
	if s.ext == nil {
		return false
	}
	ok, _ := s.ext.PrivateOK()
	return ok
}

// devEval is for writing service rules: it runs a script in the open page.
// Dev mode only, and only from this computer.
func (s *Server) devEval(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Expr string `json:"expr"`
	}
	if !guard(w, r, &req) {
		return
	}
	if !isLocal(r) {
		fail(w, 403, "Only at the PC")
		return
	}
	out, err := s.evalFn(req.Expr)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

// chromeRestart closes Chrome and opens it again without the debugging bar.
// Only from the PC itself: it closes the windows in front of whoever is there.
func (s *Server) chromeRestart(w http.ResponseWriter, r *http.Request) {
	if !guard(w, r, &struct{}{}) {
		return
	}
	if !isLocal(r) {
		fail(w, 403, "Do this at the PC")
		return
	}
	go func() {
		time.Sleep(400 * time.Millisecond) // let this answer reach the page first
		if err := restartChrome(s.cfg); err != nil {
			log.Printf("restart chrome: %v", err)
		}
	}()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// favorites lists the pages kept on the start screen, and says whether the
// page open right now is one of them. Paired phones only: it is a list of
// what someone likes to visit.
func (s *Server) favorites(w http.ResponseWriter, r *http.Request) {
	if !s.paired(r) {
		fail(w, http.StatusUnauthorized, needPairing)
		return
	}
	out := struct {
		List    []Favorite `json:"list"`
		URL     string     `json:"url"`
		Title   string     `json:"title"`
		Current bool       `json:"current"`
	}{List: s.cfg.FavoritesCopy()}
	if s.pageFn != nil {
		out.URL, out.Title = s.pageFn()
	}
	for _, f := range out.List {
		out.Current = out.Current || (out.URL != "" && f.URL == out.URL)
	}
	writeJSON(w, 200, out)
}

// favorite keeps the open page (or the one named) or forgets it.
func (s *Server) favorite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL   string `json:"url"`
		Title string `json:"title"`
		On    bool   `json:"on"`
	}
	if !guard(w, r, &req) {
		return
	}
	if !s.paired(r) {
		fail(w, http.StatusUnauthorized, needPairing)
		return
	}
	if req.URL == "" && s.pageFn != nil {
		req.URL, req.Title = s.pageFn()
	}
	if !strings.HasPrefix(req.URL, "http://") && !strings.HasPrefix(req.URL, "https://") {
		fail(w, http.StatusConflict, "There is no page to keep right now")
		return
	}
	if len(req.URL) > 2000 {
		fail(w, http.StatusConflict, "That address is too long to keep")
		return
	}
	if req.Title = strings.TrimSpace(req.Title); req.Title == "" {
		req.Title = req.URL
	}
	if len(req.Title) > 120 {
		req.Title = req.Title[:120]
	}
	s.cfg.SetFavorite(Favorite{Title: req.Title, URL: req.URL}, req.On)
	if err := s.cfg.Save(); err != nil {
		fail(w, 500, "Couldn't save")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// profile is the phone answering "Who's watching?".
func (s *Server) profile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !guard(w, r, &req) {
		return
	}
	if s.whoFn == nil {
		fail(w, 503, "Not available")
		return
	}
	if err := s.whoFn(req.Name); err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// tabs lists what is open in the PC's Chrome, for paired phones only.
func (s *Server) tabs(w http.ResponseWriter, r *http.Request) {
	if !s.paired(r) {
		fail(w, http.StatusUnauthorized, needPairing)
		return
	}
	if s.tabsFn == nil {
		writeJSON(w, 200, []TabInfo{})
		return
	}
	list, err := s.tabsFn()
	if err != nil && strings.Contains(err.Error(), "unknown op") {
		err = errors.New("Chrome on the PC needs a restart. Quit Chrome there and open it again.")
	}
	if err != nil {
		fail(w, 503, err.Error())
		return
	}
	if list == nil {
		list = []TabInfo{}
	}
	writeJSON(w, 200, list)
}

func (s *Server) adopt(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tab int `json:"tab"`
	}
	if !guard(w, r, &req) {
		return
	}
	if !s.paired(r) {
		fail(w, http.StatusUnauthorized, needPairing)
		return
	}
	if s.adoptFn == nil {
		fail(w, 503, "Not available")
		return
	}
	if err := s.adoptFn(req.Tab); err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

const needPairing = "Scan the code on the PC's setup page with this phone once. After that you can open and control any page."

// view is a picture of the page, for tapping on.
func (s *Server) view(w http.ResponseWriter, r *http.Request) {
	if !s.paired(r) {
		fail(w, http.StatusUnauthorized, needPairing)
		return
	}
	if s.shotFn == nil {
		fail(w, 503, "Not available")
		return
	}
	img, err := s.shotFn()
	if err != nil {
		fail(w, 503, err.Error())
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(img))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(img)
}

func (s *Server) manifest(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.rules.Rules().Get(strings.TrimSuffix(r.PathValue("id"), ".json"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name": svc.Name + " → PC", "short_name": svc.Name + " → PC",
		"start_url": "/r/" + svc.ID, "scope": "/", "display": "standalone",
		"background_color": "#0b0d12", "theme_color": "#0b0d12",
		"icons": []map[string]string{{"src": "/static/icons/" + svc.ID + ".png", "sizes": "512x512", "type": "image/png"}},
	})
}

func isLocal(r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	if s.upgrade(w, r) || s.pair(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	_ = pages.ExecuteTemplate(w, "setup.html", map[string]any{
		"All": s.views(), "Base": s.baseURL(), "OnPC": isLocal(r),
		"Version": version, "Rules": s.rules.Source(), "Profiles": s.cfg.ProfilesCopy(), "Profile": s.cfg.DefaultProfile(),
	})
}

func (s *Server) qr(w http.ResponseWriter, r *http.Request) {
	// The code carries the pairing key, so it is only shown on the PC itself.
	if !isLocal(r) {
		http.NotFound(w, r)
		return
	}
	png, err := qrcode.Encode(s.baseURL()+"/?k="+s.cfg.Key, qrcode.Medium, 360)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(png)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// guard rejects posts that didn't come from our own pages: other websites
// can't set a custom header on a cross-site request without permission.
func guard(w http.ResponseWriter, r *http.Request, into any) bool {
	if r.Header.Get("X-Hammock") != "1" {
		fail(w, http.StatusForbidden, "missing X-Hammock header")
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(into); err != nil {
		fail(w, http.StatusBadRequest, "bad JSON")
		return false
	}
	return true
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	if !isLocal(r) && s.paired(r) {
		// A connected phone is using the app: the setup page ticks that step.
		s.phoneSeen.Do(func() { _ = os.WriteFile(filepath.Join(s.cfg.DataDir, "phone"), []byte("1"), 0o600) })
	}
	writeJSON(w, 200, struct {
		State
		Paired bool   `json:"paired"`
		Build  string `json:"build"`
		// Private: web pages open in a private window (needs a Chrome switch).
		Private bool `json:"private"`
	}{s.ctl.State(), s.paired(r), buildID, s.privateOK()})
}

func (s *Server) launch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Service string `json:"service"`
	}
	if !guard(w, r, &req) {
		return
	}
	if err := s.ctl.Launch(req.Service); err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) cmd(w http.ResponseWriter, r *http.Request) {
	var c Cmd
	if !guard(w, r, &c) {
		return
	}
	if webCmds[c.Name] && !s.paired(r) {
		fail(w, http.StatusUnauthorized, needPairing)
		return
	}
	if err := s.ctl.Command(c); err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) saveConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Profile  string            `json:"profile"`
		Profiles map[string]string `json:"profiles"`
	}
	if !guard(w, r, &req) {
		return
	}
	clean := map[string]string{}
	for id, name := range req.Profiles {
		if _, ok := s.rules.Rules().Get(id); ok {
			clean[id] = strings.TrimSpace(name)
		}
	}
	s.cfg.SetProfiles(strings.TrimSpace(req.Profile), clean)
	if err := s.cfg.Save(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// extInfo tells the setup page whether Chrome's Hammock extension is
// connected and where its folder is.
func (s *Server) extInfo(w http.ResponseWriter, r *http.Request) {
	_, err := os.Stat(filepath.Join(s.cfg.DataDir, "phone"))
	writeJSON(w, 200, map[string]any{
		"connected": s.ext != nil && s.ext.Connected(), "folder": s.extDir,
		"private": s.privateOK(), "phone": err == nil || (!isLocal(r) && s.paired(r)),
		"bar": barState(s.cfg), // Chrome's "debugging" bar: hidden, showing, or "" when Chrome is closed
	})
}

// extShow opens Chrome's extensions page and the extension's folder on the
// PC, the two things needed to add it.
func (s *Server) extShow(w http.ResponseWriter, r *http.Request) {
	if !guard(w, r, &struct{}{}) {
		return
	}
	if !isLocal(r) {
		fail(w, 403, "Do this at the PC")
		return
	}
	exe := s.cfg.ChromePath
	if exe == "" {
		exe = findChrome()
	}
	if exe == "" || s.extDir == "" {
		fail(w, 503, "Chrome isn't installed on this PC")
		return
	}
	page := "chrome://extensions"
	if _, id := s.ext.PrivateOK(); id != "" && r.URL.Query().Get("private") == "1" {
		page += "/?id=" + id // the extension's own settings, where "Allow in Incognito" is
	}
	cmd := exec.Command(exe, page)
	if err := cmd.Start(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	go func() { _ = cmd.Wait() }()
	if r.URL.Query().Get("private") != "1" {
		revealFolder(s.extDir)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// screen answers "what is the PC showing?": the address as JSON, or the
// picture itself at /api/screen.png.
func (s *Server) screen(w http.ResponseWriter, r *http.Request) {
	if s.screenFn == nil {
		fail(w, 503, "Not available")
		return
	}
	sc, err := s.screenFn()
	if err != nil {
		fail(w, 503, err.Error())
		return
	}
	if strings.HasSuffix(r.URL.Path, ".png") {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(sc.PNG)
		return
	}
	writeJSON(w, 200, sc)
}

func (s *Server) doctor(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.checks(false))
}

func (s *Server) checks(fix bool) []Check {
	out := allChecks(s.cfg, s.rules, fix)
	if s.ext == nil || s.cfg.OwnWindow || s.cfg.Headless {
		return out
	}
	h := Check{Name: "One-tap install on the phone", OK: true, Detail: "ready (the phone's address uses https)"}
	if s.secure.host() == "" {
		h.OK, h.Detail = false, "not available right now, so the phone uses http and Chrome's menu to add the icon"
		h.Fix = "Needs internet on the PC for the free local-ip.sh certificate, and a router that lets that name resolve"
	}
	out = append(out, h)
	pv := Check{Name: "Private window for web pages", OK: true, Detail: "on: pages you open from the phone leave nothing behind"}
	if !s.privateOK() {
		pv.OK, pv.Detail = false, "off: pages open in the normal Chrome window"
		pv.Fix = "In Chrome on the PC: Extensions, Hammock, Details, then switch on \"Allow in Incognito\""
	}
	out = append(out, pv)
	c := Check{Name: "Hammock extension in Chrome", Fix: "Add it from step 1 on this page, and keep Chrome open on the PC"}
	if s.ext.Connected() {
		c.OK, c.Detail = true, "connected"
	} else {
		c.Detail = "not answering (Chrome is closed, or the extension isn't added yet)"
	}
	return append([]Check{c}, out...)
}

func allChecks(cfg *Config, rules *RuleStore, fix bool) []Check {
	var out []Check
	c := Check{Name: "Chrome is installed", Fix: "Install Google Chrome, or set chromePath in config.json"}
	exe := cfg.ChromePath
	if exe == "" {
		exe = findChrome()
	}
	if exe != "" {
		c.OK, c.Detail = true, exe
	} else {
		c.Detail = "couldn't find Chrome or Edge"
	}
	out = append(out, c)
	out = append(out, platChecks(fix)...)
	out = append(out, Check{
		Name: "Address the phone uses", OK: true,
		Detail: fmt.Sprintf("http://%s:%d — reserve this IP for the PC in your router so the home-screen icons keep working", lanIP(), cfg.Port),
	})
	out = append(out, Check{Name: "Service rules", OK: true, Detail: rules.Source()})
	return out
}
