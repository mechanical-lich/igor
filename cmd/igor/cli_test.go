package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/tasks"
)

// command runs igor itself, as a script would, against a scripted model
// server and a home folder of its own.
type command struct {
	t   *testing.T
	dir string

	mu       sync.Mutex
	replies  []string // what the server sends next: a message as JSON, "hang" or "fail"
	asked    chan struct{}
	requests []string
	address  string // of the server
}

func newCommand(t *testing.T) *command {
	c := &command{t: t, dir: t.TempDir(), asked: make(chan struct{}, 100)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.requests = append(c.requests, string(request))
		reply := "fail"
		if len(c.replies) > 0 {
			reply, c.replies = c.replies[0], c.replies[1:]
		}
		c.mu.Unlock()
		c.asked <- struct{}{}
		switch reply {
		case "fail":
			http.Error(w, "no such model", http.StatusBadRequest)
		case "hang":
			<-r.Context().Done()
		default:
			if strings.HasPrefix(reply, "data: ") {
				io.WriteString(w, reply)
				return
			}
			io.WriteString(w, `{"choices": [{"message": `+reply+`}]}`)
		}
	}))
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	c.address = server.URL
	config, _ := json.Marshal(map[string]any{"home": "home", "model": map[string]any{"base_url": server.URL, "name": "test"}})
	c.write("igor.json", string(config))
	return c
}

func (c *command) path(name string) string { return filepath.Join(c.dir, filepath.FromSlash(name)) }

func (c *command) write(name, text string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(c.path(name)), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(c.path(name), []byte(text), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *command) script(replies ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replies = replies
}

func (c *command) prepare(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(), "IGOR_TEST_MAIN=1")
	return cmd
}

func (c *command) run(input string, args ...string) (stdout, stderr string, code int) {
	c.t.Helper()
	cmd := c.prepare(args...)
	cmd.Stdin = strings.NewReader(input)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			c.t.Fatal(err)
		}
	}
	return out.String(), errs.String(), cmd.ProcessState.ExitCode()
}

func text(s string) string {
	raw, _ := json.Marshal(map[string]any{"role": "assistant", "content": s})
	return string(raw)
}

func toolCall(name, args string) string {
	raw, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
		"id": "1", "type": "function", "function": map[string]any{"name": name, "arguments": args}}}})
	return string(raw)
}

const greetPlugin = `function manifest()
    return {"name": "greet", "description": "Greet.", "params": []}
endfunction
function run(args)
    return "hello"
endfunction
`

func TestPlainChat(t *testing.T) {
	c := newCommand(t)
	c.script(toolCall("write_file", `{"path": "a.txt", "content": "x"}`), toolCall("read_file", `{"path": "missing.txt"}`),
		text("All done"), "fail", text("Second"))
	stdout, stderr, code := c.run("do it\n\nagain\nonce more\n")
	if stdout != "All done\nSecond\n" || code != 0 {
		t.Errorf("exit %d, stdout %q", code, stdout)
	}
	at := 0
	for _, want := range []string{
		"igor: model test at http://", "Session log: ", "New chat ", "Continue it later with: igor -resume",
		"Type a message. Ctrl-C stops the current turn; Ctrl-D quits.\n\n> ",
		"  -> Writing file a.txt\n", "  <- ",
		"  -> Reading missing.txt\n", "  <- FAILED ",
		"\n> \n> ", // the empty line is ignored
		"error: ", "no such model", "\n> ", "\n> \n",
	} {
		i := strings.Index(stderr[at:], want)
		if i < 0 {
			t.Fatalf("stderr lacks %q after byte %d:\n%s", want, at, stderr)
		}
		at += i + len(want)
	}

	// The failed turn is not part of the saved chat.
	stdout, _, _ = c.run("", "-chats")
	row := regexp.MustCompile(`(?m)^([0-9]{8}-[0-9]{6}) +\d{4}-\d\d-\d\d \d\d:\d\d +2  do it$`).FindStringSubmatch(stdout)
	if row == nil || !strings.HasPrefix(stdout, "ID ") || !strings.HasSuffix(stdout, "\nContinue one with: igor -chat <ID>    or the most recent with: igor -resume\n") {
		t.Fatalf("-chats printed:\n%s", stdout)
	}
	for _, args := range [][]string{{"-resume"}, {"-chat", row[1]}} {
		stdout, stderr, code := c.run("", args...)
		if code != 0 || stdout != "" || !strings.Contains(stderr, "Resumed chat "+row[1]+" (2 turns so far): do it\nLast answer: Second\n") {
			t.Errorf("%v: exit %d, stdout %q, stderr:\n%s", args, code, stdout, stderr)
		}
	}
	c.script(text("Third"))
	if stdout, _, _ := c.run("", "-chat", row[1], "-p", "one more"); stdout != "Third\n" {
		t.Errorf("-chat with -p printed %q", stdout)
	}
	if stdout, _, _ := c.run("", "-chats"); !strings.Contains(stdout, "  3  do it") {
		t.Errorf("the -p turn was not added to the chat:\n%s", stdout)
	}
}

