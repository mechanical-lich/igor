package tasks

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

func TestTakingEvents(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 30, 0, time.UTC)
	s := &ThreadState{}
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
	s = &ThreadState{}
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
	s = &ThreadState{}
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

func TestTheRecordsOfSeveralRules(t *testing.T) {
	s := Open(t.TempDir())
	ask := func(reply string) config.EventRule {
		return config.EventRule{Do: config.DoAsk, Ask: &config.AskRule{InRole: "r", Reply: reply}}
	}
	run := func(plugin, args string) config.EventRule {
		return config.EventRule{Do: config.DoRun, Plugin: plugin, Args: []byte(args)}
	}
	conf := config.Thread{Name: "feed", Plugin: "p", Rules: []config.EventRule{run("h", `{"a":1}`), run("h", `{"a":2}`), ask("answer"), ask("answer"), {Do: config.DoNotify, To: "x"}}}
	th, err := s.SyncThread(conf)
	if err != nil || len(th.Handlers) != 3 || HandlersOf(conf) != 3 {
		t.Fatalf("%+v, %v", th, err)
	}
	for i, want := range []string{`{"a":1}`, `{"a":2}`, `{}`, `{}`} {
		if got := th.HandlerFor(&conf.Rules[i]); got == nil || got.ArgsText() != want || got.Thread != "feed" {
			t.Errorf("rule %d: %+v", i+1, got)
		}
	}
	for _, sch := range th.Records() {
		s.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Paused, sch.Fingerprint = false, "f"; return nil })
	}
	// In another order, with one more: only that has to be approved.
	conf.Rules = []config.EventRule{ask("other"), ask("answer"), run("h", `{"a":2}`), run("h", `{"a":1}`)}
	if th, err = s.SyncThread(conf); err != nil || len(th.Handlers) != 4 {
		t.Fatalf("%+v, %v", th, err)
	}
	for _, sch := range th.Records() {
		if sch.Paused != (sch.Plugin == "other") {
			t.Errorf("%s: %q", sch.Plugin, sch.PausedReason)
		}
	}
	// One that ran a plugin does not thereby have it send answers.
	conf.Rules = []config.EventRule{ask("h")}
	if th, err = s.SyncThread(conf); err != nil || len(th.Handlers) != 1 || !th.Handlers[0].Paused || th.Handlers[0].Fingerprint != "" {
		t.Errorf("%+v, %v", th.Handlers, err)
	}
}

func TestSyncingAThread(t *testing.T) {
	s := Open(t.TempDir())
	conf := config.Thread{Name: "feed", Plugin: "p", Rules: []config.EventRule{{Do: config.DoRun, Plugin: "h"}}}
	th, err := s.SyncThread(conf)
	if err != nil || len(th.Handlers) != 1 || th.Main.Role != RoleThread || !th.Main.Paused || s.Pending() != 0 {
		t.Fatalf("%+v, %v", th, err)
	}
	id := th.Main.ID
	for _, sch := range th.Records() {
		s.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Paused, sch.Fingerprint, sch.Notify = false, "f", "none"; return nil })
	}
	// What the user changes in the config is approved by that, but for another plugin.
	conf.Args, conf.Rules = []byte(`{"a":1}`), []config.EventRule{{Do: config.DoNotify, To: "x"}}
	th, err = s.SyncThread(conf)
	if err != nil || len(th.Handlers) != 0 || th.Main.ID != id || th.Main.Paused || th.Main.ArgsText() != `{"a":1}` || th.Main.Notify != "none" {
		t.Errorf("%+v, %v", th.Main, err)
	}
	if _, err := s.Cancel(id); err == nil || !strings.Contains(err.Error(), "igor -stop-thread feed") {
		t.Errorf("a thread cannot be cancelled: %v", err)
	}
	if _, err := s.StopThread("other"); err == nil {
		t.Error("there is no such thread")
	}
}
