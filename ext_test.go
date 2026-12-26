package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeExtension plays Chrome's side: it polls for work like the real
// extension and answers DevTools commands with canned results.
type fakeExtension struct {
	mu   sync.Mutex
	seen []extCmd
	stop chan struct{}
}

func (f *fakeExtension) post(base string, body any) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", base+"/ext/push", bytes.NewReader(b))
	req.Header.Set("X-Hammock-Ext", "1")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
}

func (f *fakeExtension) run(base string) {
	for {
		select {
		case <-f.stop:
			return
		default:
		}
		req, _ := http.NewRequest("GET", base+"/ext/poll", nil)
		req.Header.Set("X-Hammock-Ext", "1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		var j struct {
			Token string   `json:"token"`
			Cmds  []extCmd `json:"cmds"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&j)
		resp.Body.Close()
		for _, c := range j.Cmds {
			f.mu.Lock()
			f.seen = append(f.seen, c)
			f.mu.Unlock()
			var result any = map[string]any{}
			if c.Method == "Runtime.evaluate" {
				result = map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"found": true, "x": 12, "y": 34}}}
			}
			f.post(base, map[string]any{"results": []map[string]any{{"id": c.ID, "result": result}}})
		}
	}
}

func (f *fakeExtension) methods() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.seen {
		out = append(out, strings.TrimSpace(c.Op+" "+c.Method))
	}
	return strings.Join(out, ", ")
}

func TestExtensionBridge(t *testing.T) {
	t.Setenv("HAMMOCK_DATA", t.TempDir())
	cfg := loadConfig()
	hub := newExtHub(cfg.DataDir)
	ts := httptest.NewServer((&Server{cfg: cfg, rules: NewRuleStore(cfg.DataDir), ctl: &recorder{}, ext: hub}).Handler())
	defer ts.Close()

	// Without the extension's header nothing is handed out.
	if resp, err := http.Get(ts.URL + "/ext/poll"); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a plain request should be refused, got %v %v", resp.StatusCode, err)
	}
	if hub.Connected() {
		t.Fatal("nothing has connected yet")
	}
	if _, err := hub.call(time.Second, extCmd{Op: "open"}); err != errNoExtension {
		t.Fatalf("expected the not-answering error, got %v", err)
	}

	ext := &fakeExtension{stop: make(chan struct{})}
	go ext.run(ts.URL)
	defer close(ext.stop)
	for i := 0; i < 50 && !hub.Connected(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !hub.Connected() {
		t.Fatal("the extension should count as connected while it polls")
	}

	b := &extBrowser{hub: hub, cfg: cfg}
	if err := b.Open("TV-UA", "https://example.test/home"); err != nil {
		t.Fatal(err)
	}
	if !b.Alive() {
		t.Fatal("window should be open")
	}
	var pt point
	if err := b.Eval("", "anything", &pt); err != nil || !pt.Found || pt.X != 12 {
		t.Fatalf("eval: %v %+v", err, pt)
	}
	if err := b.Click(5, 6); err != nil {
		t.Fatal(err)
	}
	if err := b.Key("enter"); err != nil {
		t.Fatal(err)
	}
	got := ext.methods()
	for _, want := range []string{"open", "cdp Emulation.setUserAgentOverride", "cdp Target.setAutoAttach", "cdp Page.navigate", "cdp Runtime.evaluate", "cdp Input.dispatchMouseEvent", "cdp Input.dispatchKeyEvent"} {
		if !strings.Contains(got, want) {
			t.Errorf("extension never received %q; it got: %s", want, got)
		}
	}

	// A cross-site iframe appears as its own session, and closing the tab ends it all.
	ext.post(ts.URL, map[string]any{"events": []map[string]any{{"event": "cdp", "method": "Target.attachedToTarget",
		"params": map[string]any{"sessionId": "S1", "targetInfo": map[string]any{"type": "iframe"}}}}})
	if fr := b.Frames(); len(fr) != 1 || fr[0] != "S1" {
		t.Fatalf("frames: %v", fr)
	}
	ext.post(ts.URL, map[string]any{"events": []map[string]any{{"event": "closed"}}})
	if b.Alive() {
		t.Fatal("closing the tab should end the session")
	}
}

func TestExtensionIsWrittenWithThePort(t *testing.T) {
	t.Setenv("HAMMOCK_DATA", t.TempDir())
	cfg := loadConfig()
	cfg.Port = 9123
	dir, err := writeExtension(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sw, _ := os.ReadFile(filepath.Join(dir, "sw.js"))
	if !strings.Contains(string(sw), "const PORT = 9123;") {
		t.Fatal("the extension should point at the agent's port")
	}
	var m struct {
		Permissions []string `json:"permissions"`
	}
	b, _ := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if json.Unmarshal(b, &m) != nil || len(m.Permissions) == 0 {
		t.Fatal("manifest.json should be valid")
	}
	if _, err := os.Stat(filepath.Join(dir, "icon.png")); err != nil {
		t.Fatal(err)
	}
}
