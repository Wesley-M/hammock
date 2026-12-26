package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// These tests drive a real headless Chrome against a fake streaming site.
// They are the closest thing to the real services that can run without an
// account. Skipped when Chrome is missing or HAMMOCK_SKIP_CHROME is set.

// wav is a silent clip: a real media file, so duration and seeking work.
func wav(seconds int) []byte {
	const rate = 8000
	n := seconds * rate
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(36+n))
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	binary.Write(&b, binary.LittleEndian, []uint16{1, 1})
	binary.Write(&b, binary.LittleEndian, []uint32{rate, rate})
	binary.Write(&b, binary.LittleEndian, []uint16{1, 8})
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(n))
	b.Write(bytes.Repeat([]byte{128}, n))
	return b.Bytes()
}

const filler = `<section><h2>Em alta</h2><div class="row"><a class="tile" href="/title/9">x</a><a class="tile" href="/title/8">y</a></div></section>`
const css = `<style>body{margin:0;background:#111;color:#eee;font-family:sans-serif} .row{display:flex;gap:12px} .tile{display:block;width:240px;height:135px;background:#444} section{min-height:70vh} video{width:100%;height:80vh;background:#000}</style>`

func fakeSite(t *testing.T) *httptest.Server {
	clip := wav(120)
	mux := http.NewServeMux()
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<!doctype html><title>Fakeflix</title>"+css+body)
		}
	}
	// The rail is added only after scrolling, like the lazy rows of real sites.
	lazyRail := func(rail string) string {
		return `<nav><a href="/list">Continuar assistindo</a></nav>` + filler + filler + `<div id="slot"></div>` + filler + `
<script>addEventListener('scroll', () => { if (scrollY > 300 && !slot.firstChild) slot.innerHTML = ` + "`" + rail + "`" + `; });</script>`
	}
	mux.HandleFunc("/home", page(lazyRail(`<section><h2>Continuar assistindo como Sam</h2><div class="row"><a class="tile" href="/watch/42">a</a><a class="tile" href="/watch/7">b</a></div></section>`)))
	// A site whose tiles open a details page with a Resume button.
	mux.HandleFunc("/home2", page(lazyRail(`<section><h2><span>Continue Watching</span></h2><div class="row"><a class="tile" href="/details/42">a</a></div></section>`)))
	mux.HandleFunc("/details/42", page(`<h1>Some Show</h1><button onclick="location.href='/watch/42'">Retomar</button>`))
	// Like real players: the video sits in a box together with what is drawn over it.
	mux.HandleFunc("/watch/", page(`<div id="player" style="position:relative;width:640px;height:360px"><video id="v" src="/clip.wav" style="width:640px;height:360px"></video>
<button id="skip" onclick="v.currentTime=90" style="display:none;position:absolute;right:20px;bottom:20px">Pular abertura</button></div>
<script>v.addEventListener('loadedmetadata', () => { v.currentTime = 20; v.play(); setTimeout(() => skip.style.display='block', 300); });</script>`))
	mux.HandleFunc("/clip.wav", func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "clip.wav", time.Time{}, bytes.NewReader(clip))
	})
	// A player inside an iframe from another site (localhost vs 127.0.0.1).
	mux.HandleFunc("/framed", func(w http.ResponseWriter, r *http.Request) {
		other := strings.Replace("http://"+r.Host, "127.0.0.1", "localhost", 1)
		page(`<iframe src="`+other+`/watch/1" allow="autoplay" style="width:100%;height:90vh;border:0"></iframe>`)(w, r)
	})
	// A site that keeps its session in a cookie plus local storage.
	mux.HandleFunc("/signin", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "ok", Path: "/", MaxAge: 86400})
		page(`<h1>Signed in</h1><script>localStorage.setItem('token', 'abc')</script>`)(w, r)
	})
	mux.HandleFunc("/members", func(w http.ResponseWriter, r *http.Request) {
		if ck, err := r.Cookie("session"); err != nil || ck.Value != "ok" {
			page(`<h1>Sign in</h1><input type="email" name="userLoginId"><input type="password">`)(w, r)
			return
		}
		page(`<script>location.replace(localStorage.getItem('token') === 'abc' ? '/home' : '/empty')</script>`)(w, r)
	})
	mux.HandleFunc("/empty", page(filler+filler))
	// "Who's watching?" in front of the home page, as most services do.
	mux.HandleFunc("/gate", page(`<h1>Quem está assistindo?</h1><div class="row">
<div class="tile" role="button" tabindex="0" onclick="location.href='/empty'"><span>Ana</span></div>
<div class="tile" role="button" tabindex="0" onclick="location.href='/home'"><span>Samira K.</span></div>
<a href="/empty">Gerenciar perfis</a></div>`))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func chromePlayer(t *testing.T, services ...Service) *Player {
	if os.Getenv("HAMMOCK_SKIP_CHROME") != "" || findChrome() == "" {
		t.Skip("Chrome not available")
	}
	t.Setenv("HAMMOCK_DATA", t.TempDir())
	t.Setenv("HAMMOCK_NO_DISPLAY", "1")
	t.Setenv("HAMMOCK_NO_VOLUME", "1")
	cfg := loadConfig()
	cfg.Headless, cfg.SettleSeconds = true, 0
	p := NewPlayer(cfg, &RuleStore{rules: &Rules{Version: 1, Services: services}, source: "test"})
	t.Cleanup(func() { p.stop(false) })
	return p
}

