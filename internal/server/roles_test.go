package server

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const aRole = `"roles": {"reader": {"description": "D", "instructions": "You read.", "tools": ["read_file", "start_background_task", "schedule_prompt"], "profile": "two"}}, `

// asRole restarts the server with other settings. What each prompt was sent is added to
// the models that it returns, under their name.
func (r *rig) asRole(settings string) map[string][]*scriptedModel {
	r.useConfig(settings)
	used := map[string][]*scriptedModel{}
	r.newModel = func(cfg config.Config) llm.Client {
		m := &scriptedModel{replies: []llm.Message{
			call("write_file", map[string]any{"path": "a.txt", "content": "x"}),
			call("start_background_task", map[string]any{"prompt": "more", "title": "T", "role": "igor"}), say("done")}}
		used[cfg.Model.Name] = append(used[cfg.Model.Name], m)
		return m
	}
	return used
}

func inRole(name string) tasks.Work {
	w := promptWork("x")
	w.InRole = name
	return w
}

// There is no chat here: all that it takes to have something done in a role is its name
// in the work.
func TestAPromptInARole(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	used := r.asRole(aRole + someProfiles)
	id := r.enqueue(inRole("reader"))
	r.settle()
	r.wantStatus(id, tasks.Done)
	if len(used["m2"]) != 1 || len(used["m1"]) != 0 { // on the profile of the role
		t.Fatalf("used %v", used)
	}
	m := used["m2"][0]
	if !slices.Equal(m.tools, []string{"read_file"}) || !strings.Contains(m.system, "# Your role\n\nThis is what you are here for. Keep to it in everything you do:\n\nYou read.\n\n# Background task\n\n") || strings.Contains(m.system, "# Making new tools") {
		t.Errorf("%q\n%s", m.tools, m.system)
	}
	// No task can start others, whatever its role.
	if !strings.Contains(m.results[0], "the role reader does not have write_file") || !strings.Contains(m.results[1], `no tool named "start_background_task"`) || r.read("a.txt") != "" {
		t.Errorf("%q", m.results)
	}
	if got := r.task(id); got.Profile == nil || got.Profile.Profile != "two" || len(r.store.Tasks()) != 1 {
		t.Errorf("%+v", got)
	}
	if text := r.details(id); !strings.Contains(text, "Role:      reader\n") || !strings.Contains(r.store.Listing(), "prompt (as reader, two)") {
		t.Error(text, r.store.Listing())
	}

	// One that was chosen for the work goes before that of the role.
	work := inRole("reader")
	work.Profile = r.target("one")
	r.wantStatus(r.enqueue(work), tasks.Queued)
	r.settle()
	if len(used["m1"]) != 1 {
		t.Errorf("used %v", used)
	}
}

func TestAScheduleGoesByTheRoleAsItIs(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	used := r.asRole(aRole + someProfiles)
	sch, err := r.store.AddSchedule(inRole("reader"), tasks.Timing{Every: "1h"}, version(""), 5)
	if err != nil {
		t.Fatal(err)
	}
	r.advance(time.Hour)
	if got := used["m2"][0]; !slices.Equal(got.tools, []string{"read_file", "previous_runs"}) {
		t.Errorf("%q", got.tools)
	}

	// The user changes the role.
	used = r.asRole(strings.NewReplacer("You read.", "You write.", `"read_file"`, `"write_file"`).Replace(aRole) + someProfiles)
	r.advance(time.Hour)
	if got := used["m2"][0]; !slices.Equal(got.tools, []string{"write_file", "previous_runs"}) || !strings.Contains(got.system, "You write.") || r.read("a.txt") != "x" {
		t.Errorf("%q\n%s", got.tools, got.system)
	}

	// And takes it away. Nothing is done in another role instead.
	used = r.asRole(someProfiles)
	r.advance(time.Hour)
	last := r.last(sch.ID)
	if len(used) != 0 || last.Status != tasks.Failed || last.Error != `not run: there is no role "reader" in the config; there are: igor. If the config was changed since igor-server started, restart it.` {
		t.Errorf("used %v, %+v", used, last)
	}
	if got := r.sched(sch.ID); got.Failures != 1 || got.Paused {
		t.Errorf("%+v", got)
	}
	if !strings.Contains(r.inbox(), `there is no role "reader"`) {
		t.Error(r.inbox())
	}
}

func TestTheUsersIgorIsThatOfTasksToo(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	used := r.asRole(`"roles": {"igor": {"description": "D", "tools": ["list_files"]}}, ` + someProfiles)
	r.enqueue(promptWork("x"))
	r.settle()
	if got := used["m1"][0].tools; !slices.Equal(got, []string{"list_files"}) {
		t.Errorf("%q", got)
	}
}

func TestOnlyPromptsHaveRoles(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	if _, err := r.store.Enqueue(tasks.Work{Kind: tasks.KindPlugin, Plugin: "a", InRole: "reader"}, ""); err == nil || !strings.Contains(err.Error(), "only a prompt can have a role") {
		t.Error(err)
	}
}
