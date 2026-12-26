package main

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The Hammock extension lives in the PC's everyday Chrome, the one that is
// already signed in to everything. It opens one window for Hammock and passes
// DevTools commands to it. Chrome refuses that kind of control from outside
// on the everyday profile, and sign-ins can't be copied out of it, so an
// extension the owner installs is the way in.
//
// The extension asks the agent for work (a held-open request to /ext/poll)
// and posts answers to /ext/push. Both are loopback only.

//go:embed extension
var extensionFS embed.FS

// writeExtension puts the extension where Chrome can load it from and
// returns the folder.
func writeExtension(cfg *Config) (string, error) {
	dir := filepath.Join(cfg.DataDir, "extension")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return dir, err
	}
	entries, err := extensionFS.ReadDir("extension")
	if err != nil {
		return dir, err
	}
	for _, e := range entries {
		b, err := extensionFS.ReadFile("extension/" + e.Name())
		if err != nil {
			return dir, err
		}
		if e.Name() == "sw.js" {
			b = []byte(strings.Replace(string(b), "const PORT = 7878;", "const PORT = "+strconv.Itoa(cfg.Port)+";", 1))
			b = []byte(strings.Replace(string(b), `const VERSION = "dev";`, `const VERSION = "`+extVersion+`";`, 1))
		}
		if old, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil && string(old) == string(b) {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), b, 0o644); err != nil {
			return dir, err
		}
	}
	return dir, nil
}

// extVersion changes with the extension's files; the extension reloads
// itself when the copy on disk is newer than the one running.
var extVersion = func() string {
	h := sha256.New()
	entries, _ := extensionFS.ReadDir("extension")
	for _, e := range entries {
		b, _ := extensionFS.ReadFile("extension/" + e.Name())
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

type extCmd struct {
	ID         int    `json:"id"`
	Op         string `json:"op"` // open | close | cdp
	Method     string `json:"method,omitempty"`
	Params     any    `json:"params,omitempty"`
	Session    string `json:"session,omitempty"`
	Fullscreen bool   `json:"fullscreen,omitempty"`
	Tab        int    `json:"tab,omitempty"`
	Private    bool   `json:"private,omitempty"`
	Guard      bool   `json:"guard,omitempty"`
	Strict     bool   `json:"strict,omitempty"`
}

type extReply struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

type extEvent struct {
	Event   string          `json:"event"` // cdp | closed | notice
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Session string          `json:"session"`
}

// ExtHub is the agent's end of the conversation with the extension.
type ExtHub struct {
	token string

	mu       sync.Mutex
	next     int
	queue    []extCmd
	wake     chan struct{}
	pending  map[int]chan extReply
	polls    int
	lastPoll time.Time
	onEvent  func(extEvent)
	// onConnect runs when the extension shows up after being away.
	onConnect func()
	// What the extension says about itself each time it asks for work.
	extID      string
	canPrivate bool
}

// PrivateOK says whether web pages can open in a private window, and gives
// the extension's id so the setup page can point at its settings.
func (h *ExtHub) PrivateOK() (ok bool, id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.canPrivate, h.extID
}

func newExtHub(dataDir string) *ExtHub {
	h := &ExtHub{wake: make(chan struct{}, 1), pending: map[int]chan extReply{}}
	// The extension remembers this token from its first conversation and
	// ignores anything on this port that doesn't know it.
	path := filepath.Join(dataDir, "extension-token")
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		h.token = strings.TrimSpace(string(b))
	} else {
		raw := make([]byte, 24)
		_, _ = rand.Read(raw)
		h.token = hex.EncodeToString(raw)
		_ = os.MkdirAll(dataDir, 0o755)
		_ = os.WriteFile(path, []byte(h.token), 0o600)
	}
	return h
}

// Connected reports whether the extension is asking for work right now.
func (h *ExtHub) Connected() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.polls > 0 || time.Since(h.lastPoll) < 4*time.Second
}

var errNoExtension = errors.New("Chrome on the PC isn't answering. Open Chrome there, or add the Hammock extension from the setup page.")

func (h *ExtHub) call(timeout time.Duration, c extCmd) (json.RawMessage, error) {
	if !h.Connected() {
		return nil, errNoExtension
	}
	ch := make(chan extReply, 1)
	h.mu.Lock()
	h.next++
	c.ID = h.next
	h.pending[c.ID] = ch
	h.queue = append(h.queue, c)
	h.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
	select {
	case r := <-ch:
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
		return r.Result, nil
	case <-time.After(timeout):
		h.mu.Lock()
		delete(h.pending, c.ID)
		h.mu.Unlock()
		return nil, errors.New("Chrome took too long to answer")
	}
}

func loopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Only the extension on this computer may talk here: a web page can't send
// the header, and another device isn't on loopback.
func extAllowed(w http.ResponseWriter, r *http.Request) bool {
	if !loopback(r) || r.Header.Get("X-Hammock-Ext") != "1" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	return true
}

func (h *ExtHub) poll(w http.ResponseWriter, r *http.Request) {
	if !extAllowed(w, r) {
		return
	}
	h.mu.Lock()
	back := h.polls == 0 && time.Since(h.lastPoll) > 4*time.Second
	h.polls++
	if id := r.URL.Query().Get("id"); id != "" {
		h.extID, h.canPrivate = id, r.URL.Query().Get("private") == "1"
	}
	onConnect := h.onConnect
	h.mu.Unlock()
	if back && onConnect != nil {
		go onConnect()
	}
	defer func() {
		h.mu.Lock()
		h.polls--
		h.lastPoll = time.Now()
		h.mu.Unlock()
	}()
	deadline := time.After(20 * time.Second)
	for {
		h.mu.Lock()
		cmds := h.queue
		h.queue = nil
		h.mu.Unlock()
		if len(cmds) > 0 {
			writeJSON(w, 200, map[string]any{"token": h.token, "ext": extVersion, "cmds": cmds})
			return
		}
		select {
		case <-h.wake:
		case <-deadline:
			writeJSON(w, 200, map[string]any{"token": h.token, "ext": extVersion, "cmds": []extCmd{}})
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (h *ExtHub) push(w http.ResponseWriter, r *http.Request) {
	if !extAllowed(w, r) {
		return
	}
	var body struct {
		Results []extReply `json:"results"`
		Events  []extEvent `json:"events"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20)).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	h.mu.Lock()
	var chans []chan extReply
	for _, res := range body.Results {
		chans = append(chans, h.pending[res.ID])
		delete(h.pending, res.ID)
	}
	onEvent := h.onEvent
	h.mu.Unlock()
	for i, ch := range chans {
		if ch != nil {
			ch <- body.Results[i]
		}
	}
	if onEvent != nil {
		for _, ev := range body.Events {
			onEvent(ev)
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// extBrowser is a window in the everyday Chrome, reached through the hub.
type extBrowser struct {
	onNotice func(kind, host string) // a pop-up was closed or a redirect undone
	private  bool                    // open in a private window (web pages, not services)
	hub      *ExtHub
	cfg      *Config

	mu       sync.Mutex
	open     bool
	uaSet    bool
	sessions map[frame]bool
}

// Alive says whether the window is still there. A gap in the connection is
// not a closed window: only Chrome saying so ends it.
func (b *extBrowser) Alive() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open && b.hub.away() < 2*time.Minute // Chrome itself has gone
}

// away is how long the extension has been silent.
func (h *ExtHub) away() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.polls > 0 {
		return 0
	}
	return time.Since(h.lastPoll)
}

// TabInfo is a page open in the PC's Chrome.
type TabInfo struct {
	ID      int    `json:"id"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Icon    string `json:"icon"`
	Active  bool   `json:"active"`
	Audible bool   `json:"audible"`
	Current bool   `json:"current"` // the one Hammock controls now
}

func (h *ExtHub) tabs() ([]TabInfo, error) {
	raw, err := h.call(8*time.Second, extCmd{Op: "tabs"})
	if err != nil {
		return nil, err
	}
	var r struct {
		Tabs  []TabInfo `json:"tabs"`
		Total int       `json:"total"`
		Seen  int       `json:"seen"`
	}
	err = json.Unmarshal(raw, &r)
	if err == nil && r.Total > 0 && r.Seen == 0 {
		// Chrome hides every address until the extension is reloaded with its new permission.
		return nil, errors.New("Chrome on the PC needs a restart before it can show its tabs. Quit Chrome there and open it again.")
	}
	log.Printf("tabs: %d open, %d with an address, %d listed", r.Total, r.Seen, len(r.Tabs))
	return r.Tabs, err
}

// attachTo makes this browser stand for a tab that is already open: one the
// user picked (adopt), or the one Hammock had before the agent restarted.
func (b *extBrowser) attachTo(c extCmd) (title, url string, open bool, err error) {
	raw, err := b.hub.call(10*time.Second, c)
	if err != nil {
		return "", "", false, err
	}
	var r struct {
		Open  *bool  `json:"open"`
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	_ = json.Unmarshal(raw, &r)
	if r.Open != nil && !*r.Open {
		return "", "", false, nil
	}
	b.mu.Lock()
	b.open, b.sessions = true, map[frame]bool{}
	b.mu.Unlock()
	b.hub.mu.Lock()
	b.hub.onEvent = b.event
	b.hub.mu.Unlock()
	_ = b.cdp("", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true}, nil)
	return r.Title, r.URL, true, nil
}

func (b *extBrowser) event(ev extEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case ev.Event == "closed":
		b.open = false
	case ev.Event == "notice":
		if b.onNotice != nil {
			go b.onNotice(ev.Method, ev.Session)
		}
	case ev.Method == "Target.attachedToTarget":
		var p struct {
			SessionID  string `json:"sessionId"`
			TargetInfo struct {
				Type string `json:"type"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.TargetInfo.Type == "iframe" && b.sessions != nil {
			b.sessions[frame(p.SessionID)] = true
		}
	case ev.Method == "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil {
			delete(b.sessions, frame(p.SessionID))
		}
	}
}

func (b *extBrowser) cdp(f frame, method string, params any, out any) error {
	raw, err := b.hub.call(15*time.Second, extCmd{Op: "cdp", Method: method, Params: params, Session: string(f)})
	if err != nil {
		return err
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// startChrome opens the everyday Chrome when it isn't running, so its
// extension can connect.
func startChrome(cfg *Config) error {
	exe := chromeExe(cfg)
	if exe == "" {
		return errors.New("Chrome isn't installed on this PC")
	}
	return launchChrome(exe)
}

func (b *extBrowser) Open(ua, url string) error {
	if !b.hub.Connected() {
		// The extension looks for the agent at least every 30s; a Chrome
		// that had to be started connects as soon as it is up.
		if err := startChrome(b.cfg); err != nil {
			return err
		}
		deadline := time.Now().Add(40 * time.Second)
		for !b.hub.Connected() {
			if time.Now().After(deadline) {
				return errNoExtension
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	b.mu.Lock()
	if b.sessions == nil {
		b.sessions = map[frame]bool{}
	}
	b.mu.Unlock()
	b.hub.mu.Lock()
	b.hub.onEvent = b.event
	b.hub.mu.Unlock()
	if _, err := b.hub.call(20*time.Second, extCmd{Op: "open", Fullscreen: b.cfg.Kiosk, Private: b.private}); err != nil {
		return fmt.Errorf("Couldn't open a Chrome window on the PC: %v", err)
	}
	b.mu.Lock()
	b.open = true
	wasSet := b.uaSet
	b.uaSet = ua != ""
	b.mu.Unlock()
	if ua != "" || wasSet {
		_ = b.cdp("", "Emulation.setUserAgentOverride", map[string]any{"userAgent": ua}, nil)
	}
	// Cross-site iframes show up as their own sessions.
	_ = b.cdp("", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true}, nil)
	if err := b.Navigate(url); err != nil {
		if !b.Alive() {
			return errClosed
		}
		log.Printf("navigate %s: %v (continuing)", url, err)
	}
	return nil
}

func (b *extBrowser) Navigate(url string) error {
	var r struct {
		ErrorText string `json:"errorText"`
	}
	if err := b.cdp("", "Page.navigate", map[string]any{"url": url}, &r); err != nil {
		return err
	}
	if r.ErrorText != "" {
		return errors.New(r.ErrorText)
	}
	return nil
}

func (b *extBrowser) Eval(f frame, expr string, out any) error {
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	// userGesture lets play() and fullscreen work the way a click would.
	err := b.cdp(f, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true, "userGesture": true}, &r)
	if err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		return fmt.Errorf("script: %s %s", r.ExceptionDetails.Text, r.ExceptionDetails.Exception.Description)
	}
	if out == nil || len(r.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(r.Result.Value, out)
}

func (b *extBrowser) Frames() []frame {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []frame
	for f := range b.sessions {
		out = append(out, f)
	}
	return out
}

func (b *extBrowser) Click(x, y float64) error {
	mouse := func(kind string, extra map[string]any) error {
		p := map[string]any{"type": kind, "x": x, "y": y}
		for k, v := range extra {
			p[k] = v
		}
		return b.cdp("", "Input.dispatchMouseEvent", p, nil)
	}
	if err := mouse("mouseMoved", nil); err != nil {
		return err
	}
	time.Sleep(120 * time.Millisecond)
	press := map[string]any{"button": "left", "buttons": 1, "clickCount": 1}
	if err := mouse("mousePressed", press); err != nil {
		return err
	}
	return mouse("mouseReleased", map[string]any{"button": "left", "clickCount": 1})
}

type keyDef struct {
	key, code, text string
	vk              int
}

var extKeys = map[string]keyDef{
	"up": {"ArrowUp", "ArrowUp", "", 38}, "down": {"ArrowDown", "ArrowDown", "", 40},
	"left": {"ArrowLeft", "ArrowLeft", "", 37}, "right": {"ArrowRight", "ArrowRight", "", 39},
	"enter": {"Enter", "Enter", "\r", 13}, "back": {"Escape", "Escape", "", 27}, "tab": {"Tab", "Tab", "", 9},
	"space": {" ", "Space", " ", 32}, "f": {"f", "KeyF", "f", 70}, "m": {"m", "KeyM", "m", 77},
	"backspace": {"Backspace", "Backspace", "", 8},
}

func (b *extBrowser) Key(name string) error {
	k, ok := extKeys[name]
	if !ok {
		return fmt.Errorf("unknown key %q", name)
	}
	p := map[string]any{"type": "rawKeyDown", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.vk, "nativeVirtualKeyCode": k.vk}
	if k.text != "" {
		p["type"], p["text"], p["unmodifiedText"] = "keyDown", k.text, k.text
	}
	if err := b.cdp("", "Input.dispatchKeyEvent", p, nil); err != nil {
		return err
	}
	return b.cdp("", "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.vk, "nativeVirtualKeyCode": k.vk}, nil)
}

func (b *extBrowser) Screen() (Screen, error) {
	var s Screen
	if err := b.Eval("", `({url: location.href, title: document.title})`, &s); err != nil {
		return s, err
	}
	var shot struct {
		Data string `json:"data"`
	}
	if err := b.cdp("", "Page.captureScreenshot", map[string]any{"format": "png"}, &shot); err != nil {
		return s, err
	}
	png, err := base64.StdEncoding.DecodeString(shot.Data)
	s.PNG = png
	return s, err
}

func (b *extBrowser) Shot() ([]byte, float64, float64, error) {
	var size struct{ W, H float64 }
	if err := b.Eval("", `({W: innerWidth, H: innerHeight})`, &size); err != nil {
		return nil, 0, 0, err
	}
	var shot struct {
		Data string `json:"data"`
	}
	if err := b.cdp("", "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 45, "optimizeForSpeed": true}, &shot); err != nil {
		return nil, 0, 0, err
	}
	img, err := base64.StdEncoding.DecodeString(shot.Data)
	return img, size.W, size.H, err
}

// Focus brings Hammock's window and tab to the front.
func (b *extBrowser) Focus() { _, _ = b.hub.call(5*time.Second, extCmd{Op: "focus"}) }

// Guard sets the pop-up and redirect protection for the controlled tab.
func (b *extBrowser) Guard(on, strict bool) error {
	_, err := b.hub.call(5*time.Second, extCmd{Op: "guard", Guard: on, Strict: on && strict})
	return err
}

// Hide drops Hammock's window to the taskbar, or brings it back as it was.
func (b *extBrowser) Hide(on bool) error {
	_, err := b.hub.call(6*time.Second, extCmd{Op: "hide", Fullscreen: on})
	return err
}

// WindowFull puts Hammock's Chrome window in full screen, or back.
func (b *extBrowser) WindowFull(on bool) error {
	_, err := b.hub.call(6*time.Second, extCmd{Op: "screen", Fullscreen: on})
	return err
}

func (b *extBrowser) Move(x, y float64) error {
	return b.cdp("", "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": x, "y": y}, nil)
}

func (b *extBrowser) Scroll(x, y, dy float64) error {
	return b.cdp("", "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": 0, "deltaY": dy}, nil)
}

func (b *extBrowser) Type(text string) error {
	return b.cdp("", "Input.insertText", map[string]any{"text": text}, nil)
}

func (b *extBrowser) Close() {
	b.mu.Lock()
	was := b.open
	b.open, b.sessions = false, nil
	b.mu.Unlock()
	if was {
		_, _ = b.hub.call(8*time.Second, extCmd{Op: "close"})
	}
}