func waitPhase(t *testing.T, p *Player, want string, within time.Duration) State {
	deadline := time.Now().Add(within)
	for {
		st := p.State()
		if st.Phase == want {
			return st
		}
		if (st.Phase == "error" && want != "error") || time.Now().After(deadline) {
			t.Fatalf("wanted phase %q, got %q (%s)", want, st.Phase, st.Message)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func near(a, b, tol float64) bool { return a-b < tol && b-a < tol }

func TestResumeFromLazyRailAndControl(t *testing.T) {
	site := fakeSite(t)
	p := chromePlayer(t, Service{ID: "fake", Name: "Fakeflix", Home: site.URL + "/home", Seek: "video",
		SkipText: "pular abertura",
		Steps:    []Step{{Op: "rail", Text: "continue watching|continuar assistindo", Link: "/watch/", Nav: true, Timeout: 15}}})
	if err := p.Launch("fake"); err != nil {
		t.Fatal(err)
	}
	st := waitPhase(t, p, "playing", 40*time.Second)
	if !near(st.ResumedAt, 20, 4) {
		t.Errorf("resumed at %.1f, want about 20", st.ResumedAt)
	}
	if st.Video == nil || !strings.HasSuffix(st.Video.URL, "/watch/42") {
		t.Fatalf("should be on the first tile's page, got %+v", st.Video)
	}

	must := func(c Cmd) {
		t.Helper()
		if err := p.Command(c); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		time.Sleep(700 * time.Millisecond)
	}
	must(Cmd{Name: "pause"})
	if st := p.State(); st.Video == nil || !st.Video.Paused {
		t.Error("pause didn't pause")
	}
	must(Cmd{Name: "seekTo", Arg: 60})
	must(Cmd{Name: "seekBy", Arg: -10})
	if st := p.State(); st.Video == nil || !near(st.Video.T, 50, 2) {
		t.Errorf("after seekTo 60 and -10 the clock should be near 50, got %+v", st.Video)
	}
	must(Cmd{Name: "skip"})
	if st := p.State(); st.Video == nil || !near(st.Video.T, 90, 2) {
		t.Errorf("skip intro should have jumped to 90, got %+v", st.Video)
	}
	must(Cmd{Name: "toggle"})
	if st := p.State(); st.Video == nil || st.Video.Paused {
		t.Error("toggle didn't resume")
	}
	must(Cmd{Name: "key", Key: "down"})
	p.stop(false)
	if st := p.State(); st.Phase != "idle" || st.Video != nil {
		t.Errorf("after stop: %+v", st)
	}
}

func TestResumeThroughDetailsPage(t *testing.T) {
	site := fakeSite(t)
	p := chromePlayer(t, Service{ID: "fake", Name: "Fakeflix", Home: site.URL + "/home2", Seek: "video",
		ResumeText: "^(resume|retomar)",
		Steps:      []Step{{Op: "rail", Text: "continue watching|continuar assistindo", Timeout: 15}}})
	p.Launch("fake")
	st := waitPhase(t, p, "playing", 40*time.Second)
	if st.Video == nil || !strings.HasSuffix(st.Video.URL, "/watch/42") {
		t.Fatalf("expected the player page, got %+v", st.Video)
	}
}

func TestPlayerInsideCrossSiteIframe(t *testing.T) {
	site := fakeSite(t)
	p := chromePlayer(t, Service{ID: "fake", Name: "Fakeflix", Home: site.URL + "/framed", Seek: "video"})
	p.Launch("fake")
	waitPhase(t, p, "playing", 40*time.Second)
	if err := p.Command(Cmd{Name: "seekTo", Arg: 70}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if st := p.State(); st.Video == nil || !near(st.Video.T, 71, 3) {
		t.Errorf("seek inside the iframe failed: %+v", st.Video)
	}
}

func TestMissingRailIsAReadableError(t *testing.T) {
	site := fakeSite(t)
	p := chromePlayer(t, Service{ID: "fake", Name: "Fakeflix", Home: site.URL + "/empty", Seek: "video",
		Steps: []Step{{Op: "rail", Text: "continue watching", Timeout: 3}}})
	p.Launch("fake")
	st := waitPhase(t, p, "error", 30*time.Second)
	if !strings.Contains(st.Message, "Continue Watching") {
		t.Errorf("message: %s", st.Message)
	}
}

func TestPicksTheProfileOnAWhoIsWatchingScreen(t *testing.T) {
	site := fakeSite(t)
	p := chromePlayer(t, Service{ID: "fake", Name: "Fakeflix", Home: site.URL + "/gate", Seek: "video",
		Steps: []Step{{Op: "rail", Text: "continuar assistindo", Link: "/watch/", Nav: true, Timeout: 15}}})
	p.cfg.SetProfiles("samira", nil)
	p.Launch("fake")
	st := waitPhase(t, p, "playing", 40*time.Second)
	if st.Video == nil || !strings.HasSuffix(st.Video.URL, "/watch/42") {
		t.Fatalf("expected to get past the profile screen to the show, got %+v", st.Video)
	}
}

func TestSignInPageIsReported(t *testing.T) {
	site := fakeSite(t)
	svc := Service{ID: "fake", Name: "Fakeflix", Home: site.URL + "/members", Seek: "video",
		Steps: []Step{{Op: "rail", Text: "continuar assistindo", Link: "/watch/", Nav: true, Timeout: 6}}}
	p := chromePlayer(t, svc)
	p.Launch("fake")
	if st := waitPhase(t, p, "error", 30*time.Second); !strings.Contains(st.Message, "sign in") {
		t.Fatalf("message: %s", st.Message)
	}
	if sc, err := p.Screen(); err != nil || len(sc.PNG) < 1000 || !strings.Contains(sc.URL, "/members") {
		t.Fatalf("screen: %v %s %d bytes", err, sc.URL, len(sc.PNG))
	}
}

// When the profile isn't known, the phone is asked, and the answer is kept.
func TestAsksWhoIsWatchingAndRemembers(t *testing.T) {
	site := fakeSite(t)
	p := chromePlayer(t, Service{ID: "fake", Name: "Fakeflix", Home: site.URL + "/gate", Seek: "video",
		Steps: []Step{{Op: "rail", Text: "continuar assistindo", Link: "/watch/", Nav: true, Timeout: 15}}})
	p.cfg.SetProfiles("", nil)
	p.Launch("fake")
	st := waitPhase(t, p, "who", 30*time.Second)
	found := false
	for _, n := range st.Profiles {
		found = found || n == "Samira K."
	}
	if !found {
		t.Fatalf("the phone should be offered the profiles on screen, got %q", st.Profiles)
	}
	if len(st.Profiles) != 2 {
		t.Errorf("only the two profiles should be offered, got %q", st.Profiles)
	}
	if err := p.ChooseProfile("Samira K."); err != nil {
		t.Fatal(err)
	}
	st = waitPhase(t, p, "playing", 40*time.Second)
	if st.Video == nil || !strings.HasSuffix(st.Video.URL, "/watch/42") {
		t.Fatalf("choosing a profile should get to the show, got %+v", st.Video)
	}
	if p.cfg.Profile("fake") != "Samira K." {
		t.Errorf("the answer should be remembered, got %q", p.cfg.Profile("fake"))
	}
}
