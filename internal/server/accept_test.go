package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func accepting(c *config.Config) { c.Tasks.AutoApprove = []config.Change{config.PluginChanges} }

// ticking is tick adding another mark.
func ticking(mark string) string { return strings.Replace(tick, `"x"`, `"`+mark+`"`, 1) }

func TestChangedPluginsCanBeAcceptedAutomatically(t *testing.T) {
	r := newRig(t, accepting)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	yours := r.sched(id).Fingerprint
	r.advance(time.Hour)
	if r.sched(id).Accepted != nil || strings.Contains(r.inbox(), "accepted") {
		t.Error("nothing had changed yet")
	}

	m := r.steer()
	job := r.beginPrompt(m, "improve it")
	m.saves("plugins/tick.bas", ticking("y"))
	r.now = r.now.Add(time.Hour)
	r.settlePlugins()
	if r.read("ticks.txt") != "x" || r.sched(id).Accepted != nil {
		t.Fatal("accepted while the task was still at work on it")
	}
	m.reply <- say("done")
	r.settle()

	sch := r.sched(id)
	if r.read("ticks.txt") != "xy" || sch.Paused || sch.Runs != 2 || sch.Fingerprint == yours || sch.Accepted == nil || sch.Accepted.Yours != yours {
		t.Fatalf("ran %q: %+v", r.read("ticks.txt"), sch)
	}
	inbox := r.inbox()
	for _, want := range []string{
		"Changed plugins that were accepted automatically:\n  tick (" + id + "): the new version was accepted on Thu 2026-12-24 11:00",
		"plugins/tick.bas: changed, 1 line added and 1 removed\n      by task " + job + " (ask the model: improve it), which ended on",
		"igor -task " + id, "igor -unpause " + id,
	} {
		if !strings.Contains(inbox, want) {
			t.Errorf("the inbox lacks %q:\n%s", want, inbox)
		}
	}
	detail, _ := r.store.Details(id)
	for where, text := range map[string]string{"-tasks": r.store.Listing(), "-task": detail, "output": strings.Join(r.events, "\n")} {
		if !strings.Contains(text, "its plugin was changed, and the new version was accepted automatically on") {
			t.Errorf("%s does not say so:\n%s", where, text)
		}
	}

	// However many follow, it is the version the user approved that is kept.
	r.write("plugins/tick.bas", ticking("z"))
	r.advance(time.Hour)
	sch = r.sched(id)
	if r.read("ticks.txt") != "xyz" || sch.Accepted.Yours != yours {
		t.Errorf("ran %q: %+v", r.read("ticks.txt"), sch)
	}
	if files, _ := os.ReadDir(filepath.Dir(r.store.ApprovedPath(yours))); len(files) != 2 {
		t.Errorf("%d copies, want the user's and the one that runs", len(files))
	}
	if v, ok := r.store.Approved(yours); !ok || v.Scripts[0].Text != tick {
		t.Error("the version the user approved was not kept")
	}
	// Told once is enough for the inbox.
	in, _ := r.store.Inbox(r.store.Seen())
	r.store.MarkSeen(in)
	r.advance(time.Minute)
	if strings.Contains(r.inbox(), "accepted") {
		t.Errorf("told twice:\n%s", r.inbox())
	}

	// Back by hand to what the user approved, there is nothing left to say.
	r.write("plugins/tick.bas", tick)
	r.advance(time.Hour)
	if sch = r.sched(id); r.read("ticks.txt") != "xyzx" || sch.Fingerprint != yours || sch.Accepted != nil {
		t.Errorf("ran %q: %+v", r.read("ticks.txt"), sch)
	}
}

func TestWhatCannotBeAcceptedStillPauses(t *testing.T) {
	for name, c := range map[string]struct{ text, why string }{
		"deleted":        {"", "no longer exists"},
		"does not load":  {"function manifest(", "no longer loads"},
		"another name":   {strings.Replace(tick, `"tick"`, `"tock"`, 1), "was changed"},
		"needs argument": {strings.Replace(tick, `"Test plugin."`, `"Test plugin.", "params": [{"name": "who", "required": true}]`, 1), `could not be accepted automatically: tick needs the argument "who"`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, accepting)
			r.write("plugins/tick.bas", tick)
			id := r.schedule("tick", "", "1h")
			was := r.sched(id).Fingerprint
			if c.text == "" {
				os.Remove(filepath.Join(r.cfg.Workspace, "plugins", "tick.bas"))
			} else {
				r.write("plugins/tick.bas", c.text)
			}
			r.advance(time.Hour)
			sch := r.sched(id)
			if !sch.Paused || !strings.Contains(sch.PausedReason, c.why) || sch.Fingerprint != was || sch.Accepted != nil || r.read("ticks.txt") != "" {
				t.Errorf("schedule: %+v", sch)
			}
		})
	}
}

func TestAChangedOneOffIsAcceptedToo(t *testing.T) {
	r := newRig(t, accepting)
	r.write("plugins/tick.bas", tick)
	tool, _ := r.openPlugins().Lookup("tick")
	id := r.onceApproved(pluginWork("tick", ""), time.Hour, tool.Version())
	r.write("plugins/tick.bas", ticking("y"))
	r.advance(time.Hour)
	got := r.task(id)
	if got.Status != tasks.Done || r.read("ticks.txt") != "y" || got.Accepted == nil || got.Accepted.Yours != tool.Fingerprint() {
		t.Fatalf("task: %+v", got)
	}
	if !strings.Contains(r.inbox(), "its plugin was changed, and the new version was accepted automatically") {
		t.Errorf("inbox:\n%s", r.inbox())
	}
	for _, version := range []string{got.Fingerprint, got.Accepted.Yours} {
		if _, ok := r.store.Approved(version); !ok {
			t.Errorf("no copy of %s", version)
		}
	}
}

func TestOnlyTheConfigTurnsAcceptingOn(t *testing.T) {
	r := newRig(t, nil)
	const on = `{"tasks": {"auto_approve": ["plugin_changes"]}, "auto_approve": ["plugin_changes"]}`
	for _, path := range []string{"igor.json", "plugins/igor.json", "plugins/tick.json", "tasks/igor.json"} {
		r.write(path, on)
	}
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	r.write("plugins/tick.bas", "' auto_approve: plugin_changes\n"+tick)
	r.advance(time.Hour)
	if !r.sched(id).Paused || r.read("ticks.txt") != "" {
		t.Errorf("schedule: %+v", r.sched(id))
	}
}

func TestTheServerSaysThatItAcceptsChanges(t *testing.T) {
	for on, edit := range map[bool]func(*config.Config){true: accepting, false: nil} {
		r := newRig(t, edit)
		ctx, stop := context.WithCancel(context.Background())
		stop()
		r.Run(ctx)
		if r.said("accepted and run without asking you") != on {
			t.Errorf("set %v, said %q", on, r.events)
		}
	}
}
