package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/mechanical-lich/igor/internal/app"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// scriptedModel answers from a list of replies and errors. "hang" waits until
// the turn is stopped.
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
	case string:
		if step == "hang" {
			<-ctx.Done()
			return llm.Message{}, ctx.Err()
		}
		return llm.Message{Role: llm.RoleAssistant, Content: step}, nil
	}
	reply := step.(llm.Message)
	reply.Role = llm.RoleAssistant
	return reply, nil
}

func call(name string, args map[string]any) llm.Message {
	raw, _ := json.Marshal(args)
	return llm.Message{ToolCalls: []llm.ToolCall{{ID: "1", Type: "function", Function: llm.FunctionCall{Name: name, Arguments: string(raw)}}}}
}

// remark has the model say something alongside its tool calls.
func remark(text string, m llm.Message) llm.Message {
	m.Content = text
	return m
}

// screen drives the model as Bubble Tea would: messages one at a time, commands
// on goroutines of their own.
type screen struct {
	t     *testing.T
	home  string
	app   *app.App
	m     *model
	msgs  chan tea.Msg
	tasks sync.WaitGroup // commands that have not finished
	quit  bool
	store *tasks.Store
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openApp(t *testing.T, settings string, steps ...any) (*app.App, string) {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "igor.json"), `{"home": "home", `+settings+`}`)
	a, err := app.Open(filepath.Join(dir, "igor.json"))
	if err != nil {
		t.Fatal(err)
	}
	a.SetModel(&scriptedModel{steps})
	return a, filepath.Join(dir, "home")
}

// start opens the interface on a new chat. prepare may fill the home folder
// first.
func start(t *testing.T, prepare func(s *screen), steps ...any) *screen {
	t.Helper()
	return startWith(t, plainSettings, prepare, steps...)
}

const plainSettings = `"model": {"name": "test-model"}`

func startWith(t *testing.T, settings string, prepare func(s *screen), steps ...any) *screen {
	t.Helper()
	a, home := openApp(t, settings, steps...)
	s := &screen{t: t, home: home, app: a, msgs: make(chan tea.Msg, 1000), store: tasks.Open(filepath.Join(home, "tasks"))}
	if prepare != nil {
		prepare(s)
	}
	approver := &approver{questions: make(chan question)}
	a.SetApprover(approver)
	a.SetStreaming(true)
	session, err := a.NewChat()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.m = newModel(ctx, a, session, approver)
	t.Cleanup(func() {
		cancel()
		s.m.shutDown(io.Discard)
		close(approver.questions)
		s.tasks.Wait() // or one could write to the folder while it is deleted
	})
	s.resize(80, 24)
	s.run(s.m.Init())
	s.until("the first reading of the files", func() bool { return s.m.latest > 0 })
	return s
}

func (s *screen) run(cmd tea.Cmd) {
	if cmd != nil {
		s.tasks.Go(func() { s.msgs <- cmd() })
	}
}

func (s *screen) handle(msg tea.Msg) {
	switch msg := msg.(type) {
	case tea.BatchMsg:
		for _, cmd := range msg {
			s.run(cmd)
		}
	case tea.QuitMsg:
		s.quit = true
	default:
		s.run(s.m.update(msg))
	}
}

func (s *screen) until(what string, done func() bool) {
	s.t.Helper()
	deadline := time.After(10 * time.Second)
	for !done() {
		select {
		case msg := <-s.msgs:
			s.handle(msg)
		case <-deadline:
			s.t.Fatalf("waited too long for %s. The screen:\n%s", what, s.text())
		}
	}
}

func (s *screen) shows(text string) {
	s.t.Helper()
	s.until(fmt.Sprintf("%q", text), func() bool { return strings.Contains(s.text(), text) })
}

func (s *screen) lacks(text string) {
	s.t.Helper()
	if strings.Contains(s.text(), text) {
		s.t.Errorf("the screen should not show %q:\n%s", text, s.text())
	}
}

// text is the screen as a user without colour sees it. It also checks what must
// hold of every screen: it fits the window exactly.
func (s *screen) text() string {
	s.t.Helper()
	lines, _ := s.m.draw()
	if len(lines) != s.m.height {
		s.t.Fatalf("drew %d lines in a window of %d", len(lines), s.m.height)
	}
	for i, line := range lines {
		if w := ansi.StringWidth(line); w != s.m.width {
			s.t.Fatalf("line %d is %d cells wide in a window of %d: %q", i, w, s.m.width, line)
		}
		lines[i] = strings.TrimRight(ansi.Strip(line), " ")
	}
	return strings.Join(lines, "\n")
}

func (s *screen) resize(w, h int) { s.handle(tea.WindowSizeMsg{Width: w, Height: h}) }

