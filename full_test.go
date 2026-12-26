package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Full screen is asked for outright: on, then off, whatever has the focus.
// A small player goes full screen together with what is drawn over it.
func TestFullScreenOnAndOff(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><title>player</title><body style="margin:0">
<h1>A page</h1><input id="box">
<div id="player" style="position:relative;width:480px;height:270px"><div id="inner" style="width:480px;height:270px"><video id="v" style="width:480px;height:270px" src="/clip.webm"></video></div><div id="subs" style="position:absolute;bottom:0">subtitles</div></div>
<script>document.getElementById('box').focus()</script>`)
	}))
	defer site.Close()
	p := chromePlayer(t)
	if err := p.OpenWeb(site.URL); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, p, "ready", 20*time.Second)
	// the test page's video has no data, so point the helpers at it directly
	_ = p.eval(p.live(), "", `(__h.video = () => document.getElementById('v'), true)`, nil)
	if err := p.Command(Cmd{Name: "full", Arg: 1}); err != nil {
		t.Fatal(err)
	}
	var id string
	_ = p.live().Eval("", `document.fullscreenElement ? document.fullscreenElement.id : ""`, &id)
	if id != "player" {
		t.Fatalf("the player and its subtitles should be full screen, got %q", id)
	}
	time.Sleep(1600 * time.Millisecond)
	if !p.State().Full {
		t.Error("the state should say full screen")
	}
	// The other way, for when Chrome refuses: the player is stretched over the page.
	_ = p.live().Eval("", `Promise.resolve(__h.full(false))`, nil)
	var fit struct{ W, H, VW, VH float64 }
	_ = p.live().Eval("", `(__h.fill(true), (() => { const r = document.getElementById('player').getBoundingClientRect(); return {W: r.width, H: r.height, VW: innerWidth, VH: innerHeight}; })())`, &fit)
	if fit.W != fit.VW || fit.H != fit.VH || fit.W == 0 {
		t.Fatalf("the player should cover the page, got %+v", fit)
	}
	_ = p.live().Eval("", `__h.fill(false)`, nil)
	_ = p.live().Eval("", `(() => { const r = document.getElementById('player').getBoundingClientRect(); return {W: r.width, H: r.height, VW: innerWidth, VH: innerHeight}; })()`, &fit)
	if fit.W != 480 || fit.H != 270 {
		t.Fatalf("leaving should put the player back as it was, got %+v", fit)
	}
	_ = p.Command(Cmd{Name: "full", Arg: 1})
	if err := p.Command(Cmd{Name: "full", Arg: 0}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	_ = p.live().Eval("", `document.fullscreenElement ? document.fullscreenElement.id : ""`, &id)
	if id != "" {
		t.Fatalf("full screen should be off, still %q", id)
	}
}

// The quick way out pauses and says so; pressing again brings it back, still paused.
func TestQuickWayOut(t *testing.T) {
	site := fakeSite(t)
	p := chromePlayer(t, Service{ID: "fake", Name: "Fakeflix", Home: site.URL + "/home", Seek: "video",
		Steps: []Step{{Op: "rail", Text: "continuar assistindo", Link: "/watch/", Nav: true, Timeout: 15}}})
	p.Launch("fake")
	waitPhase(t, p, "playing", 40*time.Second)
	if err := p.Command(Cmd{Name: "hide", Arg: 1}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if st := p.State(); !st.Hidden || st.Video == nil || !st.Video.Paused {
		t.Fatalf("hiding should pause and be reported, got hidden=%v video=%+v", st.Hidden, st.Video)
	}
	if err := p.Command(Cmd{Name: "hide", Arg: 0}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if st := p.State(); st.Hidden || st.Video == nil || !st.Video.Paused {
		t.Fatalf("coming back should stay paused, got hidden=%v video=%+v", st.Hidden, st.Video)
	}
}
