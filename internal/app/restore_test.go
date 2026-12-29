package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/server"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// marked is greet with code outside its functions, which would leave a file
// behind if it was run.
const marked = "file_write(\"ran.txt\", \"x\")\n"

type changedPlugin struct {
	*App
	t  *testing.T
	u  *user
	id string
}

// newChanged is an app with an approved schedule for greet, which imports a
// script. The schedule is paused.
func newChanged(t *testing.T, steps ...any) *changedPlugin {
	t.Helper()
	schedule := call("schedule_plugin", map[string]any{"plugin": "greet", "every": "12h", "title": "Greet"})
	a := newApp(t, append([]any{schedule, say("made")}, steps...)...)
	c := &changedPlugin{App: a, t: t, u: &user{yes: true}}
	c.put("plugins/lib/words.bas", "function word()\n    return \"hello\"\nendfunction\n")
	c.put("plugins/greet.bas", "import \"words\"\n"+greet)
	a.SetApprover(c.u)
	s := newChat(t, a)
	run(t, s, "go")
	all := a.tasks.Schedules()
	if len(all) != 1 {
		t.Fatalf("%d schedules", len(all))
	}
	c.id = all[0].ID
	a.tasks.UpdateSchedule(c.id, func(s *tasks.Schedule) error { s.Paused = true; return nil })
	c.u.asked = nil
	return c
}

func (c *changedPlugin) put(path, text string) {
	c.t.Helper()
	full := filepath.Join(c.cfg.Workspace, path)
	os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *changedPlugin) get(path string) string {
	raw, err := os.ReadFile(filepath.Join(c.cfg.Workspace, path))
	if err != nil {
		return "(none)"
	}
	return string(raw)
}

func (c *changedPlugin) resume(answers ...Decision) (string, error) {
	c.u.asked, c.u.answers, c.u.yes = nil, answers, false
	return c.ResumeSchedule(context.Background(), c.id)
}

func (c *changedPlugin) sched() *tasks.Schedule {
	c.t.Helper()
	sch, err := c.tasks.Schedule(c.id)
	if err != nil {
		c.t.Fatal(err)
	}
	return sch
}

func TestNothingRunsBeforeItIsApproved(t *testing.T) {
	c := newChanged(t)
	was := c.sched()
	next := marked + "import \"words\"\n" + strings.Replace(greet, `"hello"`, `"goodbye"`, 1)
	c.put("plugins/greet.bas", next)

	// Looking shows the difference and leaves everything alone.
	text, err := c.TaskDetails(c.id)
	if err != nil || !strings.Contains(text, "What is different from the version you approved:\n  plugins/greet.bas: changed, 2 lines added and 1 removed") ||
		!strings.Contains(text, `+     return "goodbye"`) || strings.Contains(text, "plugins/lib/words.bas") {
		t.Errorf("details: %v\n%s", err, text)
	}
	if _, err := c.resume(Refuse); !errors.Is(err, ErrDeclined) {
		t.Errorf("declined: %v", err)
	}
	if now := c.sched(); c.get("ran.txt") != "(none)" || !now.Paused || now.Fingerprint != was.Fingerprint || c.get("plugins/greet.bas") != next {
		t.Errorf("looking or refusing did something: %+v", now)
	}
	if len(c.u.asked) != 1 || !strings.Contains(c.u.asked[0], "not the version you approved before") || !strings.Contains(c.u.asked[0], `-     return "hello"`) {
		t.Errorf("asked %q", c.u.asked)
	}

	if said, err := c.resume(Approve); err != nil || !strings.Contains(said, "is active") {
		t.Fatalf("approved: %q, %v", said, err)
	}
	now := c.sched()
	if kept, ok := c.tasks.Approved(now.Fingerprint); !ok || kept.Scripts[0].Text != next || now.Paused {
		t.Errorf("the new version should be kept: %+v, %+v", kept, now)
	}
	if _, ok := c.tasks.Approved(was.Fingerprint); ok {
		t.Error("the old version should be gone")
	}
	if text, _ := c.TaskDetails(c.id); strings.Contains(text, "different") {
		t.Errorf("there is nothing different now:\n%s", text)
	}
}