func (s *screen) press(keys ...string) {
	s.t.Helper()
	special := map[string]tea.KeyPressMsg{
		"enter": {Code: tea.KeyEnter}, "esc": {Code: tea.KeyEscape}, "tab": {Code: tea.KeyTab},
		"shift+tab": {Code: tea.KeyTab, Mod: tea.ModShift}, "backspace": {Code: tea.KeyBackspace},
		"up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown}, "pgup": {Code: tea.KeyPgUp}, "pgdown": {Code: tea.KeyPgDown},
		"f1": {Code: tea.KeyF1},
	}
	for _, k := range keys {
		msg, ok := special[k]
		if c, isCtrl := strings.CutPrefix(k, "ctrl+"); isCtrl {
			msg, ok = tea.KeyPressMsg{Code: rune(c[0]), Mod: tea.ModCtrl}, true
		}
		if !ok {
			msg = tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
		}
		if got := msg.String(); got != k {
			s.t.Fatalf("the test's key %q is %q to the program", k, got)
		}
		s.handle(msg)
	}
}

func (s *screen) write(text string) {
	for _, r := range text {
		s.handle(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func (s *screen) open(v view) {
	s.t.Helper()
	for s.m.view != v {
		s.press("tab")
	}
}

func (s *screen) idle() {
	s.t.Helper()
	s.until("the turn to end", func() bool { return s.m.turn == nil })
}

func (s *screen) saveChat(id, title string, minutesAgo int, messages ...llm.Message) {
	if messages == nil {
		messages = []llm.Message{{Role: llm.RoleSystem}, {Role: llm.RoleUser, Content: title}, {Role: llm.RoleAssistant, Content: "ok"}}
	}
	raw, _ := json.Marshal(map[string]any{"id": id, "title": title, "updated": time.Now().Add(-time.Duration(minutesAgo) * time.Minute), "messages": messages})
	write(s.t, filepath.Join(s.home, "chats", id+".json"), string(raw))
	write(s.t, filepath.Join(s.home, "logs", "session-"+id+".jsonl"), `{"event":"session","chat":"`+id+`"}`+"\n")
}

func (s *screen) files(dir string) []string {
	entries, _ := os.ReadDir(filepath.Join(s.home, dir))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// inOrder checks that the texts are on the screen, each after the one before.
func (s *screen) inOrder(texts ...string) {
	s.t.Helper()
	screen, at := s.text(), 0
	for _, text := range texts {
		i := strings.Index(screen[at:], text)
		if i < 0 {
			s.t.Fatalf("%q is missing or out of place:\n%s", text, screen)
		}
		at += i + len(text)
	}
}

func TestSendingAMessage(t *testing.T) {
	t.Parallel()
	s := start(t, nil,
		call("write_file", map[string]any{"path": "a.txt", "content": "buy\nmilk"}),
		&llm.StatusError{Code: 500},
		call("read_file", map[string]any{"path": "b.txt"}),
		"# Done\n\nIt is **ready**.")
	s.shows("This is a new chat.")
	s.write("hello")
	s.press("ctrl+j")
	s.write("there")
	s.press("enter")
	s.shows("waiting for the model")
	s.shows("busy")
	s.press("enter") // nothing typed, so nothing happens
	s.write("next")
	s.press("enter")
	s.shows("still working on your last message")
	s.idle()
	s.inOrder("> hello", "there", "-> Writing file a.txt", "<- wrote", "trying again", "-> Reading b.txt", "<- FAILED", "Done", "It is ready.", "> next")
	if got := len(s.files("chats")); got != 1 {
		t.Errorf("%d chats saved", got)
	}

	// The steps can be opened, one or all.
	s.lacks("     milk")
	s.press("ctrl+o", "up", "enter")
	s.shows("     milk")
	s.inOrder("-> Writing file a.txt", "tool: write_file", "content:", "buy", "path: a.txt", "<-", "wrote")
	s.press("enter")
	s.lacks("     milk")
	s.press("a", "esc")
	s.press("pgup", "pgup")
	s.shows("     milk")
	s.shows("more lines below")

	// Earlier messages come back with Up, and what was being typed with Down.
	s.press("up")
	if got := s.m.input.Value(); got != "hello\nthere" {
		t.Errorf("Up gave %q", got)
	}
	s.press("down")
	if got := s.m.input.Value(); got != "next" {
		t.Errorf("Down gave %q", got)
	}
}

func TestStoppingATurnAndQuitting(t *testing.T) {
	t.Parallel()
	s := start(t, nil, "hang", "fine", errors.New("no route to host"))
	s.write("one")
	s.press("enter", "esc")
	s.shows("Stopped. igor will not remember this message.")
	s.idle()
	s.write("two")
	s.press("enter")
	s.shows("fine")
	s.write("three")
	s.press("enter")
	s.shows("Error: no route to host")

	s.press("ctrl+c")
	s.shows("Press Ctrl-C again to quit.")
	s.press("x", "ctrl+c") // another key in between starts over
	if s.quit {
		t.Error("quit too easily")
	}
	s.press("ctrl+d")
	if s.quit {
		t.Error("Ctrl-D quit with something typed")
	}
	s.press("ctrl+c")
	s.press("ctrl+c")
	s.until("igor to quit", func() bool { return s.quit })
}

// The whole program, with a turn in progress when it is told to quit.
func TestQuittingDuringATurn(t *testing.T) {
	t.Parallel()
	a, home := openApp(t, plainSettings, "first answer", "hang")
	session, err := a.NewChat()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Send(context.Background(), "one", func(app.Event) {}); err != nil {
		t.Fatal(err)
	}
	in, typing := io.Pipe()
	go func() {
		io.WriteString(typing, "zebra\r")
		time.Sleep(200 * time.Millisecond)
		io.WriteString(typing, "\x04")
	}()
	var screen, after bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- run(a, func() (*app.Session, error) { return session, nil }, "igor.json", false, &after,
			tea.WithInput(in), tea.WithOutput(&screen), tea.WithWindowSize(80, 24), tea.WithoutSignals())
	}()
	select {
	case err = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the program did not end")
	}
	if err != nil || after.String() != "Continue this chat with: igor -chat "+session.ID()+"\n" {
		t.Errorf("ended with %v and said %q", err, after.String())
	}
	if !strings.Contains(screen.String(), "\x1b[?1049l") {
		t.Error("the terminal was left on the other screen")
	}
	saved, _ := os.ReadFile(filepath.Join(home, "chats", session.ID()+".json"))
	if !strings.Contains(string(saved), "first answer") || strings.Contains(string(saved), "zebra") {
		t.Error("the chat was not saved as it stood before the turn")
	}
	if _, err := session.Start("three"); err == nil {
		t.Error("the chat is still open")
	}
}

func TestBrowsingOpeningAndDeletingChats(t *testing.T) {
	t.Parallel()
	const old, older = "20261220-100000", "20261219-100000"
	s := start(t, func(s *screen) {
		s.saveChat(old, "Sales figures", 5)
		s.saveChat(older, "Login diagram", 50)
	}, "hang", "answer")
	s.open(viewChats)
	s.inOrder("> + New chat", "Sales figures", "1 turn", "Login diagram")
	first := s.m.session
	s.press("ctrl+x") // nothing to delete there
	if s.m.dialog != nil {
		t.Error("offered to delete the New chat entry")
	}
	s.press("enter")
	if s.m.session == first || s.m.view != viewChat {
		t.Error("the New chat entry did not start one")
	}
	s.shows("Ctrl-N new chat")
	s.open(viewChats)
	s.write("login")
	s.lacks("Sales figures")
	s.press("enter")
	s.shows("Continuing chat " + older)
	s.shows("> Login diagram")

	// Leaving in the middle of a turn asks first, and stops it.
	s.write("wait")
	s.press("enter", "ctrl+n")
	s.shows("Stop igor and start a new chat?")
	s.press("n")
	if s.m.session.ID() != older || s.m.turn == nil {
		t.Fatal("saying no should leave everything as it was")
	}
	s.press("ctrl+n", "y")
	s.shows("This is a new chat.")
	s.lacks("wait")
	if raw, _ := os.ReadFile(filepath.Join(s.home, "chats", older+".json")); strings.Contains(string(raw), "wait") {
		t.Error("the stopped turn was saved")
	}

	// Deleting takes the chat and its own log only, and only after a yes.
	s.open(viewChats)
	s.press("up", "ctrl+x")
	s.shows("Delete this chat?")
	s.shows("session logs")
	s.press("esc")
	if len(s.files("chats")) != 2 {
		t.Fatal("deleted without a yes")
	}
	s.press("ctrl+x", "y")
	s.shows("Deleted the chat and 1 session log.")
	s.until("the list to change", func() bool { return len(s.m.overview.Chats) == 1 })
	s.lacks("Sales figures")
	if !slices.Equal(s.files("chats"), []string{older + ".json"}) || slices.Contains(s.files("logs"), "session-"+old+".jsonl") ||
		!slices.Contains(s.files("logs"), "session-"+older+".jsonl") {
		t.Errorf("left %q and %q", s.files("chats"), s.files("logs"))
	}

	// Deleting the chat that is open starts a new one in its place.
	s.press("enter")
	s.shows("Continuing chat " + older)
	s.open(viewChats)
	s.press("ctrl+x", "y")
	s.until("the list to change", func() bool { return len(s.m.overview.Chats) == 0 })
	if s.m.session.ID() == older || s.m.view != viewChats {
		t.Error("the deleted chat is still open")
	}
	s.press("esc")
	s.write("again")
	s.press("enter")
	s.shows("answer")
	if files := s.files("chats"); len(files) != 1 || files[0] == older+".json" {
		t.Errorf("chats after deleting the open one: %q", files)
	}
}

const greet = `function manifest()
    return {"name": "greet", "description": "Greet.", "params": []}
endfunction
function run(args)
    return "hello"
endfunction
`

func TestApprovingASchedule(t *testing.T) {
	t.Parallel()
	schedule := call("schedule_plugin", map[string]any{"plugin": "greet", "every": "12h", "title": "Greet", "args": map[string]any{"who": strings.Repeat("everyone ", 100)}})
	plugin := func(s *screen) { write(t, filepath.Join(s.home, "workspace", "plugins", "greet.bas"), greet) }
	s := start(t, plugin, schedule, "a", schedule, "b", schedule, "c", schedule, "hang", schedule)
	ask := func() {
		t.Helper()
		s.idle()
		s.write("go")
		s.press("enter")
		s.shows("Approve this schedule?")
		s.shows("plugins/greet.bas")
	}
	made := func() int { return len(s.store.Schedules()) }

	for _, refusal := range [][]string{{"esc"}, {"enter"}, {"y", "e", "p", "enter"}} {
		ask()
		s.press(refusal...)
		s.shows("the schedule was not created")
		if s.m.dialog != nil || made() != 0 {
			t.Fatalf("%q did not refuse", refusal)
		}
		s.idle()
		s.press("ctrl+n") // a clean transcript for the next check
	}

	// A yes counts only once the whole question has been on the screen.
	ask()
	s.shows("Page Down shows them")
	s.write("yes")
	s.press("enter")
	s.shows("There is more to read first.")
	if made() != 0 {
		t.Fatal("approved unread")
	}
	s.press("pgdown", "pgdown", "pgdown", "pgdown")
	s.shows("after this chat ends")
	s.press("enter")
	s.until("the schedule", func() bool { return made() == 1 })

	// Stopping the turn takes its question away.
	s.press("esc")
	s.idle()
	ask()
	s.press("ctrl+c")
	s.idle()
	if s.m.dialog != nil || made() != 1 {
		t.Error("the question outlived its turn")
	}
}

func TestTasksAndLiveRefresh(t *testing.T) {
	t.Parallel()
	var job, failed *tasks.Task
	s := start(t, func(s *screen) {
		failed, _ = s.store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: "Check logs", Prompt: "x"}, "")
		s.store.UpdateTask(failed.ID, func(t *tasks.Task) error {
			t.Status, t.Finished, t.Error, t.Log = tasks.Failed, s.store.Now(), "disk full\x1b[2J", "/logs/one.jsonl"
			return nil
		})
		time.Sleep(2 * time.Millisecond)
		job, _ = s.store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: "Write report", Prompt: "x"}, "")
	})
	s.shows("While you were away: 1 schedule or task has news.")
	s.open(viewTasks)
	s.shows("1 of 2")
	s.inOrder("until you start it", "> queued", "Write report", "failed", "Check logs")
	s.press("down", "enter")
	s.inOrder("Status:    failed", "/logs/one.jsonl", "disk full␛[2J")
	s.press("x")
	s.shows("already finished")
	s.press("esc", "up", "enter")
	s.shows("Status:    queued")

	// Another program changes the file.
	s.store.UpdateTask(job.ID, func(t *tasks.Task) error { t.Status = tasks.Running; return nil })
	s.shows("Status:    running")
	s.press("x")
	s.shows("Cancel this task?")
	s.press("y")
	s.shows("Asked the server to stop")
	s.shows("asked to stop")
	s.press("esc")
	s.shows("> stopping")
}

