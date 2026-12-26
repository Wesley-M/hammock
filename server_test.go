package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeCtl struct {
	launched []string
	cmds     []Cmd
	state    State
}

func (f *fakeCtl) Launch(id string) error {
	if id != "netflix" {
		return errors.New("unknown service")
	}
	f.launched = append(f.launched, id)
	return nil
}
func (f *fakeCtl) Command(c Cmd) error { f.cmds = append(f.cmds, c); return nil }
func (f *fakeCtl) State() State        { return f.state }

func testServer(t *testing.T) (*httptest.Server, *fakeCtl) {
	t.Setenv("HAMMOCK_DATA", t.TempDir())
	cfg := loadConfig()
	ctl := &fakeCtl{state: State{Phase: "idle", ResumedAt: -1}}
	s := &Server{cfg: cfg, rules: NewRuleStore(cfg.DataDir), ctl: ctl}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, ctl
}

func post(t *testing.T, url, body string, header bool) *http.Response {
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	if header {
		req.Header.Set("X-Hammock", "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestPagesRender(t *testing.T) {
	ts, _ := testServer(t)
	for _, path := range []string{"/setup", "/r/netflix", "/r/hbo", "/r/disney", "/r/crunchyroll", "/r/youtube",
		"/manifest/netflix.json", "/static/icons/netflix.png", "/static/hammock.css", "/qr.png", "/api/state", "/api/doctor"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil || resp.StatusCode != 200 {
			t.Errorf("%s: %v %v", path, resp.StatusCode, err)
		}
	}
	if resp, _ := http.Get(ts.URL + "/r/nope"); resp.StatusCode != 404 {
		t.Errorf("unknown service page should 404, got %d", resp.StatusCode)
	}
}

func TestOpeningTheRemoteDoesNotLaunch(t *testing.T) {
	ts, ctl := testServer(t)
	http.Get(ts.URL + "/r/netflix")
	if len(ctl.launched) != 0 {
		t.Error("a GET must never start playback; the page decides and posts")
	}
}

func TestPostsNeedTheHeader(t *testing.T) {
	ts, ctl := testServer(t)
	if resp := post(t, ts.URL+"/api/launch", `{"service":"netflix"}`, false); resp.StatusCode != 403 {
		t.Errorf("without header: got %d", resp.StatusCode)
	}
	if resp := post(t, ts.URL+"/api/launch", `{"service":"netflix"}`, true); resp.StatusCode != 200 {
		t.Errorf("with header: got %d", resp.StatusCode)
	}
	if resp := post(t, ts.URL+"/api/launch", `{"service":"nope"}`, true); resp.StatusCode != 404 {
		t.Errorf("unknown service: got %d", resp.StatusCode)
	}
	if len(ctl.launched) != 1 {
		t.Errorf("launched %v", ctl.launched)
	}
}

func TestCommandAndConfig(t *testing.T) {
	ts, ctl := testServer(t)
	post(t, ts.URL+"/api/cmd", `{"cmd":"seekBy","arg":-10}`, true)
	if len(ctl.cmds) != 1 || ctl.cmds[0].Name != "seekBy" || ctl.cmds[0].Arg != -10 {
		t.Errorf("cmds %+v", ctl.cmds)
	}
	post(t, ts.URL+"/api/config", `{"profile":" samira ","profiles":{"netflix":" Sam ","bogus":"x"}}`, true)
	saved := loadConfig()
	if saved.Profile("hbo") != "samira" || saved.Profile("netflix") != "Sam" {
		t.Errorf("default %q, netflix %q", saved.Profile("hbo"), saved.Profile("netflix"))
	}
	got := saved.ProfilesCopy()
	if got["netflix"] != "Sam" || len(got) != 1 {
		b, _ := json.Marshal(got)
		t.Errorf("saved profiles %s", b)
	}
}