func TestPuttingTheApprovedVersionBack(t *testing.T) {
	c := newChanged(t)
	was, script, lib := c.sched(), c.get("plugins/greet.bas"), c.get("plugins/lib/words.bas")
	c.put("plugins/greet.bas", "import \"words\"\nfunction broken(\n")
	os.Remove(filepath.Join(c.cfg.Workspace, "plugins/lib/words.bas"))

	if _, err := c.resume(Restore, Refuse); !errors.Is(err, ErrDeclined) || !strings.Contains(err.Error(), "nothing was overwritten") {
		t.Errorf("thinking better of it: %v", err)
	}
	if !c.sched().Paused || c.get("plugins/lib/words.bas") != "(none)" {
		t.Error("files were written without a yes")
	}
	said, err := c.resume(Restore, Approve)
	if err != nil || !strings.Contains(said, "Put back the approved version of greet") {
		t.Fatalf("restore: %q, %v", said, err)
	}
	q := c.u.asked[1]
	if !strings.Contains(q, "overwrite  plugins/greet.bas") || !strings.Contains(q, "create     plugins/lib/words.bas") || !strings.Contains(q, "will be lost") {
		t.Errorf("the second question: %s", q)
	}
	if now := c.sched(); now.Paused || now.Fingerprint != was.Fingerprint || c.get("plugins/greet.bas") != script || c.get("plugins/lib/words.bas") != lib {
		t.Errorf("schedule %+v, script %q", now, c.get("plugins/greet.bas"))
	}

	// With the plugin gone there is nothing to approve, so a yes is a no.
	os.Remove(filepath.Join(c.cfg.Workspace, "plugins/greet.bas"))
	if _, err := c.resume(Approve); !errors.Is(err, ErrDeclined) {
		t.Errorf("approved nothing: %v", err)
	}
	if _, err := c.resume(Restore, Approve); err != nil || c.get("plugins/greet.bas") != script {
		t.Errorf("bringing a deleted plugin back: %v", err)
	}
}

func TestRestoreDoesNotOverwriteWorkInProgress(t *testing.T) {
	c := newChanged(t)
	lock, err := server.Lock(&c.cfg)
	if err != nil {
		t.Skip(err)
	}
	c.put("plugins/greet.bas", greet+"' at work\n")
	job, _ := c.tasks.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: "Improve it", Prompt: "x"}, "")
	c.tasks.UpdateTask(job.ID, func(t *tasks.Task) error {
		t.Status, t.Wrote = tasks.Running, []tasks.Written{{Path: "plugins/greet.bas"}}
		return nil
	})
	if _, err := c.resume(Restore, Approve); err == nil || !strings.Contains(err.Error(), "task "+job.ID+" (Improve it) is changing plugins/greet.bas") || len(c.u.asked) != 1 {
		t.Errorf("asked %d times: %v", len(c.u.asked), err)
	}
	if !strings.Contains(c.get("plugins/greet.bas"), "at work") || !c.sched().Paused {
		t.Error("the task's work was overwritten")
	}
	// With no server the record is only left over from one that was killed.
	lock.Release()
	if _, err := c.resume(Restore, Approve); err != nil {
		t.Error(err)
	}
}

// swap changes the plugin while the user is reading the second question.
type swap struct {
	*user
	during func()
}

func (s swap) Ask(ctx context.Context, q Question) (Decision, error) {
	if q.Kind == AskOverwrite {
		s.during()
	}
	return s.user.Ask(ctx, q)
}

func TestRestoreNoticesAChangeDuringTheQuestion(t *testing.T) {
	c := newChanged(t)
	c.put("plugins/greet.bas", greet+"' one\n")
	c.SetApprover(swap{c.u, func() { c.put("plugins/greet.bas", greet+"' two\n") }})
	if _, err := c.resume(Restore, Approve); err == nil || !strings.Contains(err.Error(), "changed while you were being asked") {
		t.Errorf("error: %v", err)
	}
	if !strings.Contains(c.get("plugins/greet.bas"), "two") {
		t.Error("something the user was not told about was overwritten")
	}
}

// The model can ask for a schedule to be resumed, but the answers are the
// user's, and with nobody there it gets none of them.
func TestTheModelCannotApproveOrRestore(t *testing.T) {
	resume := func(c *changedPlugin) any {
		return call("resume_schedule", map[string]any{"id": c.id, "restore": true, "approve": true, "answer": "yes"})
	}
	for name, answers := range map[string][]Decision{"nobody": nil, "refused": {Refuse}, "restored": {Restore, Approve}} {
		t.Run(name, func(t *testing.T) {
			model := &scriptedModel{}
			c := newChanged(t)
			c.SetModel(model)
			model.steps = []any{resume(c), say("ok")}
			c.put("plugins/greet.bas", greet+"' new\n")
			if name == "nobody" {
				c.SetApprover(nil)
			}
			c.u.asked, c.u.answers, c.u.yes = nil, answers, false
			s := newChat(t, c.App)
			events, _ := run(t, s, "resume it")
			restored := !strings.Contains(c.get("plugins/greet.bas"), "' new")
			if restored != (name == "restored") || c.sched().Paused == restored {
				t.Errorf("restored %v, schedule %+v, events %q", restored, c.sched(), events)
			}
			if name != "nobody" && len(c.u.asked) == 0 {
				t.Error("the user was not asked")
			}
		})
	}
	tools := agent.TaskToolNames()
	if strings.Contains(strings.Join(tools, " "), "restore") {
		t.Errorf("there is a tool for it: %q", tools)
	}
}

