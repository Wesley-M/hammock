package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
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
	Video       *VideoState `json:"video,omitempty"`
}

// Cmd is one button press on the remote.
type Cmd struct {
	Name string  `json:"cmd"`
	Arg  float64 `json:"arg"`
	Key  string  `json:"key"`
}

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
	tab          context.Context
	closeBrowser context.CancelFunc
	realUA       string
	videoCtx     context.Context // frame that holds the video when it isn't the top page
	frames       map[string]context.Context
	lastFrameTry time.Time
	sleepTimer   *time.Timer
	sleepAt      time.Time
	cached       *VideoState
	cachedAt     time.Time

	runMu sync.Mutex // one Chrome call at a time
}

func NewPlayer(cfg *Config, rules *RuleStore) *Player {
	p := &Player{cfg: cfg, rules: rules, phase: "idle", resumedAt: -1}
	go p.watchdog()
	return p
}

func (p *Player) setPhase(phase, msg string) {
	p.mu.Lock()
	p.phase, p.msg = phase, msg
	p.mu.Unlock()
	log.Printf("phase=%s %s", phase, msg)
}

// ---- Chrome session ----

func (p *Player) tabCtx() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tab != nil && p.tab.Err() == nil {
		return p.tab
	}
	return nil
}

func (p *Player) ensureBrowser() (context.Context, error) {
	if t := p.tabCtx(); t != nil {
		return t, nil
	}
	exe := p.cfg.ChromePath
	if exe == "" {
		exe = findChrome()
	}
	if exe == "" {
		return nil, errors.New("Chrome isn't installed on this PC")
	}
	// Very first run: start with the sign-ins the everyday Chrome already has.
	if _, err := os.Stat(p.cfg.ProfileDir); os.IsNotExist(err) && !p.cfg.Headless {
		if _, err := importSignIns(p.cfg, p.rules.Rules(), ""); err != nil {
			log.Printf("first-run import skipped: %v", err)
		}
	}
	opts := []chromedp.ExecAllocatorOption{
		chromedp.ExecPath(exe),
		chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck,
		chromedp.UserDataDir(p.cfg.ProfileDir),
		// Resume with sound without a click, and keep prompts off the big screen.
		chromedp.Flag("autoplay-policy", "no-user-gesture-required"),
		chromedp.Flag("hide-crash-restore-bubble", true),
		chromedp.Flag("disable-session-crashed-bubble", true),
		chromedp.Flag("disable-features", "Translate"),
	}
	switch {
	case p.cfg.Headless:
		opts = append(opts, chromedp.Headless, chromedp.WindowSize(1280, 720), chromedp.Flag("mute-audio", true))
	case p.cfg.Kiosk:
		opts = append(opts, chromedp.Flag("kiosk", true))
	default:
		opts = append(opts, chromedp.WindowSize(1280, 760))
	}
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	tab, tabCancel := chromedp.NewContext(allocCtx)
	var ua string
	// The first call starts the browser; it must not carry a timeout.
	err := chromedp.Do(tab, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		res, err := cdp.Call(ctx, t, browser.GetVersion, cdp.Empty{})
		ua = res.UserAgent
		return err
	}))
	if err != nil {
		tabCancel()
		allocCancel()
		return nil, fmt.Errorf("couldn't start Chrome: %w", err)
	}
	p.mu.Lock()
	p.tab = tab
	p.closeBrowser = func() { tabCancel(); allocCancel() }
	p.realUA = ua
	p.videoCtx, p.frames = nil, map[string]context.Context{}
	p.mu.Unlock()
	return tab, nil
}

func (p *Player) shutdownBrowser() {
	p.mu.Lock()
	tab, closeFn := p.tab, p.closeBrowser
	p.tab, p.closeBrowser, p.videoCtx, p.frames, p.cached = nil, nil, nil, nil, nil
	p.mu.Unlock()
	if tab == nil {
		return
	}
	if tab.Err() == nil {
		// Graceful close so cookies and the playback position get flushed.
		done := make(chan struct{})
		go func() { _ = chromedp.Cancel(tab); close(done) }()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
		}
	}
	closeFn()
}

func (p *Player) run(ctx context.Context, timeout time.Duration, actions ...chromedp.Action[chromedp.Void]) error {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return chromedp.Do(tctx, actions...)
}

// eval runs one of the inject.js helpers in the page and decodes its result.
func (p *Player) eval(ctx context.Context, expr string, out any) error {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	tctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	v, err := chromedp.Run(tctx, chromedp.Evaluate[any](injectJS+"\n"+expr))
	if err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func call[P, R any](c cdp.Command[P, R], params P) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(ctx, t, c, params)
		return err
	})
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

func (p *Player) clickAt(tab context.Context, x, y float64) error {
	return p.run(tab, 5*time.Second,
		call(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: x, Y: y}),
		chromedp.Sleep(120*time.Millisecond),
		chromedp.MouseClickXY(x, y),
	)
}

