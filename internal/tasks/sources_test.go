package tasks

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

func TestWhenASourceRuns(t *testing.T) {
	for text, want := range map[string]string{
		"5m": "every 5m", "every 2 hours": "every 2h", "1d": "every 1d", "08:00": "every day at 08:00", "8am": "every day at 08:00", "every day at 9:30": "every day at 09:30",
		"sometimes": "neither", "continuously": "neither", "in 5 minutes": "neither", "0m": "neither",
	} {
		got, err := SourceTiming(config.SourceRun{Text: text})
		if err != nil {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v", text, err)
			}
		} else if got.InWords() != want {
			t.Errorf("%s: %s, want %s", text, got.InWords(), want)
		}
	}
	if got, err := SourceTiming(config.SourceRun{At: "9:00", Days: []byte(`["weekdays"]`)}); err != nil || got.InWords() != "Mon to Fri at 09:00" {
		t.Errorf("%v, %v", got, err)
	}
	for _, run := range []config.SourceRun{{}, {Every: "5m", At: "08:00"}, {At: "25:00"}, {At: "08:00", Days: []byte(`3`)}} {
		err := CheckSources(config.EventSources{{Name: "ok", Run: config.SourceRun{Continuous: true}}, {Name: "feed", Run: run}})
		if err == nil || !strings.Contains(err.Error(), `sources: "feed": "run": `) {
			t.Errorf("%+v: %v", run, err)
		}
	}
}

func TestTakingEvents(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 30, 0, time.UTC)
	s := &SourceState{}
	take := func(id string, perHour int) Verdict {
		v, _ := s.Take(Event{Text: "x", ID: id}, now, perHour)
		s.Pending = nil
		return v
	}
	// The ids used last are kept, also those that were only seen again.
	for i := range maxSeen {
		take(fmt.Sprint(i), 1e9)
	}
	if take("0", 1e9) != EventSeen || take("new", 1e9) != EventTaken || len(s.Seen) != maxSeen {
		t.Errorf("%d ids", len(s.Seen))
	}
	if take("0", 1e9) != EventSeen || take("1", 1e9) != EventTaken {
		t.Error("the one that was not used for longest should be forgotten, and no other")
	}
	if take("", 1e9) != EventTaken || take("", 1e9) != EventTaken {
		t.Error("without an id it is always new")
	}

	// Never more than the limit in any hour, though they are counted by the minute.
	s = &SourceState{}
	var at []time.Time
	for range 4 * 60 * 6 {
		now = now.Add(10 * time.Second)
		if v, first := s.Take(Event{Text: "x"}, now, 10); v == EventTaken {
			at = append(at, now)
		} else if first && s.Dropped != 1 {
			t.Error("the count should start again")
		}
		s.Pending = nil
	}
	for i := 10; i < len(at); i++ {
		if at[i].Sub(at[i-10]) < time.Hour {
			t.Fatalf("eleven from %s to %s", at[i-10], at[i])
		}
	}
	if len(at) < 35 || len(s.Hour) > 62 {
		t.Errorf("%d accepted in four hours, %d counts", len(at), len(s.Hour))
	}

	// One that is over the limit can be tried again.
	s = &SourceState{}
	if take("a", 1) != EventTaken || take("b", 1) != EventOver {
		t.Error("the limit")
	}
	now = now.Add(2 * time.Hour)
	if take("b", 1) != EventTaken {
		t.Error("its id should not count as used")
	}
	for i := range maxPending + 1 {
		if v, _ := s.Take(Event{Text: "x"}, now, 1e9); (v == EventOver) != (i == maxPending) {
			t.Fatalf("event %d: %v", i, v)
		}
	}
	if accepted, dropped := s.LastHour(now.Add(-time.Hour)); accepted+dropped != 0 {
		t.Error("the clock was put back")
	}
}

func TestSyncingASource(t *testing.T) {
	s := Open(t.TempDir())
	conf := config.EventSource{Name: "feed", Plugin: "p", Run: config.SourceRun{Text: "5m"}, Rule: config.EventRule{Do: config.DoRun, Plugin: "h"}}
	src, err := s.SyncSource(conf)
	if err != nil || src.Handler == nil || src.Main.Role != RoleTimer || !src.Main.Paused || s.Pending() != 0 {
		t.Fatalf("%+v, %v", src, err)
	}
	id := src.Main.ID
	for _, sch := range []*Schedule{src.Main, src.Handler} {
		s.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Paused, sch.Fingerprint, sch.Notify = false, "f", "none"; return nil })
	}
	// What the user changes in the config is approved by that, but for another plugin.
	conf.Run, conf.Args, conf.Rule = config.SourceRun{Continuous: true}, []byte(`{"a":1}`), config.EventRule{Do: config.DoNotify, To: "x"}
	src, err = s.SyncSource(conf)
	if err != nil || src.Handler != nil || src.Main.ID != id || src.Main.Paused || src.Main.Role != RoleContinuous || src.Main.Every != "" || src.Main.ArgsText() != `{"a":1}` || src.Main.Notify != "none" {
		t.Errorf("%+v, %v", src.Main, err)
	}
	if _, err := s.Cancel(id); err == nil || !strings.Contains(err.Error(), "igor -stop-source feed") {
		t.Errorf("a source cannot be cancelled: %v", err)
	}
	if _, err := s.StopSource("other"); err == nil {
		t.Error("there is no such source")
	}
}