func TestOnePromptAndErrors(t *testing.T) {
	c := newCommand(t)
	if stdout, _, code := c.run("", "-chats"); stdout != "No saved chats yet.\n" || code != 0 {
		t.Errorf("-chats: exit %d, %q", code, stdout)
	}
	for _, e := range []struct {
		args []string
		want string
	}{
		{[]string{"-resume"}, "igor: there is no saved chat to resume\n"},
		{[]string{"-chat", "../x"}, `igor: "../x" is not a chat id; ids look like 20261224-093015` + "\n"},
		{[]string{"-chat", "20261224-999999"}, "igor: no saved chat with id 20261224-999999\n"},
		{[]string{"-p", "hi"}, "no such model"},
		{[]string{"-task", "t-20261224-080000-abcd"}, "igor: nothing found with id t-20261224-080000-abcd\n"},
		{[]string{"-cancel", "x"}, `igor: "x" is not a task or schedule id` + "\n"},
	} {
		if stdout, stderr, code := c.run("", e.args...); code != 1 || stdout != "" || !strings.Contains(stderr, e.want) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", e.args, code, stdout, stderr)
		}
	}

	// With -p there is nobody to approve a schedule, even with a yes waiting.
	c.write("home/workspace/plugins/greet.bas", greetPlugin)
	c.script(toolCall("schedule_plugin", `{"plugin": "greet", "every": "12h", "title": "Greet"}`), text("Could not"))
	stdout, stderr, code := c.run("yes\n", "-p", "schedule it")
	if code != 0 || stdout != "Could not\n" || !strings.Contains(stderr, "  <- FAILED error: the schedule was not created") || strings.Contains(stderr, "Approve?") {
		t.Errorf("exit %d, stdout %q, stderr:\n%s", code, stdout, stderr)
	}

	stdout, _, _ = c.run("", "-tools")
	if !strings.Contains(stdout, "greet            plugin    Greet.\n") || !strings.Contains(stdout, "read_file        built-in  ") {
		t.Errorf("-tools printed:\n%s", stdout)
	}
}

func TestTasksAndSchedulesFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	c.write("home/workspace/plugins/greet.bas", greetPlugin)
	schedule := toolCall("schedule_plugin", `{"plugin": "greet", "every": "12h", "title": "Greet"}`)
	c.script(schedule, text("no"), schedule, text("yes"))
	_, stderr, _ := c.run("one\nno\ntwo\nyes\n")
	if n := strings.Count(stderr, "Approve? Type yes to approve, anything else to refuse: "); n != 2 {
		t.Fatalf("asked %d times:\n%s", n, stderr)
	}
	store := tasks.Open(c.path("home/tasks"))
	all := store.Schedules()
	if len(all) != 1 {
		t.Fatalf("%d schedules, want the one approved", len(all))
	}
	id := all[0].ID

	if stdout, _, _ := c.run("", "-tasks"); !strings.Contains(stdout, id) || !strings.Contains(stdout, "every 12h") || !strings.Contains(stdout, "igor-server is NOT running") {
		t.Errorf("-tasks printed:\n%s", stdout)
	}
	if stdout, _, _ := c.run("", "-task", id); !strings.Contains(stdout, "Schedule:  "+id) {
		t.Errorf("-task printed:\n%s", stdout)
	}
	if _, stderr, code := c.run("", "-unpause", id); code != 1 || !strings.Contains(stderr, "nothing to resume") {
		t.Errorf("-unpause on an active schedule: exit %d, %q", code, stderr)
	}

	store.UpdateSchedule(id, func(s *tasks.Schedule) error { s.Paused, s.PausedReason = true, "broken"; return nil })
	c.write("home/workspace/plugins/greet.bas", greetPlugin+"' edited\n")
	stdout, stderr, code := c.run("no\n", "-unpause", id)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "not the version you approved") || !strings.HasSuffix(stderr, "igor: not approved, so the schedule stays as it was\n") {
		t.Errorf("refused: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "  + ' edited\n") || !strings.Contains(stderr, "restore to put back the one you approved before") {
		t.Errorf("the question does not show the change: %s", stderr)
	}
	if stdout, _, _ := c.run("", "-task", id); !strings.Contains(stdout, "  + ' edited\n") {
		t.Errorf("-task does not show the change:\n%s", stdout)
	}
	stdout, stderr, code = c.run("restore\nyes\n", "-unpause", id)
	if raw, _ := os.ReadFile(c.path("home/workspace/plugins/greet.bas")); code != 0 || string(raw) != greetPlugin || !strings.Contains(stdout, "Put back the approved version") || !strings.Contains(stderr, "overwrite  plugins/greet.bas") {
		t.Errorf("restored: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	store.UpdateSchedule(id, func(s *tasks.Schedule) error { s.Paused = true; return nil })
	c.write("home/workspace/plugins/greet.bas", greetPlugin+"' edited\n")
	stdout, _, code = c.run("yes\n", "-unpause", id)
	if code != 0 || !strings.HasPrefix(stdout, "Schedule "+id+" is active. Its next run is at ") || !strings.Contains(stdout, "igor-server is NOT running") {
		t.Errorf("approved: exit %d, stdout %q", code, stdout)
	}
	if stdout, _, code := c.run("", "-cancel", id); code != 0 || stdout != "Removed schedule "+id+" (Greet). It will not run again.\n" {
		t.Errorf("-cancel: exit %d, %q", code, stdout)
	}
}

func TestCtrlCStopsOnlyTheTurn(t *testing.T) {
	c := newCommand(t)
	c.script("hang", text("still here"))
	cmd := c.prepare()
	in, _ := cmd.StdinPipe()
	errPipe, _ := cmd.StderrPipe()
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()

	io.WriteString(in, "wait\n")
	select {
	case <-c.asked:
	case <-time.After(20 * time.Second):
		t.Fatal("the model was never asked")
	}
	cmd.Process.Signal(os.Interrupt)
	scanner := bufio.NewScanner(errPipe)
	stopped := false
	for !stopped && scanner.Scan() {
		stopped = strings.HasSuffix(scanner.Text(), "(stopped)")
	}
	if !stopped {
		t.Fatal("igor did not say it had stopped the turn")
	}
	io.WriteString(in, "hello?\n")
	in.Close()
	io.Copy(io.Discard, errPipe)
	if err := cmd.Wait(); err != nil || out.String() != "still here\n" {
		t.Errorf("after the interrupt: %v, stdout %q", err, out.String())
	}
}

func TestDeleteChatFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	c.script(text("one"), text("two"))
	c.run("", "-p", "keep")
	c.run("", "-p", "drop")
	stdout, _, _ := c.run("", "-chats")
	id := regexp.MustCompile(`(?m)^(\S+) .*  drop$`).FindStringSubmatch(stdout)
	if id == nil {
		t.Fatal(stdout)
	}
	if stdout, _, code := c.run("", "-delete-chat", id[1]); code != 0 || stdout != "Deleted chat "+id[1]+" and 1 session log.\n" {
		t.Errorf("exit %d, %q", code, stdout)
	}
	if stdout, _, _ := c.run("", "-chats"); !strings.Contains(stdout, "keep") || strings.Contains(stdout, "drop") {
		t.Errorf("left:\n%s", stdout)
	}
	if _, stderr, code := c.run("", "-delete-chat", "../notes"); code != 1 || !strings.Contains(stderr, "is not a chat id") {
		t.Errorf("a bad id: exit %d, %q", code, stderr)
	}
}

// With no server running, the user is told what to do rather than spoken of.
func TestServerStateAddressesTheUser(t *testing.T) {
	c := newCommand(t)
	for _, flag := range []string{"-inbox", "-tasks"} {
		if stdout, _, _ := c.run("", flag); !strings.Contains(stdout, "will run until you start it") || strings.Contains(stdout, "the user") {
			t.Errorf("%s printed:\n%s", flag, stdout)
		}
	}
}

// stream is a reply that arrives in pieces, each the JSON of a delta.
func stream(deltas ...string) string {
	var b strings.Builder
	for _, d := range deltas {
		b.WriteString(`data: {"choices":[{"delta":` + d + "}]}\n\n")
	}
	return b.String()
}

func TestThinkingGoesToStandardError(t *testing.T) {
	t.Parallel()
	const done = "data: [DONE]\n\n"
	replies := []string{
		stream(`{"reasoning":"Which file"}`) + `data: {"error":{"message":"bad tool call"}}` + "\n\n",
		stream(`{"reasoning":"They want "}`, `{"reasoning":"a list.\n\nEasy."}`, `{"content":"Let me "}`, `{"content":"look."}`,
			`{"tool_calls":[{"index":0,"id":"1","function":{"name":"list_files","arguments":"{"}}]}`,
			`{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]}`) + done,
		stream(`{"content":"It is "}`, `{"content":"empty."}`) + done,
	}
	for _, args := range [][]string{{"-thinking", "-p", "what is there?"}, {"-thinking", "-plain"}} {
		t.Run(args[1], func(t *testing.T) {
			t.Parallel()
			c := newCommand(t)
			c.script(replies...)
			stdout, stderr, code := c.run("what is there?\n", args...)
			if stdout != "It is empty.\n" || code != 0 {
				t.Errorf("%v: exit %d, stdout %q", args, code, stdout)
			}
			want := "  | Which file\n  (the model server failed, trying again: model reply failed: bad tool call)\n" +
				"  | They want a list.\n  | Easy.\n  Let me look.\n  -> Listing files\n  <- (empty)\n"
			if !strings.Contains(stderr, want) || strings.Contains(stderr, "It is empty") {
				t.Errorf("%v: stderr:\n%s", args, stderr)
			}
			// Thinking is for the user to see, not for the model to read again.
			if last := c.requests[len(c.requests)-1]; strings.Contains(last, "They want") || !strings.Contains(last, "Let me look.") || !strings.Contains(last, `"stream":true`) {
				t.Errorf("%v: the last request was %.300s", args, last)
			}
			saved, _ := filepath.Glob(c.path("home/chats/*.json"))
			if raw, _ := os.ReadFile(saved[0]); strings.Contains(string(raw), "They want") {
				t.Errorf("%v: the thinking was saved", args)
			}
		})
	}

	// Without the flag nothing is streamed, and nothing is said of thinking.
	c := newCommand(t)
	c.script(`{"content": "Hi", "reasoning": "A greeting."}`)
	if stdout, stderr, _ := c.run("", "-p", "hello"); stdout != "Hi\n" || stderr != "" || !strings.Contains(c.requests[0], `"stream":false`) {
		t.Errorf("without -thinking: stdout %q, stderr %q, request %.100s", stdout, stderr, c.requests[0])
	}
}

// Thinking can repeat what a file or web page said, so nothing in it may
// control the terminal.
func TestThinkingCannotControlTheTerminal(t *testing.T) {
	t.Parallel()
	c := newCommand(t)
	c.script(stream(`{"reasoning":"a\u001b[2Jb\rc\nd"}`, `{"content":"Hi"}`) + "data: [DONE]\n\n")
	_, stderr, _ := c.run("", "-thinking", "-p", "hello")
	if want := "  | a␛[2Jb␍c\n  | d\n"; !strings.Contains(stderr, want) || strings.ContainsAny(stderr, "\x1b\r") {
		t.Errorf("printed %q", stderr)
	}
}

func TestProfilesFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	if stdout, _, code := c.run("", "-profiles"); code != 0 || !strings.Contains(stdout, "no profiles") {
		t.Errorf("without any: exit %d, %q", code, stdout)
	}
	raw, _ := os.ReadFile(c.path("igor.json"))
	c.write("igor.json", strings.TrimSuffix(string(raw), "}")+`, "profile": "one", "profiles": {
		"one": {"description": "Everyday."}, "two": {"description": "Stories.", "model": {"name": "muse"}, "write_plugins": false}}}`)
	stdout, _, _ := c.run("", "-profiles")
	if !strings.Contains(stdout, "* one: test at http://") || !strings.Contains(stdout, "  two: muse at http://") || !strings.Contains(stdout, "Stories.\n    May not write plugins.") {
		t.Errorf("-profiles printed:\n%s", stdout)
	}
	for _, args := range [][]string{nil, {"-profile", "two"}} {
		c.script(text("Hi"))
		stdout, stderr, _ := c.run("hello\n", args...)
		profile, model := "one", "test"
		if args != nil {
			profile, model = "two", "muse"
		}
		if stdout != "Hi\n" || !strings.Contains(stderr, "igor: profile "+profile+", model "+model+" at http://") || !strings.Contains(c.requests[len(c.requests)-1], `"model":"`+model+`"`) {
			t.Errorf("%v: %q\n%s", args, stdout, stderr)
		}
	}
	// Changing it in a chat, and for a task that the chat made.
	c.script(text("One"), toolCall("start_background_task", `{"prompt": "x", "title": "Job"}`), text("Two"))
	stdout, stderr, _ := c.run("hi\n/profile\n/profile two\n/profile nope\ngo on\n")
	if stdout != "One\nTwo\n" || !strings.Contains(stderr, "* one: test at ") || !strings.Contains(stderr, "Now using profile two, model muse") || !strings.Contains(stderr, "error: there is no profile \"nope\"") {
		t.Errorf("%q\n%s", stdout, stderr)
	}
	all := tasks.Open(c.path("home/tasks")).Tasks()
	if len(all) != 1 || all[0].Profile.Profile != "two" {
		t.Fatalf("tasks: %+v", all)
	}
	if stdout, stderr, code := c.run("", "-task", all[0].ID, "-set-profile", "one"); code != 0 || !strings.Contains(stdout, "now runs on the profile one (test at") {
		t.Errorf("exit %d, %q, %q", code, stdout, stderr)
	}
	if _, stderr, code := c.run("", "-set-profile", "one"); code != 1 || !strings.Contains(stderr, "needs -task") {
		t.Errorf("without -task: exit %d, %q", code, stderr)
	}
	if _, stderr, code := c.run("", "-profile", "three", "-tasks"); code != 1 || !strings.Contains(stderr, "there are: one, two") {
		t.Errorf("unknown: exit %d, %q", code, stderr)
	}
}

func TestSecretsFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	c.write("home/secrets.json", `{"token": {"description": "Tracker", "value": "s3cr3t-Value", "hosts": ["example.com"]}}`)
	c.write("home/workspace/plugins/issues.bas", strings.Replace(greetPlugin, `return "hello"`, "log_write(\"ran\")\n    return len(secret(\"token\"))", 1))
	use := toolCall("run_plugin", `{"name": "greet"}`)

	// Refused with -p, even with a yes waiting, and told in the inbox.
	c.script(use, text("Could not"))
	stdout, stderr, _ := c.run("yes\n", "-p", "go")
	if stdout != "Could not\n" || !strings.Contains(stderr, "FAILED error: the plugin greet was not run: it uses the secret token") {
		t.Errorf("stdout %q, stderr:\n%s", stdout, stderr)
	}
	if stdout, _, _ := c.run("", "-inbox"); !strings.Contains(stdout, "greet: uses token; a run was refused on ") || !strings.Contains(stdout, "igor -approve greet") {
		t.Errorf("-inbox printed:\n%s", stdout)
	}
	if stdout, _, _ := c.run("", "-plugin-log", "greet"); stdout != "The plugin greet has not logged anything.\n" {
		t.Errorf("-plugin-log printed %q", stdout)
	}

	stdout, stderr, code := c.run("no\n", "-approve", "greet")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "Tracker") || !strings.Contains(stderr, "not approved") {
		t.Errorf("declined: exit %d, stdout %q, stderr:\n%s", code, stdout, stderr)
	}
	stdout, stderr, code = c.run("show\nyes\n", "-approve", "greet")
	if code != 0 || !strings.Contains(stdout, "may now use token") || !strings.Contains(stderr, "All of its code:") {
		t.Errorf("approved: exit %d, stdout %q, stderr:\n%s", code, stdout, stderr)
	}

	c.script(use, text("Done"))
	if _, stderr, _ := c.run("", "-p", "go"); !strings.Contains(stderr, "  <- 12\n") {
		t.Errorf("after approving:\n%s", stderr)
	}
	if stdout, _, _ := c.run("", "-plugin-log", "greet"); !strings.HasSuffix(stdout, "  ran\n") {
		t.Errorf("-plugin-log printed %q", stdout)
	}

	c.write("home/secrets.json", `{"token": {"value": "short"}}`)
	if _, stderr, code := c.run("", "-chats"); code != 1 || !strings.Contains(stderr, "shorter than 8 characters") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}
