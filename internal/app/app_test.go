package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// scriptedModel answers from a list. A step is a message to reply with, an
// error, or a function to run in place of the model.
type scriptedModel struct{ steps []any }

func (m *scriptedModel) Chat(ctx context.Context, _ []llm.Message, _ []llm.ToolDef) (llm.Message, error) {
	if len(m.steps) == 0 {
		return llm.Message{}, errors.New("scripted model ran out of replies")
	}
	step := m.steps[0]
	m.steps = m.steps[1:]
	switch step := step.(type) {
	case error:
		return llm.Message{}, step
	case func(context.Context) error:
		return llm.Message{}, step(ctx)
	}
	reply := step.(llm.Message)
	reply.Role = llm.RoleAssistant
	return reply, nil
}

func call(name string, args map[string]any) llm.Message {
	raw, _ := json.Marshal(args)
	return llm.Message{ToolCalls: []llm.ToolCall{{ID: "1", Type: "function", Function: llm.FunctionCall{Name: name, Arguments: string(raw)}}}}
}

func say(text string) llm.Message { return llm.Message{Content: text} }

// hang is a model that never answers. It closes started once it is asked.
func hang(started chan struct{}) func(context.Context) error {
	return func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
}

func newApp(t *testing.T, steps ...any) *App {
	t.Helper()
	path := filepath.Join(t.TempDir(), "igor.json")
	if err := os.WriteFile(path, []byte(`{"home": "home", "limits": {"max_steps": 4}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	a.SetModel(&scriptedModel{steps})
	return a
}

func newChat(t *testing.T, a *App) *Session {
	t.Helper()
	s, err := a.NewChat()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// run takes a turn in the background and returns its events in short form.
func run(t *testing.T, s *Session, text string) (events []string, last Event) {
	t.Helper()
	turn, err := s.Start(text)
	if err != nil {
		t.Fatal(err)
	}
	for {
		e, ok := turn.Next()
		if !ok {
			return events, last
		}
		last = e
		if e.Kind == StepStarted {
			continue
		}
		events = append(events, fmt.Sprintf("%d %s %s", e.Kind, e.Name, e.Text))
	}
}

func chats(t *testing.T, a *App) []string {
	t.Helper()
	all, err := a.Chats()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range all {
		out = append(out, fmt.Sprintf("%s: %s (%d)", c.ID, c.Title, c.Turns))
	}
	return out
}

func logs(t *testing.T, a *App) int {
	entries, _ := os.ReadDir(a.cfg.LogDir)
	return len(entries)
}

func TestEventsOfATurnArriveInOrder(t *testing.T) {
	a := newApp(t,
		call("write_file", map[string]any{"path": "a.txt", "content": "milk"}),
		&llm.StatusError{Code: 500},
		call("read_file", map[string]any{"path": "a.txt"}),
		call("read_file", map[string]any{"path": "b.txt"}),
		say("done"))
	s := newChat(t, a)
	before := s.ContextUse()
	events, last := run(t, s, "go")
	if last.Kind != Answer || last.Text != "done" {
		t.Fatalf("last event %+v", last)
	}
	kinds := ""
	for _, e := range events {
		kinds += e[:1]
	}
	if want := fmt.Sprint(ToolCall, ToolResult, Retrying, ToolCall, ToolResult, ToolCall, ToolResult, Answer); kinds != strings.ReplaceAll(want, " ", "") {
		t.Errorf("event kinds %s in %q", kinds, events)
	}
	if !strings.Contains(events[4], "read_file milk") {
		t.Errorf("events: %q", events)
	}
	if before <= 0 || s.ContextUse() <= before {
		t.Errorf("context use went from %d to %d", before, s.ContextUse())
	}
	if got := chats(t, a); !reflect.DeepEqual(got, []string{s.ID() + ": go (1)"}) {
		t.Errorf("saved chats: %q", got)
	}
}

func TestStoppingATurn(t *testing.T) {
	started := make(chan struct{})
	a := newApp(t, say("first"), call("list_files", nil), hang(started), say("after"))
	s := newChat(t, a)
	run(t, s, "one")

	turn, err := s.Start("two")
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := s.Start("three"); !errors.Is(err, ErrBusy) {
		t.Errorf("a second turn at the same time: %v", err)
	}
	if err := s.Save(); !errors.Is(err, ErrBusy) {
		t.Errorf("saving during a turn: %v", err)
	}
	turn.Stop()
	var last Event
	for e, ok := turn.Next(); ok; e, ok = turn.Next() {
		last = e
	}
	if last.Kind != TurnFailed || !errors.Is(last.Err, context.Canceled) {
		t.Errorf("last event %+v", last)
	}
	// The stopped turn has left no trace, and the chat carries on.
	if _, last := run(t, s, "three"); last.Text != "after" {
		t.Errorf("next turn: %+v", last)
	}
	saved, _ := a.OpenChat(s.ID())
	defer saved.Close()
	for _, m := range saved.Saved().Messages {
		if m.Content == "two" || m.Role == llm.RoleTool {
			t.Errorf("the stopped turn was saved: %+v", m)
		}
	}
}

func TestClosingStopsTheTurnAndNothingIsSavedAfterwards(t *testing.T) {
	started := make(chan struct{})
	a := newApp(t, hang(started))
	s := newChat(t, a)
	turn, _ := s.Start("one")
	<-started
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-turn.Done():
	default:
		t.Error("the turn is still running")
	}
	if _, err := s.Start("two"); err == nil {
		t.Error("a closed chat accepted a message")
	}
	if got := chats(t, a); len(got) != 0 {
		t.Errorf("saved %q", got)
	}

	// A tool that ignores being cancelled finishes later, and too late.
	old := closeWait
	closeWait = 10 * time.Millisecond
	defer func() { closeWait = old }()
	release, started := make(chan struct{}), make(chan struct{})
	a.SetModel(stubborn{started, release})
	s = newChat(t, a)
	turn, _ = s.Start("one")
	<-started
	if err := s.Close(); err == nil {
		t.Error("Close should say that something is still running")
	}
	close(release)
	<-turn.Done()
	if got := chats(t, a); len(got) != 0 {
		t.Errorf("a closed chat was saved: %q", got)
	}
}

type stubborn struct{ started, release chan struct{} }

func (m stubborn) Chat(context.Context, []llm.Message, []llm.ToolDef) (llm.Message, error) {
	close(m.started)
	<-m.release
	return llm.Message{Role: llm.RoleAssistant, Content: "too late"}, nil
}

func TestAPanicEndsOnlyTheTurn(t *testing.T) {
	a := newApp(t, func(context.Context) error { panic("bug") }, say("fine"))
	s := newChat(t, a)
	if _, last := run(t, s, "one"); last.Kind != TurnFailed || !strings.Contains(last.Err.Error(), "bug") {
		t.Errorf("last event %+v", last)
	}
	if _, last := run(t, s, "two"); last.Text != "fine" {
		t.Errorf("next turn %+v", last)
	}
	if got := chats(t, a); len(got) != 1 || !strings.Contains(got[0], "two (1)") {
		t.Errorf("saved %q", got)
	}
}

const greet = `function manifest()
    return {"name": "greet", "description": "Greet.", "params": []}
endfunction
function run(args)
    return "hello"
endfunction
`

type user struct {
	yes     bool
	answers []Decision // to Ask, in turn; after that it goes by yes
	asked   []string
}

func (u *user) Approve(_ context.Context, question string) (bool, error) {
	u.asked = append(u.asked, question)
	return u.yes, nil
}

func (u *user) Ask(_ context.Context, q Question) (Decision, error) {
	u.asked = append(u.asked, q.Text)
	if len(u.answers) > 0 {
		answer := u.answers[0]
		u.answers = u.answers[1:]
		return answer, nil
	}
	if u.yes {
		return Approve, nil
	}
	return Refuse, nil
}

func writePlugin(t *testing.T, a *App, source string) {
	t.Helper()
	dir := filepath.Join(a.cfg.Workspace, "plugins")
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "greet.bas"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestApprovingSchedules(t *testing.T) {
	schedule := call("schedule_plugin", map[string]any{"plugin": "greet", "every": "12h", "title": "Greet"})
	a := newApp(t, schedule, say("refused"), schedule, say("made"), schedule, say("nobody"))
	writePlugin(t, a, greet)
	u := &user{}
	a.SetApprover(u)
	s := newChat(t, a)

	if events, _ := run(t, s, "one"); !strings.Contains(events[1], "did not approve") || len(a.tasks.Schedules()) != 0 {
		t.Errorf("declined: %q", events)
	}
	u.yes = true
	run(t, s, "two")
	made := a.tasks.Schedules()
	if len(made) != 1 || len(u.asked) != 2 || !strings.Contains(u.asked[1], "every 12h") {
		t.Fatalf("approved: %d schedules after asking %q", len(made), u.asked)
	}

	// Resuming one whose plugin was edited asks again.
	id := made[0].ID
	a.tasks.UpdateSchedule(id, func(s *tasks.Schedule) error { s.Paused = true; return nil })
	writePlugin(t, a, greet+"' edited\n")
	u.yes = false
	if _, err := a.ResumeSchedule(context.Background(), id); !errors.Is(err, ErrDeclined) {
		t.Errorf("resume declined: %v", err)
	}
	u.yes = true
	said, err := a.ResumeSchedule(context.Background(), id)
	if err != nil || !strings.Contains(said, "is active") || strings.Contains(said, "the user") {
		t.Errorf("resume approved: %q, %v", said, err)
	}

	a.SetApprover(nil)
	if events, _ := run(t, s, "three"); !strings.Contains(events[1], "nobody there") || len(a.tasks.Schedules()) != 1 {
		t.Errorf("no approver: %q", events)
	}
}

func TestDeletingAChatRemovesOnlyItsFiles(t *testing.T) {
	a := newApp(t, say("1"), say("2"), say("3"))
	first := newChat(t, a)
	run(t, first, "first")
	first.Close()
	again, _ := a.OpenChat(first.ID()) // a second log for the same chat
	run(t, again, "more")
	again.Close()
	second := newChat(t, a)
	run(t, second, "second")
	second.Close()
	task := filepath.Join(a.cfg.LogDir, "session-20260101-000000.jsonl")
	os.WriteFile(task, []byte(`{"event":"session","task":"t-1"}`+"\n"+`{"event":"user","chat":"`+first.ID()+`"}`+"\n"), 0o600)
	other := filepath.Join(a.cfg.LogDir, "mine.jsonl")
	os.WriteFile(other, []byte(`{"event":"session","chat":"`+first.ID()+`"}`+"\n"), 0o600)

	for _, id := range []string{"", "../notes", first.ID() + "/../" + second.ID(), "*", "20200101-000000"} {
		if _, err := a.DeleteChat(id); err == nil {
			t.Errorf("DeleteChat(%q) did not fail", id)
		}
	}
	if len(chats(t, a)) != 2 || logs(t, a) != 5 {
		t.Fatalf("a bad id deleted something: %q, %d logs", chats(t, a), logs(t, a))
	}
	n, err := a.DeleteChat(first.ID())
	if err != nil || n != 2 {
		t.Errorf("deleted %d logs, %v", n, err)
	}
	if got := chats(t, a); len(got) != 1 || !strings.HasPrefix(got[0], second.ID()) || logs(t, a) != 3 {
		t.Errorf("left: %q and %d logs", got, logs(t, a))
	}
}

func TestSwitchingChats(t *testing.T) {
	list := call("list_files", nil)
	a := newApp(t, say("1"), list, list, list, list, say("2"), say("3"))
	first := newChat(t, a)
	run(t, first, "first")
	// Reaching the step limit keeps the work in the chat but not on disk.
	if _, last := run(t, first, "too long"); last.Kind != TurnFailed {
		t.Fatalf("last event %+v", last)
	}
	if got := chats(t, a); !strings.Contains(got[0], "(1)") {
		t.Errorf("before saving: %q", got)
	}
	if err := first.Save(); err != nil {
		t.Fatal(err)
	}
	first.Close()
	if got := chats(t, a); !strings.Contains(got[0], "(2)") {
		t.Errorf("after saving: %q", got)
	}

	second := newChat(t, a)
	run(t, second, "second")
	updated := func() []string { return chats(t, a) }
	before := updated()
	back, err := a.OpenChat(first.ID())
	if err != nil || !back.Resumed() {
		t.Fatal(err)
	}
	if back.Save(); !reflect.DeepEqual(updated(), before) {
		t.Error("looking at a chat counted as using it")
	}
	back.Close()
	if n := logs(t, a); n != 2 {
		t.Errorf("%d logs, want none for a chat that was only looked at", n)
	}
	if latest, err := a.OpenLatest(); err != nil || latest.ID() != second.ID() {
		t.Errorf("latest: %v", err)
	} else {
		latest.Close()
	}
}

func TestOverviewAndInbox(t *testing.T) {
	a := newApp(t)
	if _, err := a.OpenLatest(); !errors.Is(err, ErrNoChats) {
		t.Errorf("no chats: %v", err)
	}
	finish := func(title string) {
		job, err := a.tasks.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: title, Prompt: "x"}, "")
		if err != nil {
			t.Fatal(err)
		}
		a.tasks.UpdateTask(job.ID, func(t *tasks.Task) error { t.Status, t.Finished = tasks.Done, a.tasks.Now(); return nil })
	}
	finish("One")
	time.Sleep(time.Millisecond)
	finish("Two")
	a.tasks.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Plugin: "greet"}, tasks.Timing{Every: "12h"}, version(""), 5)
	a.notes.Add("likes tea")
	a.notes.Add("likes tea and cake")

	o := a.Overview()
	if o.Err != nil || len(o.Tasks) != 2 || o.Tasks[0].Title != "Two" || len(o.Schedules) != 1 || o.Unseen != 2 || len(o.Notes) != 2 || o.ServerRunning {
		t.Fatalf("overview: %+v", o)
	}
	if err := a.MarkSeen(o.Inbox); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	finish("Three")
	if o = a.Overview(); o.Unseen != 1 || o.Inbox.News != 3 || !strings.Contains(o.Inbox.Text(), "One") {
		t.Errorf("after marking as seen: %d unseen, %q", o.Unseen, o.Inbox.Text())
	}

	if err := a.DeleteNote(o.Notes[0]); err != nil {
		t.Fatal(err)
	}
	if left, _ := a.Notes(); len(left) != 1 || !strings.HasPrefix(left[0], "likes tea and cake") {
		t.Errorf("left %q", left)
	}
	if err := a.DeleteNote(o.Notes[0]); err == nil {
		t.Error("deleting a note twice should fail")
	}
}

// streamingModel writes its replies in pieces. Each step is what it reports
// before the reply of the scriptedModel's step in the same place.
type streamingModel struct {
	scriptedModel
	deltas [][]llm.Delta
}

func (m *streamingModel) Stream(ctx context.Context, messages []llm.Message, tools []llm.ToolDef, onDelta func(llm.Delta)) (llm.Message, error) {
	for _, d := range m.deltas[0] {
		onDelta(d)
	}
	m.deltas = m.deltas[1:]
	return m.Chat(ctx, messages, tools)
}

func TestReportingARepliesPieces(t *testing.T) {
	listing := call("list_files", map[string]any{})
	listing.Content = "Let me look."
	piece := func(args string) llm.Delta {
		return llm.Delta{Kind: llm.DeltaToolCall, Name: "write_file", Text: args}
	}
	model := &streamingModel{
		scriptedModel{[]any{&llm.StatusError{}, listing, say("Done.")}},
		[][]llm.Delta{
			{{Kind: llm.DeltaContent, Text: "Lost"}},
			{{Kind: llm.DeltaThinking, Text: "pondering"}, {Kind: llm.DeltaContent, Text: "Let me look."},
				piece(""), piece(`{"content":"a `), piece(`\"b\" c"`), piece(`,"path":"plugins/x.bas"`), piece("}"),
				{Kind: llm.DeltaToolCall, Name: "list_files", Index: 1}},
			{{Kind: llm.DeltaContent, Text: "Done."}},
		},
	}
	a := newApp(t)
	a.SetModel(model)
	a.SetStreaming(true)
	s := newChat(t, a)
	turn, err := s.Start("go")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for e, ok := turn.Next(); ok; e, ok = turn.Next() {
		if e.Kind != ToolResult && e.Kind != Retrying {
			got = append(got, strings.TrimSpace(fmt.Sprintf("%d %s%s", e.Kind, e.Text, e.Label)))
			if e.Kind == StepStarted {
				got[len(got)-1] += fmt.Sprint("step ", e.Step)
			}
			continue
		}
		got = append(got, fmt.Sprint(int(e.Kind)))
	}
	event := func(kind EventKind, text string) string { return strings.TrimSpace(fmt.Sprintf("%d %s", kind, text)) }
	want := []string{
		fmt.Sprint(int(StepStarted), "step 1"), event(Writing, "Lost"), event(Retrying, ""),
		event(Thinking, "pondering"), event(Writing, "Let me look."),
		event(Preparing, "write_file"), event(Preparing, "Writing plugin x"), event(Preparing, "Listing files"),
		event(Said, "Let me look."), event(ToolCall, "{}Listing files"), event(ToolResult, ""),
		fmt.Sprint(int(StepStarted), "step 2"), event(Writing, "Done."), event(Answer, "Done."),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	for _, m := range s.Saved().Messages {
		if strings.Contains(m.Content, "pondering") || strings.Contains(m.Content, "Lost") {
			t.Errorf("kept what was only for show: %+v", m)
		}
	}

	// Without SetStreaming the model is asked in the ordinary way.
	model.steps = []any{say("plain")}
	b := newApp(t)
	b.SetModel(model)
	if _, last := run(t, newChat(t, b), "go"); last.Text != "plain" {
		t.Errorf("not streaming: %+v", last)
	}
}

func TestPiecesThatNobodyCollectedAreJoined(t *testing.T) {
	turn := &Turn{}
	turn.more = sync.NewCond(&turn.mu)
	for _, e := range []Event{
		{Kind: Thinking, Text: "a"}, {Kind: Thinking, Text: "b"}, {Kind: Writing, Text: "c"}, {Kind: Writing, Text: "d"},
		{Kind: ToolCall, Text: "e"}, {Kind: ToolCall, Text: "f"}, {Kind: Writing, Text: "g"},
	} {
		turn.add(e)
	}
	turn.finish(Event{Kind: Answer, Text: "h"})
	var got []string
	for e, ok := turn.Next(); ok; e, ok = turn.Next() {
		got = append(got, e.Text)
	}
	if want := []string{"ab", "cd", "e", "f", "g", "h"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}