// igor-server can have a prompt and a plugin in progress together, and leave a
// third task waiting for the first.
func TestTwoTasksRunningAndOneHeldBack(t *testing.T) {
	t.Parallel()
	s := start(t, func(s *screen) {
		for _, c := range []struct {
			title  string
			kind   tasks.Kind
			status tasks.Status
			held   string
		}{
			{"Improve report", tasks.KindPrompt, tasks.Running, ""},
			{"Fetch prices", tasks.KindPlugin, tasks.Running, ""},
			{"Sales report", tasks.KindPlugin, tasks.Queued, "its plugin was being changed by task t-1"},
		} {
			job, err := s.store.Enqueue(tasks.Work{Kind: c.kind, Title: c.title, Plugin: "p", Prompt: "x"}, "")
			if err != nil {
				t.Fatal(err)
			}
			s.store.UpdateTask(job.ID, func(t *tasks.Task) error { t.Status, t.Held = c.status, c.held; return nil })
			time.Sleep(2 * time.Millisecond)
		}
	})
	s.open(viewTasks)
	s.inOrder("> held back", "Sales report", "running", "Fetch prices", "running", "Improve report")
	s.press("enter")
	s.shows("Held back: its plugin was being changed by task t-1")
}

func TestChoosingAProfile(t *testing.T) {
	t.Parallel()
	var sch *tasks.Schedule
	s := startWith(t, `"profile": "one", "model": {"base_url": "http://near:1"}, "profiles": {
		"one": {"model": {"name": "m1"}, "description": "Everyday."}, "two": {"model": {"name": "m2"}},
		"zfar": {"model": {"name": "m3", "base_url": "https://far.example"}}}`, func(s *screen) {
		cfg := s.app.Config()
		sch, _ = s.store.AddSchedule(tasks.Work{Kind: tasks.KindPrompt, Title: "Haiku", Prompt: "x", Profile: cfg.Target()}, tasks.Timing{Every: "1h"}, version(""), 5)
	}, "first", "second")
	s.shows("one: m1")
	s.write("hello")
	s.press("enter")
	s.shows("first")
	s.idle()

	s.press("ctrl+p")
	s.inOrder("Which model should this chat use?", "> one (now)", "m1 at http://near:1", "Everyday.", "two", "zfar", "asks first")
	s.press("esc")
	if s.m.dialog != nil || s.m.session.Config().Profile != "one" {
		t.Error("Esc should change nothing")
	}
	s.press("ctrl+p", "down", "enter")
	s.shows("Now using profile two")
	s.shows("two: m2")

	s.press("ctrl+p", "down", "enter")
	s.shows("Send this to another server?")
	s.shows("far.example")
	s.press("esc")
	s.shows("the profile was not changed")
	s.shows("two: m2")
	s.press("ctrl+p", "down", "enter")
	s.shows("Send this to another server?")
	s.press("pgdown", "pgdown")
	s.write("yes")
	s.press("enter")
	s.shows("zfar: m3")

	s.open(viewSchedules)
	s.shows("asks the model, profile one")
	s.press("p")
	s.inOrder("Which model should this schedule use?", "> one (now)")
	s.press("down", "enter")
	s.shows("now runs on the profile two")
	s.shows("asks the model, profile two")
	if got, _ := s.store.Schedule(sch.ID); got.Profile.Profile != "two" {
		t.Errorf("saved %+v", got.Profile)
	}
}

