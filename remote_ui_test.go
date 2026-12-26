package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

// recorder plays the PC: it reports a show in progress and records commands.
type recorder struct {
	mu   sync.Mutex
	cmds []Cmd
}

func (r *recorder) Launch(string) error { return nil }
func (r *recorder) Command(c Cmd) error {
	r.mu.Lock()
	r.cmds = append(r.cmds, c)
	r.mu.Unlock()
	return nil
}
func (r *recorder) State() State {
	return State{Service: "netflix", ServiceName: "Netflix", Phase: "playing", ResumedAt: 600, Volume: 40,
		Video: &VideoState{Has: true, T: 600, D: 2400, Title: "A Show"}}
}
func (r *recorder) take() []Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.cmds
	r.cmds = nil
	return out
}

func TestRemotePadGestures(t *testing.T) {
	// A second Player only lends us its headless Chrome to open the remote in.
	browser := chromePlayer(t)
	rec := &recorder{}
	cfg := loadConfig()
	ts := httptest.NewServer((&Server{cfg: cfg, rules: NewRuleStore(cfg.DataDir), ctl: rec}).Handler())
	defer ts.Close()

	b := browser.browser()
	if err := b.Open("", ts.URL+"/r/netflix"); err != nil {
		t.Fatal(err)
	}
	win := b.(*windowBrowser)
	tab := win.tabCtx()
	time.Sleep(800 * time.Millisecond)
	var r struct{ X, Y, W, H float64 }
	if err := browser.eval(b, "", `(() => { const b = document.getElementById('pad').getBoundingClientRect(); return {X: b.left, Y: b.top, W: b.width, H: b.height}; })()`, &r); err != nil {
		t.Fatal(err)
	}
	if r.W < 200 || r.H < 150 {
		t.Fatalf("the pad should be big, got %.0f×%.0f", r.W, r.H)
	}
	mouse := func(kind input.DispatchMouseEventType, x, y float64) chromedp.Action[chromedp.Void] {
		p := input.DispatchMouseEventParams{Type: kind, X: x, Y: y, Button: input.MouseButtonLeft, ClickCount: 1}
		if kind == input.DispatchMouseEventTypeMouseMoved {
			p.Buttons = 1
		}
		return call(input.DispatchMouseEvent, p)
	}
	tap := func(fx float64) {
		x, y := r.X+r.W*fx, r.Y+r.H/2
		_ = win.do(tab, 5*time.Second, mouse(input.DispatchMouseEventTypeMousePressed, x, y), mouse(input.DispatchMouseEventTypeMouseReleased, x, y))
		time.Sleep(200 * time.Millisecond)
	}
	drag := func(fx0, fy0, fx1, fy1 float64) {
		x0, y0, x1, y1 := r.X+r.W*fx0, r.Y+r.H*fy0, r.X+r.W*fx1, r.Y+r.H*fy1
		steps := []chromedp.Action[chromedp.Void]{mouse(input.DispatchMouseEventTypeMousePressed, x0, y0)}
		for i := 1; i <= 8; i++ {
			f := float64(i) / 8
			steps = append(steps, mouse(input.DispatchMouseEventTypeMouseMoved, x0+(x1-x0)*f, y0+(y1-y0)*f))
		}
		steps = append(steps, mouse(input.DispatchMouseEventTypeMouseReleased, x1, y1))
		_ = win.do(tab, 5*time.Second, steps...)
		time.Sleep(200 * time.Millisecond)
	}
	_ = context.Background
	rec.take()

	tap(0.15)
	tap(0.5)
	tap(0.85)
	got := rec.take()
	if len(got) != 3 || got[0].Name != "seekBy" || got[0].Arg != -10 || got[1].Name != "toggle" || got[2].Name != "seekBy" || got[2].Arg != 10 {
		t.Errorf("taps on left, middle, right sent %+v", got)
	}

	// Half the pad's width to the right is half of five minutes.
	drag(0.25, 0.5, 0.75, 0.5)
	got = rec.take()
	if len(got) != 1 || got[0].Name != "seekTo" || got[0].Arg < 740 || got[0].Arg > 760 {
		t.Errorf("slide right should jump to about 12:30, sent %+v", got)
	}

	// Sliding up raises the volume from where it was (40), sliding down lowers it.
	drag(0.5, 0.8, 0.5, 0.5)
	got = rec.take()
	if len(got) == 0 {
		t.Fatal("slide up sent nothing")
	}
	for _, c := range got {
		if c.Name != "volSet" || c.Arg <= 40 {
			t.Errorf("slide up sent %+v", c)
		}
	}
	if last := got[len(got)-1].Arg; last < 65 || last > 85 {
		t.Errorf("a third of the pad should add about 35 points, ended at %v", last)
	}
	var shown string
	_ = browser.eval(b, "", `document.getElementById('overBig').textContent`, &shown)
	if !strings.HasSuffix(shown, "%") {
		t.Errorf("the pad should show the level while sliding, shows %q", shown)
	}
	drag(0.5, 0.2, 0.5, 0.5)
	if got = rec.take(); len(got) == 0 || got[len(got)-1].Name != "volSet" || got[len(got)-1].Arg >= 75 {
		t.Errorf("slide down should lower the volume, sent %+v", got)
	}
}
