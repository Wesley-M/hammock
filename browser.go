package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// frame names where to run script: "" is the page itself, anything else a
// cross-site iframe inside it.
type frame string

// Browser is the one window Hammock plays in.
type Browser interface {
	// Open shows the window (starting Chrome if needed) and loads url.
	// ua overrides the user agent; "" means Chrome's own.
	Open(ua, url string) error
	Alive() bool
	Eval(f frame, expr string, out any) error
	Frames() []frame
	Navigate(url string) error
	Click(x, y float64) error
	Move(x, y float64) error
	Key(name string) error
	Screen() (Screen, error)
	// Shot is a quick picture of the page plus its size in page pixels.
	Shot() (img []byte, w, h float64, err error)
	Scroll(x, y, dy float64) error
	Type(text string) error
	Close()
}

var errClosed = errors.New("Chrome was closed")

// windowBrowser is a separate Chrome with its own profile, controlled
// directly. It starts signed out, so it is only used by tests and by people
// who set "ownWindow".
type windowBrowser struct {
	cfg *Config

	mu     sync.Mutex
	tab    context.Context
	cancel func()
	realUA string
	frames map[frame]context.Context

	runMu sync.Mutex // one Chrome call at a time
}

func (w *windowBrowser) tabCtx() context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.tab != nil && w.tab.Err() == nil {
		return w.tab
	}
	return nil
}

func (w *windowBrowser) Alive() bool { return w.tabCtx() != nil }

func (w *windowBrowser) start() (context.Context, error) {
	if t := w.tabCtx(); t != nil {
		return t, nil
	}
	exe := w.cfg.ChromePath
	if exe == "" {
		exe = findChrome()
	}
	if exe == "" {
		return nil, errors.New("Chrome isn't installed on this PC")
	}
	opts := []chromedp.ExecAllocatorOption{
		chromedp.ExecPath(exe),
		chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck,
		chromedp.UserDataDir(w.cfg.ProfileDir),
		// Resume with sound without a click, and keep prompts off the big screen.
		chromedp.Flag("autoplay-policy", "no-user-gesture-required"),
		chromedp.Flag("hide-crash-restore-bubble", true),
		chromedp.Flag("disable-session-crashed-bubble", true),
		chromedp.Flag("disable-features", "Translate"),
	}
	switch {
	case w.cfg.Headless:
		opts = append(opts, chromedp.Headless, chromedp.WindowSize(1280, 720), chromedp.Flag("mute-audio", true))
	case w.cfg.Kiosk:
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
	w.mu.Lock()
	w.tab = tab
	w.cancel = func() { tabCancel(); allocCancel() }
	w.realUA = ua
	w.frames = map[frame]context.Context{}
	w.mu.Unlock()
	return tab, nil
}

func (w *windowBrowser) do(ctx context.Context, timeout time.Duration, actions ...chromedp.Action[chromedp.Void]) error {
	w.runMu.Lock()
	defer w.runMu.Unlock()
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return chromedp.Do(tctx, actions...)
}

func call[P, R any](c cdp.Command[P, R], params P) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(ctx, t, c, params)
		return err
	})
}

func (w *windowBrowser) Open(ua, url string) error {
	tab, err := w.start()
	if err != nil {
		return err
	}
	if ua == "" {
		ua = w.realUA
	}
	_ = w.do(tab, 5*time.Second, call(emulation.SetUserAgentOverride, emulation.SetUserAgentOverrideParams{UserAgent: ua}))
	if err := w.Navigate(url); err != nil {
		if !w.Alive() {
			return errClosed
		}
		log.Printf("navigate %s: %v (continuing)", url, err)
	}
	_ = w.do(tab, 5*time.Second, call(page.BringToFront, cdp.Empty{}))
	return nil
}

func (w *windowBrowser) Navigate(url string) error {
	tab := w.tabCtx()
	if tab == nil {
		return errClosed
	}
	return w.do(tab, 30*time.Second, chromedp.Navigate(url))
}

func (w *windowBrowser) Eval(f frame, expr string, out any) error {
	ctx := w.tabCtx()
	if ctx == nil {
		return errClosed
	}
	if f != "" {
		w.mu.Lock()
		ctx = w.frames[f]
		w.mu.Unlock()
		if ctx == nil || ctx.Err() != nil {
			return errors.New("that frame is gone")
		}
	}
	w.runMu.Lock()
	defer w.runMu.Unlock()
	tctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	// Like the extension's window: promises are waited for, and the script
	// counts as something the user did (so play and full screen are allowed).
	yes := true
	wait := strings.HasPrefix(expr, "Promise.resolve(") // only wait when asked to; play() may never settle
	var res runtime.EvaluateResult
	_, err := chromedp.Run(tctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		r, err := cdp.Call(ctx, t, runtime.Evaluate, runtime.EvaluateParams{Expression: expr, ReturnByValue: &yes, AwaitPromise: &wait, UserGesture: &yes})
		res = r
		return err
	}))
	if err != nil {
		return err
	}
	if res.ExceptionDetails != nil {
		return fmt.Errorf("script failed: %s", res.ExceptionDetails.Text)
	}
	if out == nil || res.Result == nil || len(res.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(res.Result.Value, out)
}