func TestChoosingARole(t *testing.T) {
	t.Parallel()
	s := startWith(t, `"roles": {"reader": {"description": "Only reads.", "tools": ["read_file"]}}`, func(s *screen) {
		s.store.AddSchedule(tasks.Work{Kind: tasks.KindPrompt, Title: "Haiku", Prompt: "x", InRole: "reader"}, tasks.Timing{Every: "1h"}, version(""), 5)
	}, "first")
	s.shows("Ctrl-G role")
	s.press("ctrl+g")
	s.inOrder("In which role should this chat go on?", "> igor (now)", "reader", "Only reads.")
	s.press("down", "enter")
	s.shows("Now in the role reader")
	s.shows(" reader, ") // in the bottom line
	if s.m.session.Role() != "reader" {
		t.Error(s.m.session.Role())
	}
	s.open(viewSchedules)
	s.shows("asks the model in the role reader")
}

func TestThereAreNoRolesToChoose(t *testing.T) {
	t.Parallel()
	s := start(t, nil, "first")
	s.press("ctrl+g")
	s.shows("There are no roles in the config")
}

func TestSchedulesView(t *testing.T) {
	t.Parallel()
	var id string
	s := start(t, func(s *screen) {
		write(t, filepath.Join(s.home, "workspace", "plugins", "greet.bas"), greet)
		work := tasks.Work{Kind: tasks.KindPlugin, Title: "Greet", Plugin: "greet"}
		sch, _ := s.store.AddSchedule(work, tasks.Timing{Every: "12h"}, version("not this version"), 5)
		id = sch.ID
		s.store.UpdateSchedule(id, func(sch *tasks.Schedule) error {
			sch.Paused, sch.PausedReason, sch.Runs, sch.FailedRuns, sch.LastStatus = true, "the plugin changed", 4, 1, tasks.Failed
			return nil
		})
	})
	paused := func() bool { sch, _ := s.store.Schedule(id); return sch.Paused }
	s.shows("schedule is paused.")
	s.open(viewSchedules)
	s.inOrder("> Greet", "every 12h", "PAUSED", "4 runs, 1 failed, last", "Paused: the plugin changed")

	s.press("r")
	s.shows("not the version you approved before")
	s.press("esc")
	s.shows("did not approve")
	if !paused() {
		t.Error("resumed without approval")
	}
	s.press("r")
	s.shows("Approve this schedule?")
	s.press("pgdown", "pgdown", "pgdown")
	s.write("yes")
	s.press("enter")
	s.shows("is active")
	if paused() {
		t.Error("still paused")
	}
	s.shows("next ")

	s.press("x")
	s.shows("Remove this schedule?")
	s.press("n")
	if len(s.store.Schedules()) != 1 {
		t.Error("removed without a yes")
	}
	s.press("x", "y")
	s.shows("Nothing is scheduled.")
}

