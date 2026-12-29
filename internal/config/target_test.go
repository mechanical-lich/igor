package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWhatCountsAsAChangedProfile(t *testing.T) {
	was := Target{Profile: "a", API: "openai", BaseURL: "https://x.com/v1", Model: "m", Extra: json.RawMessage(`{"b": 1, "a": {"c": 2}}`)}
	same := was
	same.Profile, same.BaseURL, same.Extra = "b", "https://x.com/", json.RawMessage(`{"a":{"c":2},"b":1}`)
	if got := same.Changes(was); len(got) != 0 {
		t.Errorf("nothing that matters changed: %q", got)
	}
	for want, edit := range map[string]func(*Target){
		"server: was https://x.com/v1, now https://x.com:8443/v1":  func(t *Target) { t.BaseURL = "https://x.com:8443/v1" },
		"server: was https://x.com/v1, now https://x.com/other/v1": func(t *Target) { t.BaseURL = "https://x.com/other/v1" },
		"api: was openai, now ollama":                              func(t *Target) { t.API = "ollama" },
		"model: was m, now n":                                      func(t *Target) { t.Model = "n" },
		`extra_body: was {"a":{"c":2},"b":1}, now nothing`:         func(t *Target) { t.Extra = nil },
	} {
		now := was
		edit(&now)
		if got := now.Changes(was); len(got) != 1 || got[0] != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	// Tuning is not a change.
	cfg, _, err := Load(write(t, profiles))
	if err != nil {
		t.Fatal(err)
	}
	before := cfg.Target()
	hot := 1.5
	cfg.Model.Temperature, cfg.Model.KeepAlive, cfg.Model.ReasoningEffort = &hot, "1m", "high"
	if got := cfg.Target().Changes(*before); len(got) != 0 {
		t.Errorf("tuning counted: %q", got)
	}
}

func TestMovingBetweenServers(t *testing.T) {
	cfg, _, err := Load(write(t, `{"approved_servers": ["http://Box:11434/v1", "https://host.com"]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		from, to string
		may      bool
	}{
		{"https://a.com/v1", "https://A.com:443/other", true}, // the same server
		{"https://a.com", "http://a.com", false},
		{"https://a.com", "https://a.com:444", false},
		{"https://a.com", "http://box:11434", true},
		{"https://a.com", "http://box:11435", false},
		{"http://box:11434", "https://a.com", false}, // approving one end is not enough
		{"https://a.com", "https://host.com:443/v1", true},
		{"https://a.com", "https://host.com.evil.net", false},
		{"https://a.com", "https://host.com@evil.net", false},
	} {
		if got := cfg.MayMove(c.from, c.to); got != c.may {
			t.Errorf("%s to %s: %v", c.from, c.to, got)
		}
	}
	for _, bad := range []string{"box:11434", "box", "", "ftp://box", "http://me:pw@box"} {
		if _, _, err := Load(write(t, `{"approved_servers": ["`+bad+`"]}`)); err == nil || !strings.Contains(err.Error(), "approved_servers") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