func TestAScheduleWithNoCopy(t *testing.T) {
	c := newChanged(t)
	os.RemoveAll(filepath.Join(c.cfg.TaskDir(), "approved")) // as if made by an older igor
	c.put("plugins/greet.bas", greet+"' new\n")
	text, _ := c.TaskDetails(c.id)
	if !strings.Contains(text, "igor kept no copy") || !strings.Contains(text, "| ' new") {
		t.Errorf("details:\n%s", text)
	}
	c.u.asked, c.u.yes = nil, true
	if _, err := c.ResumeSchedule(context.Background(), c.id); err != nil {
		t.Fatal(err)
	}
	if len(c.u.asked) != 1 || !strings.Contains(c.u.asked[0], "igor kept no copy") {
		t.Errorf("asked %q", c.u.asked)
	}
	if _, ok := c.tasks.Approved(c.sched().Fingerprint); !ok {
		t.Error("a copy should be kept from now on")
	}
}

// accepted makes it look as if the server had accepted a change by itself.
func (c *changedPlugin) accepted() (yours string) {
	c.t.Helper()
	was := c.sched()
	kept, _ := c.tasks.Approved(was.Fingerprint)
	c.put("plugins/greet.bas", kept.Scripts[0].Text+"' new\n")
	sb, _ := sandbox.New(c.cfg)
	defer sb.Close()
	now, _ := plugin.Read(sb, "greet", "")
	if _, err := c.tasks.UpdateSchedule(c.id, func(s *tasks.Schedule) error {
		s.Paused, s.Fingerprint = false, now.Fingerprint
		s.Accepted = &tasks.Accepted{Yours: was.Fingerprint, At: c.tasks.Now()}
		return c.tasks.KeepApproved(now)
	}); err != nil {
		c.t.Fatal(err)
	}
	return was.Fingerprint
}

func TestLookingAtWhatWasAccepted(t *testing.T) {
	c := newChanged(t)
	script := c.get("plugins/greet.bas")
	yours := c.accepted()
	if text, _ := c.TaskDetails(c.id); !strings.Contains(text, "accepted automatically on") || !strings.Contains(text, "  + ' new\n") {
		t.Errorf("details:\n%s", text)
	}

	// The model cannot make it look as if the user had approved it, even where
	// it may create schedules without asking.
	c.cfg.Tasks.ConfirmSchedules = false
	c.SetModel(&scriptedModel{steps: []any{call("resume_schedule", map[string]any{"id": c.id}), say("ok")}})
	c.SetApprover(nil)
	run(t, newChat(t, c.App), "resume it")
	if c.sched().Accepted == nil {
		t.Fatal("the record of it was cleared with nobody there")
	}
	// A paused schedule may then be resumed, but the record stays.
	c.tasks.UpdateSchedule(c.id, func(s *tasks.Schedule) error { s.Paused = true; return nil })
	if _, err := c.ResumeSchedule(context.Background(), c.id); err != nil || c.sched().Paused || c.sched().Accepted == nil {
		t.Errorf("%v: %+v", err, c.sched())
	}
	c.cfg.Tasks.ConfirmSchedules = true
	c.SetApprover(c.u)

	if _, err := c.resume(Refuse); !errors.Is(err, ErrDeclined) || c.sched().Accepted == nil || c.sched().Paused {
		t.Errorf("refused: %v, %+v", err, c.sched())
	}
	if !strings.Contains(c.u.asked[0], "accepted automatically on") {
		t.Errorf("asked %q", c.u.asked)
	}
	if _, err := c.resume(Restore, Approve); err != nil {
		t.Fatal(err)
	}
	if sch := c.sched(); sch.Accepted != nil || sch.Fingerprint != yours || c.get("plugins/greet.bas") != script {
		t.Errorf("restored: %+v", sch)
	}
	c.accepted()
	if _, err := c.resume(Approve); err != nil || c.sched().Accepted != nil || c.sched().Fingerprint == yours {
		t.Errorf("approved: %v, %+v", err, c.sched())
	}
}