// changedSchedule prepares a schedule whose plugin was changed after it was
// approved, by the prompt task given.
func changedSchedule(s *screen, id *string, more string) {
	file := filepath.Join(s.home, "workspace", "plugins", "greet.bas")
	write(s.t, file, greet)
	approved := plugin.Version{Scripts: []plugin.Script{{Path: "plugins/greet.bas", Text: greet}}}
	approved.Fingerprint = plugin.FingerprintOf(approved.Scripts)
	sch, err := s.store.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Title: "Greet", Plugin: "greet"}, tasks.Timing{Every: "12h"}, approved, 5)
	if err != nil {
		s.t.Fatal(err)
	}
	*id = sch.ID
	s.store.UpdateSchedule(sch.ID, func(sch *tasks.Schedule) error {
		sch.Paused, sch.PausedReason, sch.Changes = true, "the plugin changed", []tasks.Change{{Path: "plugins/greet.bas", How: tasks.Changed}}
		return nil
	})
	write(s.t, file, strings.Replace(greet, `"hello"`, `"goodbye"`, 1)+more)
}

func TestThreeAnswersAboutAChangedPlugin(t *testing.T) {
	t.Parallel()
	var id string
	s := start(t, func(s *screen) { changedSchedule(s, &id, strings.Repeat("' more\x1b[2J\n", 60)) })
	file := func() string {
		raw, _ := os.ReadFile(filepath.Join(s.home, "workspace", "plugins", "greet.bas"))
		return string(raw)
	}
	paused := func() bool { sch, _ := s.store.Schedule(id); return sch.Paused }
	changed := file()

	// Looking decides nothing.
	s.open(viewSchedules)
	s.shows("Enter shows what is different.")
	s.press("enter")
	s.press("pgdown")
	s.shows("+     return \"goodbye\"")
	s.press("esc")

	// Refusing leaves everything as it was.
	s.press("r")
	s.shows("Approve the new version?")
	s.press("esc")
	s.shows("did not approve")
	if !paused() || file() != changed {
		t.Fatal("refusing changed something")
	}

	// So does choosing to restore and then not.
	s.press("r")
	s.shows("Approve the new version?")
	s.write("restore")
	s.press("enter")
	s.shows("Overwrite these files?")
	s.shows("overwrite  plugins/greet.bas")
	s.press("esc")
	s.shows("nothing was overwritten")
	if !paused() || file() != changed {
		t.Fatal("saying no to overwriting changed something")
	}

	// A yes needs the question to have been read, control characters and all.
	s.press("r")
	s.shows("Approve the new version?")
	s.write("yes")
	s.press("enter")
	s.shows("There is more to read first.")
	s.press("pgdown", "pgdown", "pgdown")
	s.shows("␛[2J")
	s.press("pgdown", "pgdown", "pgdown", "pgdown", "pgdown", "pgdown", "enter")
	s.shows("is active")
	if paused() || file() != changed {
		t.Error("the new version was not approved")
	}

	// And restoring puts the approved one back, which is now this one.
	s.store.UpdateSchedule(id, func(sch *tasks.Schedule) error { sch.Paused = true; return nil })
	write(t, filepath.Join(s.home, "workspace", "plugins", "greet.bas"), greet)
	s.press("r")
	s.shows("Approve the new version?")
	s.write("restore")
	s.press("enter")
	s.shows("Overwrite these files?")
	s.press("pgdown", "pgdown", "pgdown")
	s.write("yes")
	s.press("enter")
	s.shows("Put back the approved version")
	if paused() || file() != changed {
		t.Error("the approved version was not put back")
	}
}

