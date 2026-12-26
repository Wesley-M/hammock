package main

import (
	"bytes"
	"image"
	"image/png"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

type webRecorder struct{ recorder }

func (r *webRecorder) State() State {
	return State{Service: "web", ServiceName: "Web page", Phase: "ready", ResumedAt: -1, Volume: 40}
}

// A quick slide on the Screen view must keep scrolling after the finger lifts.
func TestScreenScrollGlides(t *testing.T) {
	browser := chromePlayer(t)
	rec := &webRecorder{}
	cfg := loadConfig()
	var pic bytes.Buffer
	_ = png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 640, 360)))
	ts := httptest.NewServer((&Server{cfg: cfg, rules: NewRuleStore(cfg.DataDir), ctl: rec,
		shotFn: func() ([]byte, error) { return pic.Bytes(), nil }}).Handler())
	defer ts.Close()

	b := browser.browser()
	if err := b.Open("", ts.URL+"/"); err != nil {
		t.Fatal(err)
	}
	win := b.(*windowBrowser)
	tab := win.tabCtx()
	time.Sleep(1500 * time.Millisecond)
	var r struct{ X, Y, W, H float64 }
	// the picture of the PC has to be there before a touch can be placed on it
	for i := 0; i < 40; i++ {
		var ready bool
		_ = browser.eval(b, "", `document.getElementById('viewImg').naturalWidth > 0`, &ready)
		if ready {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if err := browser.eval(b, "", `(() => { const b = document.getElementById('view').getBoundingClientRect(); return {X: b.left, Y: b.top, W: b.width, H: b.height}; })()`, &r); err != nil || r.H < 100 {
		t.Fatalf("the Screen view should be showing for a web page: %v %+v", err, r)
	}
	mouse := func(kind input.DispatchMouseEventType, x, y float64) chromedp.Action[chromedp.Void] {
		p := input.DispatchMouseEventParams{Type: kind, X: x, Y: y, Button: input.MouseButtonLeft, ClickCount: 1}
		if kind == input.DispatchMouseEventTypeMouseMoved {
			p.Buttons = 1
		}
		return call(input.DispatchMouseEvent, p)
	}
	x, y0 := r.X+r.W/2, r.Y+r.H*0.7
	_ = win.do(tab, 5*time.Second, mouse(input.DispatchMouseEventTypeMousePressed, x, y0))
	for i := 1; i <= 8; i++ { // a flick upwards: 160px in about a tenth of a second
		_ = win.do(tab, 5*time.Second, mouse(input.DispatchMouseEventTypeMouseMoved, x, y0-float64(i)*20))
		time.Sleep(12 * time.Millisecond)
	}
	_ = win.do(tab, 5*time.Second, mouse(input.DispatchMouseEventTypeMouseReleased, x, y0-160))
	time.Sleep(60 * time.Millisecond)
	during := rec.take()
	time.Sleep(900 * time.Millisecond)
	after := rec.take()
	sum := func(cs []Cmd) (n int, total float64) {
		for _, c := range cs {
			if c.Name == "scroll" {
				n++
				total += c.Arg
			}
		}
		return
	}
	n1, d1 := sum(during)
	n2, d2 := sum(after)
	t.Logf("while sliding: %d scrolls, %.0fpx; after letting go: %d scrolls, %.0fpx", n1, d1, n2, d2)
	if n1 == 0 || d1 <= 0 {
		t.Fatalf("sliding up should scroll the page down, sent %+v", during)
	}
	if n2 < 3 || d2 < 100 {
		t.Fatalf("the page should keep gliding after the finger lifts, sent %+v", after)
	}
}

// Two fingers on the Mouse pad, flicked and lifted like on a real phone
// (touch events, fingers leaving one after the other), must keep scrolling.
func TestMouseTwoFingerScrollGlides(t *testing.T) {
	browser := chromePlayer(t)
	rec := &webRecorder{}
	cfg := loadConfig()
	ts := httptest.NewServer((&Server{cfg: cfg, rules: NewRuleStore(cfg.DataDir), ctl: rec}).Handler())
	defer ts.Close()

	b := browser.browser()
	if err := b.Open("", ts.URL+"/"); err != nil {
		t.Fatal(err)
	}
	win := b.(*windowBrowser)
	tab := win.tabCtx()
	time.Sleep(1500 * time.Millisecond)
	var r struct{ X, Y, W, H float64 }
	if err := browser.eval(b, "", `(() => { setMode('mouse'); const b = document.getElementById('track').getBoundingClientRect(); return {X: b.left, Y: b.top, W: b.width, H: b.height}; })()`, &r); err != nil || r.H < 100 {
		t.Fatalf("the Mouse pad should be showing: %v %+v", err, r)
	}
	touch := func(kind input.DispatchTouchEventType, pts ...*input.TouchPoint) {
		if err := win.do(tab, 5*time.Second, call(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: kind, TouchPoints: pts})); err != nil {
			t.Fatal(err)
		}
	}
	pt := func(id, x, y float64) *input.TouchPoint { return &input.TouchPoint{X: x, Y: y, ID: &id} }
	xa, xb, y0 := r.X+r.W*0.4, r.X+r.W*0.6, r.Y+r.H*0.75
	touch(input.DispatchTouchEventTypeTouchStart, pt(1, xa, y0))
	touch(input.DispatchTouchEventTypeTouchStart, pt(1, xa, y0), pt(2, xb, y0))
	for i := 1; i <= 8; i++ { // an ordinary, unhurried slide: 64px in about 0.15s
		y := y0 - float64(i)*8
		touch(input.DispatchTouchEventTypeTouchMove, pt(1, xa, y), pt(2, xb, y))
		time.Sleep(18 * time.Millisecond)
	}
	touch(input.DispatchTouchEventTypeTouchEnd, pt(1, xa, y0-64)) // one finger leaves first
	time.Sleep(25 * time.Millisecond)
	touch(input.DispatchTouchEventTypeTouchEnd)
	time.Sleep(40 * time.Millisecond)
	during := rec.take()
	time.Sleep(900 * time.Millisecond)
	after := rec.take()
	sum := func(cs []Cmd) (n int, total float64, other int) {
		for _, c := range cs {
			if c.Name == "wheel" {
				n++
				total += c.Arg
			} else {
				other++
			}
		}
		return
	}
	n1, d1, o1 := sum(during)
	n2, d2, o2 := sum(after)
	t.Logf("while sliding: %d wheels, %.0fpx (%d other); after letting go: %d wheels, %.0fpx (%d other)", n1, d1, o1, n2, d2, o2)
	if n1 == 0 || d1 <= 0 {
		t.Fatalf("two fingers sliding up should scroll the page down, sent %+v", during)
	}
	if n2 < 3 || d2 < 100 {
		t.Fatalf("the page should keep gliding after the fingers lift, sent %+v", after)
	}
	if o1+o2 > 0 {
		t.Errorf("scrolling should not move or click the pointer: %+v %+v", during, after)
	}
}
