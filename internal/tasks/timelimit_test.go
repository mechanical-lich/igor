package tasks

import (
	"strings"
	"testing"
	"time"
)

func TestParseTimeLimit(t *testing.T) {
	for text, want := range map[string]time.Duration{
		"30m": 30 * time.Minute, " 1h30m ": 90 * time.Minute, "90s": 90 * time.Second, "45 minutes": 45 * time.Minute, "1d": 24 * time.Hour, "2 hours": 2 * time.Hour,
		"": 0, "1800": 0, "every 30m": 0, "in 30 minutes": 0, "08:00": 0, "-5m": 0, "10ms": 0, "long": 0,
	} {
		got, err := ParseTimeLimit(text)
		if got != want || (err == nil) != (want > 0) {
			t.Errorf("%q: %s, %v", text, got, err)
		}
	}
	for _, w := range []Work{{Kind: KindPrompt, Prompt: "x", TimeLimit: "30m"}, {Kind: KindPlugin, Plugin: "x", TimeLimit: "soon"}} {
		if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "time limit") {
			t.Errorf("%+v: %v", w, err)
		}
	}
}
