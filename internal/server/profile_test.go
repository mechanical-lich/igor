package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const someProfiles = `"model": {"base_url": "http://near:1"}, "profile": "one", "profiles": {
	"one": {"model": {"name": "m1"}}, "two": {"model": {"name": "m2"}, "write_plugins": false}}`

// useConfig restarts the server with other settings. It returns a list to which
// the model of each prompt task is added.
func (r *rig) useConfig(settings string) *[]string {
	r.t.Helper()
	path := filepath.Join(filepath.Dir(r.cfg.Home), "igor-"+filepath.Base(r.cfg.Home)+".json")
	home, _ := json.Marshal(r.cfg.Home)
	if err := os.WriteFile(path, []byte(`{"home": `+string(home)+`, `+settings+`}`), 0o600); err != nil {
		r.t.Fatal(err)
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		r.t.Fatal(err)
	}
	used := &[]string{}
	poll := r.cancelPoll
	r.Server = New(cfg, r.store, func(cfg config.Config) llm.Client {
		*used = append(*used, cfg.Model.Name)
		return &scriptedModel{replies: []llm.Message{call("write_file", map[string]any{"path": "plugins/" + cfg.Model.Name + ".bas", "content": tick}), say("done")}}
	}, func(line string) { r.events = append(r.events, line) })
	r.cancelPoll = poll
	return used
}

func on(target *config.Target, text string) tasks.Work {
	w := promptWork(text)
	w.Profile = target
	return w
}

func (r *rig) target(name string) *config.Target {
	r.t.Helper()
	cfg, err := r.cfg.UseProfile(name)
	if err != nil {
		r.t.Fatal(err)
	}
	return cfg.Target()
}

func TestEachPromptRunsOnItsOwnProfile(t *testing.T) {
	r := newRig(t, nil)
	used := r.useConfig(someProfiles)
	var ids []string
	for _, name := range []string{"one", "two", "one", "two"} {
		ids = append(ids, r.enqueue(on(r.target(name), "x")))
		r.now = r.now.Add(time.Second)
	}
	r.settle()
	// Those on one profile go together, so that the server changes model once.
	if got := strings.Join(*used, " "); got != "m1 m1 m2 m2" {
		t.Errorf("models used: %s", got)
	}
	for _, id := range ids {
		r.wantStatus(id, tasks.Done)
	}
	// And with that profile's settings, not only its model.
	if r.read("plugins/m1.bas") == "" || r.read("plugins/m2.bas") != "" {
		t.Error("write_plugins was not taken from the task's profile")
	}
	log, _ := os.ReadFile(r.task(ids[1]).Log)
	if !strings.Contains(string(log), `"profile":"two"`) {
		t.Errorf("log: %.300s", log)
	}
}

func TestOneProfileCannotKeepTheOthersWaiting(t *testing.T) {
	r := newRig(t, nil)
	used := r.useConfig(someProfiles)
	add := func(name string) { r.enqueue(on(r.target(name), "x")); r.now = r.now.Add(time.Second) }
	add("one")
	add("two")
	for range 4 { // another for the first profile arrives during every run
		r.Step(t.Context())
		r.enqueue(on(r.target("one"), "x"))
		r.prompts.wait()
		r.now = r.now.Add(time.Second)
	}
	if at := strings.Join(*used, " "); !strings.HasPrefix(at, "m1 m2") {
		t.Errorf("models used: %s", at)
	}
}

func TestOldPromptsStayOnTheProfileTheyFirstUsed(t *testing.T) {
	r := newRig(t, nil)
	r.useConfig(someProfiles)
	id := r.schedulePrompt("x", tasks.Timing{Every: "1h"}) // from before there were profiles
	r.advance(time.Hour)
	if got := r.sched(id).Profile; got == nil || got.Profile != "one" {
		t.Fatalf("profile: %+v", got)
	}
	used := r.useConfig(strings.Replace(someProfiles, `"profile": "one"`, `"profile": "two"`, 1))
	r.advance(time.Hour)
	if got := strings.Join(*used, " "); got != "m1" {
		t.Errorf("restarting the server with another profile moved it to %s", got)
	}
}