var keyMap = map[string]string{
	"up": kb.ArrowUp, "down": kb.ArrowDown, "left": kb.ArrowLeft, "right": kb.ArrowRight,
	"enter": kb.Enter, "back": kb.Escape, "tab": kb.Tab, "space": " ", "f": "f", "m": "m",
}

func (p *Player) pressKey(tab context.Context, name string) error {
	k, ok := keyMap[name]
	if !ok {
		return fmt.Errorf("unknown key %q", name)
	}
	return p.run(tab, 5*time.Second, chromedp.KeyEvent(k))
}

// Import replaces Hammock's Chrome profile with the everyday Chrome's
// sign-ins for the supported services. The window has to be closed first.
func (p *Player) Import(profile string) (ImportResult, error) {
	p.stop(false)
	return importSignIns(p.cfg, p.rules.Rules(), profile)
}

// ---- video state (top page first, then cross-site iframes) ----

func (p *Player) videoState(tab context.Context) (context.Context, VideoState) {
	p.mu.Lock()
	vctx := p.videoCtx
	p.mu.Unlock()
	var top VideoState
	if vctx != nil && vctx.Err() == nil {
		var st VideoState
		if err := p.eval(vctx, js("state"), &st); err == nil && st.Has {
			return vctx, st
		}
	}
	if err := p.eval(tab, js("state"), &top); err == nil && top.Has {
		p.mu.Lock()
		p.videoCtx = nil
		p.mu.Unlock()
		return tab, top
	}
	// Some players live in an iframe from another site; Chrome exposes those
	// as separate targets. Looking is slowish, so do it at most every 3s.
	p.mu.Lock()
	tooSoon := time.Since(p.lastFrameTry) < 3*time.Second
	if !tooSoon {
		p.lastFrameTry = time.Now()
	}
	p.mu.Unlock()
	if tooSoon {
		return tab, top
	}
	targets, err := chromedp.Targets(tab)
	if err != nil {
		return tab, top
	}
	for _, t := range targets {
		if t.Type != "iframe" {
			continue
		}
		id := string(t.TargetID)
		p.mu.Lock()
		if p.frames == nil {
			p.frames = map[string]context.Context{}
		}
		fctx := p.frames[id]
		if fctx == nil || fctx.Err() != nil {
			fctx, _ = chromedp.NewContext(tab, chromedp.WithTargetID(t.TargetID))
			p.frames[id] = fctx
			// The first call on a context attaches to the frame and must not
			// carry a timeout, or the attachment dies with it.
			ready := make(chan error, 1)
			go func(c context.Context) { ready <- chromedp.Do(c) }(fctx)
			p.mu.Unlock()
			select {
			case err := <-ready:
				if err != nil {
					continue
				}
			case <-time.After(5 * time.Second):
				continue
			}
			p.mu.Lock()
		}
		p.mu.Unlock()
		var st VideoState
		if err := p.eval(fctx, js("state"), &st); err == nil && st.Has {
			st.Title, st.URL = top.Title, top.URL
			st.Big = true
			p.mu.Lock()
			p.videoCtx = fctx
			p.mu.Unlock()
			return fctx, st
		}
	}
	return tab, top
}

// ---- launching ----