func TestInboxAndNotes(t *testing.T) {
	t.Parallel()
	finish := func(s *screen, title string) {
		job, _ := s.store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: title, Prompt: "x"}, "")
		s.store.UpdateTask(job.ID, func(t *tasks.Task) error { t.Status, t.Finished = tasks.Done, s.store.Now(); return nil })
	}
	s := start(t, func(s *screen) {
		finish(s, "First job")
		write(t, filepath.Join(s.home, "notes.md"), "- likes tea\n- likes tea and cake\n")
	})
	s.shows("1 new")
	s.lacks("First job")
	if !s.store.Seen().At.IsZero() {
		t.Error("marked as seen before it was shown")
	}
	s.open(viewInbox)
	s.shows("First job")
	s.lacks("1 new")
	if s.store.Seen().At.IsZero() {
		t.Error("not marked as seen")
	}
	// What arrives while the inbox is open is new until a key is pressed.
	time.Sleep(2 * time.Millisecond)
	finish(s, "Second job")
	s.shows("Second job")
	s.shows("1 new")
	s.press("down")
	s.lacks("1 new")
	s.shows("First job")

	s.open(viewNotes)
	s.inOrder("> likes tea", "likes tea and cake")
	s.press("x")
	s.shows("Delete this note?")
	s.press("y")
	s.shows("Deleted the note.")
	s.until("the note to go", func() bool { return len(s.m.overview.Notes) == 1 })
	if s.m.overview.Notes[0] != "likes tea and cake" {
		t.Errorf("left %q", s.m.overview.Notes)
	}
}

