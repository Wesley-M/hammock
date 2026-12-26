package main

import (
	"strings"
	"testing"
)

func TestEmbeddedRulesAreValid(t *testing.T) {
	r, err := parseRules(embeddedRules)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"netflix", "hbo", "disney", "crunchyroll", "youtube"} {
		if _, ok := r.Get(id); !ok {
			t.Errorf("missing service %s", id)
		}
	}
}

func TestParseRulesRejectsMistakes(t *testing.T) {
	cases := map[string]string{
		"no services":  `{"version":1,"services":[]}`,
		"missing home": `{"services":[{"id":"x","name":"X"}]}`,
		"bad id":       `{"services":[{"id":"X y","name":"X","home":"https://x"}]}`,
		"unknown step": `{"services":[{"id":"x","name":"X","home":"https://x","steps":[{"op":"dance"}]}]}`,
		"bad regex":    `{"services":[{"id":"x","name":"X","home":"https://x","skipText":"("}]}`,
		"duplicate":    `{"services":[{"id":"x","name":"X","home":"https://x"},{"id":"x","name":"X","home":"https://x"}]}`,
	}
	for name, js := range cases {
		if _, err := parseRules([]byte(js)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestAppLink(t *testing.T) {
	got := appLink(Service{Home: "https://www.netflix.com/browse", AndroidPackage: "com.netflix.mediaclient"})
	if !strings.HasPrefix(got, "intent://www.netflix.com/browse#Intent;scheme=https;package=com.netflix.mediaclient;") {
		t.Errorf("unexpected link %s", got)
	}
	if got := appLink(Service{Home: "https://x.test/"}); got != "https://x.test/" {
		t.Errorf("without a package the link should be the site, got %s", got)
	}
}