func (p *Player) Launch(id string) error {
	svc, ok := p.rules.Rules().Get(id)
	if !ok {
		return fmt.Errorf("unknown service %q", id)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	if p.launchCancel != nil {
		p.launchCancel()
	}
	p.launchCancel = cancel
	p.svc, p.phase, p.msg = svc, "waking", ""
	p.resumedAt, p.userPaused, p.cached = -1, false, nil
	p.mu.Unlock()
	go func() {
		defer cancel()
		if err := p.doLaunch(ctx, svc); err != nil && ctx.Err() == nil {
			p.setPhase("error", err.Error())
		}
	}()
	return nil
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
	if !svc.NoSettle && p.cfg.SettleSeconds > 0 {
		// Give the phone app time to save where you stopped.
		if !sleepCtx(ctx, time.Duration(p.cfg.SettleSeconds*float64(time.Second))) {
			return nil
		}
	}
	p.setPhase("opening", "")
	tab, err := p.ensureBrowser()
	if err != nil {
		return err
	}
	platWake()
	ua := svc.UserAgent
	if ua == "" {
		p.mu.Lock()
		ua = p.realUA
		p.mu.Unlock()
	}
	_ = p.run(tab, 5*time.Second, call(emulation.SetUserAgentOverride, emulation.SetUserAgentOverrideParams{UserAgent: ua}))
	if err := p.run(tab, 30*time.Second, chromedp.Navigate(svc.Home)); err != nil && ctx.Err() == nil {
		if tab.Err() != nil {
			return errors.New("Chrome was closed")
		}
		log.Printf("navigate %s: %v (continuing)", svc.Home, err)
	}
	_ = p.run(tab, 5*time.Second, call(page.BringToFront, cdp.Empty{}))
	if ctx.Err() != nil {
		return nil
	}

	p.setPhase("finding", "")
	for _, st := range svc.Steps {
		if err := p.runStep(ctx, tab, svc, st); err != nil {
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

	p.setPhase("starting", "")
	st, err := p.waitVideo(ctx, tab, svc, 45*time.Second)
	if err != nil {
		return err
	}
	if svc.FullscreenKey != "" {
		_ = p.pressKey(tab, svc.FullscreenKey)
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
func (p *Player) poll(ctx, tab context.Context, timeout time.Duration, expr string) (point, bool) {
	deadline := time.Now().Add(timeout)
	for {
		var pt point
		if err := p.eval(tab, expr, &pt); err == nil && pt.Found {
			return pt, true
		}
		if time.Now().After(deadline) || tab.Err() != nil || !sleepCtx(ctx, 700*time.Millisecond) {
			return pt, false
		}
	}
}

func (p *Player) runStep(ctx, tab context.Context, svc Service, st Step) error {
	switch st.Op {
	case "profile":
		p.pickProfile(tab, svc)
		return nil
	case "rail":
		// A "Who's watching?" screen can sit in front of the home page, so
		// while the rail is missing, look for the profile tile as well.
		deadline := time.Now().Add(stepTimeout(st, 25))
		var pt point
		var lastPick time.Time
		picks := 0
		for {
			if err := p.eval(tab, js("rail", st.Text, st.Link), &pt); err == nil && pt.Found {
				break
			}
			if picks < 2 && time.Since(lastPick) > 4*time.Second && p.pickProfile(tab, svc) {
				picks++
				lastPick = time.Now()
				deadline = deadline.Add(8 * time.Second)
			}
			if time.Now().After(deadline) || tab.Err() != nil || !sleepCtx(ctx, 700*time.Millisecond) {
				var login bool
				if err := p.eval(tab, js("login"), &login); err == nil && login {
					return fmt.Errorf("%s is asking you to sign in. On the setup page, copy your sign-ins from Chrome, or sign in on the PC.", svc.Name)
				}
				return fmt.Errorf("Couldn't find “Continue Watching” on %s. Check the PC is signed in and the right profile is picked.", svc.Name)
			}
		}
		if st.Nav && pt.Href != "" {
			if err := p.run(tab, 30*time.Second, chromedp.Navigate(pt.Href)); err != nil && tab.Err() == nil {
				log.Printf("navigate tile: %v (continuing)", err)
			}
			return nil
		}
		sleepCtx(ctx, 300*time.Millisecond)
		return p.clickAt(tab, pt.X, pt.Y)
	case "click":
		pt, ok := p.poll(ctx, tab, stepTimeout(st, 10), js("css", st.Selector))
		if !ok {
			return fmt.Errorf("%s: couldn't find %s", svc.Name, st.Selector)
		}
		return p.clickAt(tab, pt.X, pt.Y)
	case "clickText":
		pt, ok := p.poll(ctx, tab, stepTimeout(st, 10), js("text", st.Text))
		if !ok {
			return fmt.Errorf("%s: couldn't find a “%s” button", svc.Name, st.Text)
		}
		return p.clickAt(tab, pt.X, pt.Y)
	case "goto":
		return p.run(tab, 30*time.Second, chromedp.Navigate(st.URL))
	case "sleep":
		sleepCtx(ctx, stepTimeout(st, 1))
		return nil
	case "key":
		return p.pressKey(tab, st.Key)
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
	tab := p.tabCtx()
	if tab == nil || tab.Err() != nil {
		return Screen{}, fmt.Errorf("Chrome isn't open on the PC")
	}
	p.runMu.Lock()
	defer p.runMu.Unlock()
	tctx, cancel := context.WithTimeout(tab, 8*time.Second)
	defer cancel()
	var s Screen
	var err error
	if s.URL, err = chromedp.Run(tctx, chromedp.Location()); err != nil {
		return s, err
	}
	s.Title, _ = chromedp.Run(tctx, chromedp.Title())
	s.PNG, err = chromedp.Run(tctx, chromedp.CaptureScreenshot())
	return s, err
}

// pickProfile clicks the configured profile if a tile for it is on screen.
func (p *Player) pickProfile(tab context.Context, svc Service) bool {
	name := p.cfg.Profile(svc.ID)
	if name == "" {
		return false
	}
	var pt point
	if err := p.eval(tab, js("profile", name), &pt); err != nil || !pt.Found {
		return false
	}
	log.Printf("picking profile %q", name)
	return p.clickAt(tab, pt.X, pt.Y) == nil
}

// waitVideo waits for the show itself to be playing: a large, unmuted video
// whose clock is moving. Muted hero trailers on browse pages don't count.
func (p *Player) waitVideo(ctx, tab context.Context, svc Service, timeout time.Duration) (VideoState, error) {
	deadline := time.Now().Add(timeout)
	var lastT float64 = -1
	var lastClick time.Time
	pausedPolls := 0
	for {
		vctx, st := p.videoState(tab)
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
					_ = p.eval(vctx, js("cmd", "play", 0, svc.Seek), &r)
					pausedPolls = 0
				}
			} else if svc.ResumeText != "" && time.Since(lastClick) > 3*time.Second {
				// A details page instead of the player: press its Resume button.
				var pt point
				if err := p.eval(tab, js("text", svc.ResumeText), &pt); err == nil && pt.Found {
					_ = p.clickAt(tab, pt.X, pt.Y)
					lastClick = time.Now()
				}
			}
		}
		if tab.Err() != nil {
			return st, errors.New("Chrome was closed")
		}
		if time.Now().After(deadline) {
			return st, fmt.Errorf("Opened %s but playback didn't start. Use the arrows below or try again.", svc.Name)
		}
		if !sleepCtx(ctx, 700*time.Millisecond) {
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
	case "volUp", "volDown", "mute":
		dir := map[string]int{"volUp": 1, "volDown": -1, "mute": 0}[c.Name]
		if platVolume(dir) {
			return nil
		}
	}

	tab := p.tabCtx()
	if tab == nil {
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
		vctx, _ := p.videoState(tab)
		r.Ok = false
		_ = p.eval(vctx, js("cmd", name, arg, svc.Seek), &r)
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
		return p.pressKey(tab, "space")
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
			if err := p.pressKey(tab, key); err != nil {
				return err
			}
		}
		return nil
	case "seekTo":
		if !video("seekTo", c.Arg) {
			return errors.New("Can't jump to a time on this player; use the skip buttons")
		}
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
		return p.pressKey(tab, c.Key)
	case "skip", "next":
		pat, what := svc.SkipText, "skip"
		if c.Name == "next" {
			pat, what = svc.NextText, "play next"
		}
		var pt point
		if err := p.eval(tab, js("text", pat), &pt); err != nil || !pt.Found {
			return fmt.Errorf("Nothing to %s right now", what)
		}
		return p.clickAt(tab, pt.X, pt.Y)
	}
	return fmt.Errorf("unknown command %q", c.Name)
}

// stop pauses first so the site saves the position, then closes the window.
func (p *Player) stop(displayOff bool) {
	p.mu.Lock()
	if p.launchCancel != nil {
		p.launchCancel()
	}
	svc := p.svc
	p.mu.Unlock()
	if tab := p.tabCtx(); tab != nil {
		vctx, st := p.videoState(tab)
		if st.Has && !st.Paused {
			var r struct{ Ok bool }
			_ = p.eval(vctx, js("cmd", "pause", 0, svc.Seek), &r)
			time.Sleep(1500 * time.Millisecond)
		}
	}
	p.shutdownBrowser()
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
		Phase: p.phase, Message: p.msg, ResumedAt: p.resumedAt,
	}
	if !p.sleepAt.IsZero() {
		s.SleepAt = p.sleepAt.Unix()
	}
	cached, fresh := p.cached, time.Since(p.cachedAt) < 600*time.Millisecond
	p.mu.Unlock()

	tab := p.tabCtx()
	if tab == nil {
		return s
	}
	if cached == nil || !fresh {
		_, st := p.videoState(tab)
		cached = &st
		p.mu.Lock()
		p.cached, p.cachedAt = cached, time.Now()
		p.mu.Unlock()
	}
	if cached.Has {
		s.Video = cached
	}
	return s
}

// watchdog notices a closed Chrome window and answers "Are you still
// watching?" prompts so nobody has to walk to the PC.
func (p *Player) watchdog() {
	for {
		time.Sleep(5 * time.Second)
		p.mu.Lock()
		phase, svc, userPaused, hadTab := p.phase, p.svc, p.userPaused, p.tab != nil
		p.mu.Unlock()
		tab := p.tabCtx()
		if tab == nil {
			if hadTab && phase != "idle" {
				p.shutdownBrowser()
				p.setPhase("idle", "")
			}
			continue
		}
		if phase != "playing" || userPaused || svc.StillWatchingText == "" {
			continue
		}
		if _, st := p.videoState(tab); st.Has && st.Paused && !st.Ended {
			var pt point
			if err := p.eval(tab, js("text", svc.StillWatchingText), &pt); err == nil && pt.Found {
				log.Printf("dismissing still-watching prompt")
				_ = p.clickAt(tab, pt.X, pt.Y)
			}
		}
	}
}