func TestAChangedProfilePausesItsSchedules(t *testing.T) {
	moved := strings.Replace(someProfiles, `"name": "m1"`, `"name": "m1", "base_url": "https://far.example"`, 1)
	for name, c := range map[string]struct{ settings, why string }{
		"another server": {moved, "server: was http://near:1, now https://far.example"},
		"another model":  {strings.Replace(someProfiles, `"m1"`, `"m9"`, 1), "model: was m1, now m9"},
		"gone":           {`"model": {"name": "m1"}, "profile": "x", "profiles": {"x": {}}`, `there is no profile "one" in the config`},
		"no profiles":    {`"model": {"name": "m1"}`, "the config has no profiles"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			r.useConfig(someProfiles)
			sch, err := r.store.AddSchedule(on(r.target("one"), "x"), tasks.Timing{Every: "1h"}, version(""), 5)
			if err != nil {
				t.Fatal(err)
			}
			later, _ := r.store.AddOnce(on(r.target("one"), "x"), r.now.Add(time.Hour), version(""), 5)
			used := r.useConfig(c.settings)
			r.advance(time.Hour)
			got := r.sched(sch.ID)
			if !got.Paused || !strings.Contains(got.PausedReason, c.why) || got.Profile.Model != "m1" || len(*used) != 0 {
				t.Errorf("models used %q, schedule: %+v", *used, got)
			}
			if once := r.task(later.ID); once.Status != tasks.Failed || !strings.Contains(once.Error, c.why) {
				t.Errorf("one-off: %+v", once)
			}
			if !strings.Contains(r.inbox(), c.why) || !r.said("schedule "+sch.ID+" paused") {
				t.Errorf("inbox:\n%s", r.inbox())
			}
		})
	}
	t.Run("tuning", func(t *testing.T) {
		r := newRig(t, nil)
		r.useConfig(someProfiles)
		sch, _ := r.store.AddSchedule(on(r.target("one"), "x"), tasks.Timing{Every: "1h"}, version(""), 5)
		r.useConfig(strings.Replace(someProfiles, `"name": "m1"`, `"name": "m1", "temperature": 1, "context_tokens": 9000`, 1))
		r.advance(time.Hour)
		if got := r.sched(sch.ID); got.Paused || got.Runs != 1 {
			t.Errorf("schedule: %+v", got)
		}
	})
}

func TestChangedProfilesCanBeAcceptedAutomatically(t *testing.T) {
	const auto = `"tasks": {"auto_approve": ["profile_changes"]}, `
	r := newRig(t, nil)
	r.useConfig(someProfiles)
	sch, _ := r.store.AddSchedule(on(r.target("one"), "x"), tasks.Timing{Every: "1h"}, version(""), 5)
	later, _ := r.store.AddOnce(on(r.target("one"), "x"), r.now.Add(time.Hour), version(""), 5)
	for _, model := range []string{"m8", "m9"} {
		used := r.useConfig(auto + strings.Replace(someProfiles, `"m1"`, `"`+model+`"`, 1))
		r.advance(time.Hour)
		if len(*used) == 0 || (*used)[0] != model {
			t.Errorf("used %q", *used)
		}
	}
	got := r.sched(sch.ID)
	if got.Paused || got.Runs != 2 || got.Profile.Model != "m9" || got.Accepted == nil || got.Accepted.Was.Model != "m1" {
		t.Fatalf("schedule: %+v", got)
	}
	if once := r.task(later.ID); once.Status != tasks.Done || once.Accepted == nil {
		t.Errorf("one-off: %+v", once)
	}
	for where, text := range map[string]string{"inbox": r.inbox(), "-tasks": r.store.Listing()} {
		if !strings.Contains(text, "accepted automatically") || !strings.Contains(text, "model: was m1, now m9") {
			t.Errorf("%s:\n%s", where, text)
		}
	}
	// Accepting changed plugins is another thing.
	r.useConfig(strings.Replace(auto, "profile_changes", "plugin_changes", 1) + strings.Replace(someProfiles, `"m1"`, `"m7"`, 1))
	r.advance(time.Hour)
	if !r.sched(sch.ID).Paused {
		t.Error("only plugin changes were to be accepted")
	}
}
