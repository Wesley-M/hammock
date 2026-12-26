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