// Frames attaches to the page's cross-site iframes, which Chrome exposes as
// separate targets.
func (w *windowBrowser) Frames() []frame {
	tab := w.tabCtx()
	if tab == nil {
		return nil
	}
	targets, err := chromedp.Targets(tab)
	if err != nil {
		return nil
	}
	var out []frame
	for _, t := range targets {
		if t.Type != "iframe" {
			continue
		}
		id := frame(t.TargetID)
		w.mu.Lock()
		fctx := w.frames[id]
		w.mu.Unlock()
		if fctx == nil || fctx.Err() != nil {
			fctx, _ = chromedp.NewContext(tab, chromedp.WithTargetID(t.TargetID))
			// The first call on a context attaches to the frame and must not
			// carry a timeout, or the attachment dies with it.
			ready := make(chan error, 1)
			go func(c context.Context) { ready <- chromedp.Do(c) }(fctx)
			select {
			case err := <-ready:
				if err != nil {
					continue
				}
			case <-time.After(5 * time.Second):
				continue
			}
			w.mu.Lock()
			w.frames[id] = fctx
			w.mu.Unlock()
		}
		out = append(out, id)
	}
	return out
}

func (w *windowBrowser) Click(x, y float64) error {
	tab := w.tabCtx()
	if tab == nil {
		return errClosed
	}
	return w.do(tab, 5*time.Second,
		call(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: x, Y: y}),
		chromedp.Sleep(120*time.Millisecond),
		chromedp.MouseClickXY(x, y),
	)
}

var keyMap = map[string]string{
	"up": kb.ArrowUp, "down": kb.ArrowDown, "left": kb.ArrowLeft, "right": kb.ArrowRight,
	"enter": kb.Enter, "back": kb.Escape, "tab": kb.Tab, "space": " ", "f": "f", "m": "m", "backspace": kb.Backspace,
}

func (w *windowBrowser) Key(name string) error {
	k, ok := keyMap[name]
	if !ok {
		return fmt.Errorf("unknown key %q", name)
	}
	tab := w.tabCtx()
	if tab == nil {
		return errClosed
	}
	return w.do(tab, 5*time.Second, chromedp.KeyEvent(k))
}

func (w *windowBrowser) Screen() (Screen, error) {
	tab := w.tabCtx()
	if tab == nil {
		return Screen{}, errClosed
	}
	w.runMu.Lock()
	defer w.runMu.Unlock()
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

func (w *windowBrowser) Shot() ([]byte, float64, float64, error) {
	var size struct{ W, H float64 }
	if err := w.Eval("", `({W: innerWidth, H: innerHeight})`, &size); err != nil {
		return nil, 0, 0, err
	}
	tab := w.tabCtx()
	if tab == nil {
		return nil, 0, 0, errClosed
	}
	w.runMu.Lock()
	defer w.runMu.Unlock()
	tctx, cancel := context.WithTimeout(tab, 8*time.Second)
	defer cancel()
	img, err := chromedp.Run(tctx, chromedp.CaptureScreenshot())
	return img, size.W, size.H, err
}

func (w *windowBrowser) Move(x, y float64) error {
	tab := w.tabCtx()
	if tab == nil {
		return errClosed
	}
	return w.do(tab, 5*time.Second, call(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: x, Y: y}))
}

func (w *windowBrowser) Scroll(x, y, dy float64) error {
	tab := w.tabCtx()
	if tab == nil {
		return errClosed
	}
	return w.do(tab, 5*time.Second, call(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseWheel, X: x, Y: y, DeltaX: 0.01, DeltaY: dy}))
}

func (w *windowBrowser) Type(text string) error {
	tab := w.tabCtx()
	if tab == nil {
		return errClosed
	}
	return w.do(tab, 5*time.Second, call(input.InsertText, input.InsertTextParams{Text: text}))
}

func (w *windowBrowser) Close() {
	w.mu.Lock()
	tab, cancel := w.tab, w.cancel
	w.tab, w.cancel, w.frames = nil, nil, nil
	w.mu.Unlock()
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
	cancel()
}