func TestEveryViewAtEverySize(t *testing.T) {
	t.Parallel()
	nasty := "wide 漢字 and 👩‍👩‍👧 " + strings.Repeat("long", 60) + "\t\x1b[31m"
	s := start(t, func(s *screen) {
		s.saveChat("20261220-100000", nasty, 5, llm.Message{Role: llm.RoleSystem}, llm.Message{Role: llm.RoleUser, Content: nasty},
			remark(nasty, call("read_file", map[string]any{"path": nasty})), llm.Message{Role: llm.RoleTool, ToolCallID: "1", Content: nasty},
			llm.Message{Role: llm.RoleAssistant, Content: "- " + nasty + "\n```\n" + nasty + "\n```\n# " + nasty})
		s.store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: nasty, Prompt: nasty}, "")
		s.store.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Title: nasty, Plugin: "greet"}, tasks.Timing{Every: "12h"}, version(""), 5)
		write(t, filepath.Join(s.home, "notes.md"), "- "+nasty+"\n")
	})
	s.run(s.m.openChat("20261220-100000"))
	s.m.items = append(s.m.items, &item{kind: itemThinking, text: nasty})
	s.press("ctrl+r", "ctrl+o", "a")
	check := func() {
		t.Helper()
		for _, size := range [][2]int{{80, 24}, {72, 12}, {71, 13}, {40, 12}, {39, 12}, {1, 1}, {200, 60}, {80, 24}} {
			s.resize(size[0], size[1])
			s.text() // which checks the layout
		}
	}
	for range viewCount {
		check()
		s.press("enter") // the details, where there are any
		check()
		s.press("x") // and a dialog
		check()
		s.press("esc", "f1")
		check()
		s.press("esc", "tab")
	}
}

func TestHelp(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.resize(80, 14)
	s.press("?")
	s.shows("Everywhere")
	s.lacks("resume a schedule")
	s.press("pgdown", "down", "down", "down", "down")
	s.shows("resume a schedule")
	s.press("d")
	s.lacks("resume a schedule")
	s.write("why")
	s.press("?") // part of the message now
	if got := s.m.input.Value(); got != "why?" || s.m.help {
		t.Errorf("typed %q, help open: %v", got, s.m.help)
	}
}

func TestCleanNeutralisesControlCharacters(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"a\x1b[2J\x1b[31mb":        "a␛[2J␛[31mb",
		"\x1b]8;;http://x\x07y":    "␛]8;;http://x␇y",
		"never ends \x1b]0;secret": "never ends ␛]0;secret",
		"over\rwritten\r\nnext":    "over␍written\nnext",
		"c1 \u009b31m, \x9b":       "c1 \ufffd31m, \ufffd",
		"bidi \u202egnp.exe":       "bidi \ufffdgnp.exe",
		"tab\tdel\x7f\x00":         "tab    del␡␀",
		"plain é 漢 ✓":              "plain é 漢 ✓",
	} {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
	// Nothing drawn from an answer holds an escape that igor did not put there.
	for _, line := range markdown("**\x1b[8mhid** `\x1b[2J` &#27;[2J", 80) {
		if plain := ansi.Strip(line); plain != "␛[8mhid `␛[2J` &#27;[2J" {
			t.Errorf("drew %q", plain)
		}
	}
}

func TestMarkdownLeavesNothingOut(t *testing.T) {
	t.Parallel()
	got := ansi.Strip(strings.Join(markdown("## Title\nuse List<int> <!-- note --> and 2**3**4\n* **a** **b** c\n10. ten\n```\n  x = 1\n```\n\n", 60), "\n"))
	want := "Title\nuse List<int> <!-- note --> and 2**3**4\n* a b c\n10. ten\n```\n  x = 1\n```"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestApprovingARecurringPrompt(t *testing.T) {
	t.Parallel()
	ask := call("schedule_prompt", map[string]any{"prompt": strings.Repeat("Write a haiku. ", 60) + "\nThe last line.", "every": "15m", "title": "Haiku"})
	s := start(t, nil, ask, "refused", ask, "made")
	made := func() int { return len(s.store.Schedules()) }
	for _, yes := range []bool{false, true} {
		s.write("go")
		s.press("enter")
		s.shows("Approve this schedule?")
		s.shows("give the model a prompt")
		s.shows("lets it use igor's tools")
		if !yes {
			s.press("esc")
			s.idle()
			continue
		}
		s.write("yes")
		s.press("enter")
		s.shows("There is more to read first.")
		s.press("pgdown", "pgdown", "pgdown", "pgdown")
		s.shows("The last line.")
		if made() != 0 {
			t.Fatal("made without a yes")
		}
		s.press("enter")
		s.until("the schedule", func() bool { return made() == 1 })
		s.idle()
	}
	s.open(viewSchedules)
	s.shows("> Haiku")
	s.inOrder("> Haiku", "every 15m · asks the model · next")
}

func TestOutputInTheInboxAndSchedulesViews(t *testing.T) {
	t.Parallel()
	const poem = "Snow on the cedar\nthe quiet\x1b[2J branch\nlifts up"
	s := start(t, func(s *screen) {
		for _, work := range []tasks.Work{
			{Kind: tasks.KindPrompt, Title: "Haiku", Prompt: "Write a haiku"},
			{Kind: tasks.KindPlugin, Title: "Announce", Plugin: "greet"},
		} {
			sch, _ := s.store.AddSchedule(work, tasks.Timing{Every: "1h"}, version(""), 5)
			run, _ := s.store.Enqueue(work, sch.ID)
			text := poem
			if work.Kind == tasks.KindPlugin {
				text = strings.Repeat("Hello world!\n", 9) + "Goodbye"
			}
			s.store.UpdateTask(run.ID, func(t *tasks.Task) error {
				t.Status, t.Finished, t.Result = tasks.Done, s.store.Now(), text
				return nil
			})
			s.store.UpdateSchedule(sch.ID, func(sch *tasks.Schedule) error {
				sch.Runs, sch.LastRun, sch.LastStatus, sch.LastTaskID = 1, s.store.Now(), tasks.Done, run.ID
				sch.KeepOutput(run.ID, s.store.Now(), text)
				return nil
			})
			time.Sleep(2 * time.Millisecond)
		}
		broken, _ := s.store.AddSchedule(tasks.Work{Kind: tasks.KindPrompt, Title: "Broken", Prompt: "x"}, tasks.Timing{Every: "1h"}, version(""), 5)
		s.store.UpdateSchedule(broken.ID, func(sch *tasks.Schedule) error { sch.Paused, sch.PausedReason = true, "it failed"; return nil })
	})
	s.open(viewInbox)
	s.resize(140, 40)
	s.inOrder("Schedules that ran:", "> Haiku", "1 run, none failed", "Snow on the cedar", "the quiet␛[2J branch", "Announce", "Hello world!", "there is more", "Paused schedules", "Broken")

	// Enter opens the run itself, with all of its output.
	s.press("down", "enter")
	s.inOrder("Inbox", "Task:      t-", "Status:    done", "Goodbye")
	s.press("esc")
	s.shows("> Announce")
	s.press("x") // there is nothing to delete here
	if s.m.dialog != nil {
		t.Error("x in the inbox asked something")
	}
	s.press("down", "enter")
	s.inOrder("Schedule:  s-", "Paused:    it failed")
	s.press("r")
	s.shows("is active")
	s.press("esc")
	s.until("the resumed schedule to go", func() bool { return !strings.Contains(s.text(), "Broken") })

	s.open(viewSchedules)
	s.inOrder("> Haiku", "asks the model", "Latest output,", "Snow on the cedar", "the quiet␛[2J branch", "Announce")
	s.lacks("Hello world!")
	s.press("down")
	s.inOrder("Haiku", "> Announce", "Latest output,", "Hello world!", "Enter shows it")
	s.lacks("Snow on the cedar")
	s.lacks("Goodbye")
	s.press("enter")
	s.shows("Goodbye")
	for _, size := range [][2]int{{40, 12}, {72, 12}, {39, 12}, {200, 60}} {
		s.resize(size[0], size[1])
		for _, v := range []view{viewInbox, viewSchedules} {
			s.open(v)
			for range 3 {
				s.text() // which checks the layout
				s.press("down")
			}
		}
	}
}

func TestSummariesInTheViews(t *testing.T) {
	t.Parallel()
	s := startWith(t, `"profile": "one", "model": {"base_url": "http://near:1"}, "profiles": {
		"one": {"model": {"name": "m1"}}, "two": {"model": {"name": "m2"}}}`, func(s *screen) {
		cfg := s.app.Config()
		work := tasks.Work{Kind: tasks.KindPlugin, Title: "Disk report", Plugin: "greet", Summarize: "what changed", Profile: cfg.Target()}
		sch, err := s.store.AddSchedule(work, tasks.Timing{Every: "1h"}, version(""), 5)
		if err != nil {
			t.Fatal(err)
		}
		run, _ := s.store.Enqueue(work, sch.ID)
		s.store.UpdateTask(run.ID, func(t *tasks.Task) error {
			t.Collected = &tasks.Collected{At: s.store.Now(), Text: "disk 80%"}
			return nil
		})
	})
	s.open(viewTasks)
	s.shows("> to sum up")
	s.press("enter")
	s.inOrder("Summarize: what changed", "Profile:   one", "waits for the model to summarize it", "What the plugin returned", "disk 80%")
	s.press("esc")
	s.open(viewSchedules)
	s.shows("the model summarizes, profile one")
	s.press("p", "down", "enter")
	s.shows("now runs on the profile two")
	s.shows("the model summarizes, profile two")
}

func TestOneOffsInTheViews(t *testing.T) {
	t.Parallel()
	day := time.Now().AddDate(0, 0, 30)
	due := day.Format("Mon 2006-01-02") + " 09:00"
	ask := call("schedule_prompt", map[string]any{"prompt": "Greet me", "once": day.Format("2006-01-02") + " 09:00", "title": "Greeting"})
	s := start(t, nil, ask, "made")
	s.write("go")
	s.press("enter")
	s.shows("Approve this schedule?")
	s.inOrder("later, once", "once, on "+due)
	s.press("pgdown", "pgdown")
	s.write("yes")
	s.press("enter")
	s.until("the task", func() bool { return s.store.Pending() == 1 })
	s.idle()

	s.open(viewTasks)
	s.shows("> waits for  " + due + "  Greeting")
	s.open(viewSchedules)
	s.inOrder("Schedules       1", "> Greeting", "once, on "+due+" · asks the model")
	s.press("r") // means nothing here
	s.press("enter")
	s.inOrder("Status:    queued", "Runs:      once, on "+due)
	s.press("esc", "x")
	s.shows("Cancel this task?")
	s.press("y")
	s.shows("before it started")
	s.shows("Nothing is scheduled.")
}
