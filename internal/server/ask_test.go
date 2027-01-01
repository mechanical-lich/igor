package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mechanical-lich/igor/internal/chat"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const chatToken = "tok-chat-abcdefgh1234"

// room is a service that speaks the protocol of the example in docs/answering-messages.md.
type room struct {
	*httptest.Server
	mu     sync.Mutex
	conn   *websocket.Conn
	beats  int
	opened int
	posts  []string      // "path channel under text", or "path message"
	hold   chan struct{} // if set, answers wait for it to be closed
	status int
	count  int
}

func newRoom(t *testing.T) *room {
	g := &room{status: 200}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ok := req.Header.Get("Authorization") == "Bearer "+chatToken
		if req.URL.Path != "/live" {
			data, _ := io.ReadAll(req.Body)
			var b struct{ Message, Channel, Under, Text string }
			json.Unmarshal(data, &b)
			g.mu.Lock()
			if !ok {
				g.posts = append(g.posts, "WITHOUT TOKEN")
			}
			g.posts = append(g.posts, strings.TrimSpace(strings.Join([]string{req.URL.Path, b.Message + b.Channel, b.Under, b.Text}, " ")))
			status, hold := g.status, g.hold
			g.mu.Unlock()
			if hold != nil {
				<-hold
			}
			w.WriteHeader(status)
			return
		}
		c, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		g.mu.Lock()
		g.opened++
		g.mu.Unlock()
		if !ok {
			c.Close(4004, "bad token")
			return
		}
		c.Write(context.Background(), websocket.MessageText, []byte(`{"op": "hello", "beat_ms": 50}`))
		g.mu.Lock()
		g.conn = c
		g.mu.Unlock()
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				return
			}
			g.mu.Lock()
			g.beats++
			g.mu.Unlock()
		}
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *room) connected() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.conn != nil }

// says has somebody write something, and returns the id of the message. where is a channel,
// or "@" for a direct message, and root the message that it is under, or empty.
func (g *room) says(who, where, root, text string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.count++
	m := map[string]any{"op": "message", "id": fmt.Sprint("m", g.count), "from": "u-" + who, "from_name": strings.ToUpper(who[:1]) + who[1:], "channel": where, "channel_name": "room " + where, "direct": false, "root": root, "text": text}
	if where == "@" {
		m["channel"], m["direct"] = "dm-"+who, true
	}
	data, _ := json.Marshal(m)
	g.conn.Write(context.Background(), websocket.MessageText, data)
	return m["id"].(string)
}

// sent is what was posted, without the reactions.
func (g *room) sent() []string {
	return slices.DeleteFunc(g.all(), func(p string) bool { return strings.HasPrefix(p, "/reactions") })
}

func (g *room) all() []string { g.mu.Lock(); defer g.mu.Unlock(); return slices.Clone(g.posts) }

func (g *room) set(do func()) { g.mu.Lock(); defer g.mu.Unlock(); do() }

// answerer is a model for these tests. do gives the reply to each request.
type answerer struct {
	mu       sync.Mutex
	requests []request
	do       func(ctx context.Context, r request) (llm.Message, error)
}

type request struct {
	system string
	tools  []string
	said   []string // the messages after the instructions, as "role: text"
}

func (r request) last() string { return r.said[len(r.said)-1] }

func (m *answerer) Chat(ctx context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	r := request{system: messages[0].Content}
	for _, t := range tools {
		r.tools = append(r.tools, t.Function.Name)
	}
	for _, one := range messages[1:] {
		r.said = append(r.said, one.Role+": "+one.Content)
	}
	m.mu.Lock()
	m.requests = append(m.requests, r)
	do := m.do
	m.mu.Unlock()
	if do == nil {
		_, text, _ := strings.Cut(r.last(), "]\n")
		return llm.Message{Role: llm.RoleAssistant, Content: "re " + text}, nil
	}
	reply, err := do(ctx, r)
	reply.Role = llm.RoleAssistant
	return reply, err
}

func (m *answerer) all() []request { m.mu.Lock(); defer m.mu.Unlock(); return slices.Clone(m.requests) }

func answeringExample(t *testing.T, name string) string {
	t.Helper()
	page, err := os.ReadFile("../../docs/answering-messages.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(page), "\n`workspace/plugins/"+name+".bas`:\n\n```basic\n")
	code, _, ended := strings.Cut(rest, "```")
	if !found || !ended {
		t.Fatalf("%s is not in the page", name)
	}
	return code
}

// askRig is a server with the thread of the page, connected to a room. more are further
// settings of its rule.
func askRig(t *testing.T, more string, edit func(*config.Config)) (*rig, *room, *answerer) {
	t.Helper()
	return rulesRig(t, `{"do": "ask", "role": "helper", "reply": "reply_chat", "allow": {"senders": ["u-ada", "u-bob"], "places": ["direct", "c1", "c2"]}`+more+`}`, edit)
}

// rulesRig is askRig with other rules.
func rulesRig(t *testing.T, events string, edit func(*config.Config)) (*rig, *room, *answerer) {
	t.Helper()
	g, model := newRoom(t), &answerer{}
	r, _ := threadRig(t, `{"chat": {"plugin": "listen_chat", "args": {"address": "ws`+strings.TrimPrefix(g.URL, "http")+`/live"}, "max_waiting": 4, "max_per_hour": 40, "events": `+events+`}}`, func(cfg *config.Config) {
		cfg.Roles = map[string]config.Role{"helper": {Description: "D", Tools: []string{"*"}, Plugins: []string{"lookup"}},
			"teller": {Description: "D", Tools: []string{"read_file"}}}
		if edit != nil {
			edit(cfg)
		}
	})
	r.newModel = func(config.Config) llm.Client { return model }
	r.token(g, chatToken)
	r.write("plugins/listen_chat.bas", answeringExample(t, "listen_chat"))
	r.write("plugins/reply_chat.bas", strings.Replace(answeringExample(t, "reply_chat"), "https://chat.example.com", g.URL, 1))
	r.write("plugins/lookup.bas", source("lookup", `return "looked up"`))
	r.write("plugins/other.bas", source("other", `return "never"`))
	r.write("plugins/status.bas", source("status", `    let e = args["event"]
    file_append("status.txt", e["sender"] + " " + e["place"] + " " + e["text"] + " " + e["reply"]["channel"] + "\n")`))
	r.write("plugins/slow.bas", source("slow", `    file_append("slow.txt", args["event"]["text"] + "|")
    while not file_exists("go.txt")
        let x = 1
    wend`))
	r.approve("chat")
	return r, g, model
}

func (r *rig) token(g *room, token string) {
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"chat_token": {"value": "`+token+`", "hosts": ["`+strings.TrimPrefix(g.URL, "http://")+`"]}}`), 0o600)
}

func (r *rig) chat() *tasks.ThreadState { return r.store.ThreadState("chat") }

func TestMessagesAreAnswered(t *testing.T) {
	t.Parallel()
	r, g, model := askRig(t, "", nil)
	r.stepUntil("connected", g.connected)

	first := g.says("ada", "c1", "", "are you open?")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 })
	if got := g.all(); !slices.Contains(got, "/reactions "+first) || got[len(got)-1] != "/messages c1 "+first+" re are you open?" {
		t.Errorf("posted %q", got)
	}
	// Under that, somebody else goes on. And something else is said elsewhere.
	second := g.says("bob", "c1", first, "and on Sunday?")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 2 })
	g.says("bob", "@", "", "hello")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 3 })
	g.says("ada", "c2", "", "new here")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 4 })
	got := model.all()
	want := []string{"user: [Message from \"Ada\" (id u-ada), in \"room c1\" (id c1)]\nare you open?", "assistant: re are you open?", "user: [Message from \"Bob\" (id u-bob), in \"room c1\" (id c1)]\nand on Sunday?"}
	if !slices.Equal(got[1].said, want) {
		t.Errorf("the second was asked with %q", got[1].said)
	}
	if len(got[2].said) != 1 || len(got[3].said) != 1 || !strings.Contains(got[2].said[0], "in \"room @\" (id direct)") {
		t.Errorf("the others with %q and %q", got[2].said, got[3].said)
	}
	if strings.Count(got[1].system, "# Answering messages") != 1 || got[1].system != got[0].system || strings.Contains(got[0].system, "Ada") {
		t.Error("the instructions should be the same each time")
	}
	if sent := g.sent(); sent[1] != "/messages c1 "+second+" re and on Sunday?" || !strings.HasPrefix(sent[2], "/messages dm-bob ") {
		t.Errorf("sent %q", sent)
	}

	// Starting over, with a question and without.
	g.says("bob", "@", "", "/new what now?")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 5 })
	g.says("bob", "@", "", "/new")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 6 })
	g.says("bob", "@", "", "again")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 7 })
	if got := model.all(); len(got) != 6 || len(got[4].said) != 1 || !strings.HasSuffix(got[4].said[0], "]\nwhat now?") || len(got[5].said) != 1 {
		t.Errorf("asked %q", got[4:])
	}
	if got := g.sent()[5]; !strings.HasSuffix(got, "This is a new conversation. What would you like to know?") {
		t.Errorf("sent %q", got)
	}
	// After hours of quiet it is a new one too.
	r.pass(13 * time.Hour)
	g.says("bob", "@", "", "good morning")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 8 })
	if got := model.all(); len(got[6].said) != 1 {
		t.Errorf("asked %q", got[6].said)
	}

	// None of what it takes to reply was ever shown to the model, nor is a word of this news.
	for _, q := range model.all() {
		if all := q.system + strings.Join(q.said, ""); strings.Contains(all, "dm-bob") || strings.Contains(all, first) || strings.Contains(all, "under") {
			t.Errorf("the model was told %q", all)
		}
	}
	r.stepUntil("nothing is left", func() bool { return len(r.chat().Outbox) == 0 && len(r.store.Messages()) == 0 })
	if in, _ := r.store.Inbox(tasks.Seen{}); in.News != 0 {
		t.Errorf("inbox:\n%s", in.Text())
	}
	g.mu.Lock()
	if g.beats == 0 {
		t.Error("no heartbeat")
	}
	g.mu.Unlock()
	r.notAnywhere(chatToken)

	// The lists.
	list := r.store.Listing()
	if !strings.Contains(list, "1 accepted, 0 refused, 0 turned away as busy, 0 failed") || !strings.Contains(list, "chat is answered by the model: 0 waiting, 6 conversations held") ||
		!strings.Contains(list, "message (as helper)") || !strings.Contains(list, "chat: message from Bob") || strings.Contains(list, "good morning") {
		t.Errorf("listing:\n%s", list)
	}
	oldest := slices.DeleteFunc(r.store.Tasks(), func(t *tasks.Task) bool { return t.Event.Number != 1 })
	id := oldest[0].ID
	if text := r.details(id); !strings.Contains(text, "From:      u-ada (Ada)") || !strings.Contains(text, `Reply to:  {"channel":"c1","under":"m1"}, through reply_chat`) || !strings.Contains(text, "re are you open?") {
		t.Errorf("details:\n%s", text)
	}
	if text, _ := r.store.DetailsForModel(id); strings.Contains(text, "open?") || strings.Contains(text, "under") || !strings.Contains(text, "is not shown to you") {
		t.Errorf("for a model:\n%s", text)
	}
	// Deleting a conversation leaves nothing of it.
	talks := chat.OpenThread(r.cfg.ConversationDir("chat"), "chat")
	c, _ := talks.Current("helper", "m1")
	if err := r.store.ForgetMessages("chat", "helper", "m1"); err != nil {
		t.Fatal(err)
	}
	if logs, err := talks.Delete(c.ID, r.cfg.LogDir); err != nil || logs != 2 {
		t.Errorf("%d logs, %v", logs, err)
	}
	r.stopThreads()
	r.notAnywhere("Sunday")
}

func TestWhoMayNotAsk(t *testing.T) {
	t.Parallel()
	r, g, model := askRig(t, "", nil)
	r.stepUntil("connected", g.connected)
	for range 12 {
		g.says("eve", "c1", "", "let me in")
	}
	g.says("ada", "c9", "", "wrong place")
	g.says("ada", "c1", "", "")
	g.says("ada", "c1", "", "a real one")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 })
	if got := g.all(); len(got) > 2 || len(model.all()) != 1 {
		t.Errorf("posted %q, asked %v", got, model.all())
	}
	if !r.heard("a message from u-eve in c1 was refused") || strings.Count(strings.Join(r.lines(), "\n"), "was refused") != 10 || !r.heard("it has no text") {
		t.Errorf("said %q", r.lines())
	}
	if in, _ := r.store.Inbox(tasks.Seen{}); !strings.Contains(in.Text(), "13 were refused") {
		t.Errorf("inbox:\n%s", in.Text())
	}
	r.pass(time.Minute)
	r.stepUntil("counted", func() bool {
		return strings.Contains(r.store.Listing(), "1 accepted, 13 refused, 0 turned away as busy, 0 failed, 1 dropped")
	})

	r, g, model = askRig(t, `, "tell_refused": true`, nil)
	r.stepUntil("connected", g.connected)
	id := g.says("eve", "c1", "", "let me in")
	g.says("eve", "c1", "", "let me in!")
	g.says("bob", "c1", "", "hi")
	r.stepUntil("both are told", func() bool { return len(g.sent()) == 2 })
	if got := g.sent(); got[0] != "/messages c1 "+id+" Sorry, I cannot answer messages from you here." && got[1] != "/messages c1 "+id+" Sorry, I cannot answer messages from you here." {
		t.Errorf("sent %q", got)
	}
	if len(model.all()) != 1 {
		t.Error("the model was asked")
	}
}

// blocking has the model wait for each answer until it is let go.
func blocking(model *answerer) (began chan request, let chan struct{}) {
	began, let = make(chan request, 100), make(chan struct{})
	model.do = func(ctx context.Context, r request) (llm.Message, error) {
		began <- r
		select {
		case <-let:
		case <-ctx.Done():
			return llm.Message{}, ctx.Err()
		}
		_, text, _ := strings.Cut(r.last(), "]\n")
		return llm.Message{Content: "re " + text}, nil
	}
	return began, let
}

func TestTheOrderOfMessages(t *testing.T) {
	t.Parallel()
	r, g, model := askRig(t, "", nil)
	began, let := blocking(model)
	r.stepUntil("connected", g.connected)
	g.says("ada", "@", "", "a1")
	r.stepUntil("it is asked", func() bool { return len(began) == 1 })
	g.says("ada", "@", "", "a2")
	g.says("ada", "@", "", "a3")
	g.says("bob", "@", "", "b1")
	g.says("bob", "c1", "", "c1")
	late := g.says("bob", "c2", "", "too many")
	r.stepUntil("busy", func() bool { return len(g.sent()) == 1 })
	if got := g.sent()[0]; !strings.HasPrefix(got, "/messages c2 "+late+" I am busy") || len(model.all()) != 1 {
		t.Errorf("sent %q", got)
	}
	if got := r.store.Listing(); !strings.Contains(got, "4 waiting") || !strings.Contains(got, "1 turned away as busy") {
		t.Errorf("listing:\n%s", got)
	}
	// All are told at once that theirs is accepted, while the model is at work.
	r.stepUntil("accepted", func() bool { return len(g.all()) == 6 })
	close(let)
	r.stepUntil("all are answered", func() bool { return len(g.sent()) == 6 })
	var order []string
	for _, q := range model.all() {
		_, text, _ := strings.Cut(q.last(), "]\n")
		order = append(order, text)
	}
	if got := strings.Join(order, " "); got != "a1 b1 c1 a2 a3" {
		t.Errorf("answered in the order %s", got)
	}
	if last := model.all()[4].said; len(last) != 5 || last[3] != "assistant: re a2" {
		t.Errorf("the last with %q", last)
	}
}

func TestLimitsOfMessages(t *testing.T) {
	t.Parallel()
	r, g, _ := askRig(t, `, "max_per_sender": 2`, nil)
	r.stepUntil("connected", g.connected)
	for n := range 2 {
		g.says("ada", "@", "", "x")
		r.stepUntil("answered", func() bool { return len(g.sent()) == n+1 })
	}
	g.says("ada", "@", "", "x") // told once, and not again
	g.says("ada", "@", "", "x")
	g.says("bob", "@", "", "y")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 4 })
	if got := strings.Join(g.sent(), "|"); strings.Count(got, "as many messages as I can take") != 1 || !strings.Contains(got, "re y") {
		t.Errorf("sent %s", got)
	}
	r.pass(61 * time.Minute)
	g.says("ada", "@", "", "z")
	r.stepUntil("answered again", func() bool { return len(g.sent()) == 5 })
}

func TestMessagesGoFirst(t *testing.T) {
	t.Parallel()
	r, g, model := askRig(t, "", func(cfg *config.Config) { cfg.Tasks.ChatIdleSeconds = 3600 })
	r.stepUntil("connected", g.connected)
	began, let := blocking(model)
	// A prompt has begun, and another waits, as does a message. The first takes a second
	// step, for which it has to wait.
	plain := model.do
	model.mu.Lock()
	model.do = func(ctx context.Context, q request) (llm.Message, error) {
		reply, err := plain(ctx, q)
		if q.last() == "user: long" {
			return call("list_files", map[string]any{}), err
		}
		return reply, err
	}
	model.mu.Unlock()
	long := r.enqueue(promptWork("long"))
	r.stepUntil("it runs", func() bool { return len(began) == 1 })
	<-began
	next := r.enqueue(promptWork("next"))
	r.store.ChatTurn()() // somebody is at the terminal, which holds up prompts only
	g.says("ada", "@", "", "quick")
	r.stepUntil("it is queued", func() bool { return r.store.WaitingMessages("chat") == 1 })
	r.settlePlugins()
	if len(began) != 0 {
		t.Fatal("two at a time")
	}
	let <- struct{}{}
	r.stepUntil("the message is next", func() bool { return len(began) == 1 })
	if q := <-began; !strings.Contains(q.last(), "quick") || r.task(long).Status != tasks.Running || r.task(next).Status != tasks.Queued {
		t.Errorf("asked %q", q.last())
	}
	let <- struct{}{}
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 })
	r.stepUntil("the prompt goes on", func() bool { return len(began) == 1 })
	if q := <-began; !strings.HasPrefix(q.last(), "tool: ") {
		t.Errorf("asked %q", q.last())
	}
	r.pass(2 * time.Hour)
	close(let)
	r.stepUntil("all is done", func() bool { return r.task(next).Status == tasks.Done })
	r.wantStatus(long, tasks.Done)
	if !r.heard("waits while messages are answered") {
		t.Error("not said")
	}
}

func TestMessagesThatFail(t *testing.T) {
	t.Parallel()
	r, g, model := askRig(t, `, "texts": {"failed": "No luck."}`, nil)
	r.stepUntil("connected", g.connected)
	model.do = func(context.Context, request) (llm.Message, error) {
		return llm.Message{}, errors.New("the model server is on fire")
	}
	id := g.says("ada", "@", "", "x")
	r.stepUntil("told", func() bool { return len(g.sent()) == 1 })
	if got := g.sent()[0]; got != "/messages dm-ada "+id+" No luck." {
		t.Errorf("sent %q", got)
	}
	if in, _ := r.store.Inbox(tasks.Seen{}); !strings.Contains(in.Text(), "Messages that could not be answered:") || !strings.Contains(in.Text(), "chat: 1 message, the latest on") || !strings.Contains(in.Text(), "on fire") || in.News != 1 {
		t.Errorf("inbox:\n%s", in.Text())
	}
	// Going on for ever, and saying nothing, are failures as well.
	model.do = func(context.Context, request) (llm.Message, error) { return call("list_files", nil), nil }
	g.says("ada", "@", "", "x")
	r.stepUntil("told", func() bool { return len(g.sent()) == 2 })
	if n := len(model.all()); n != 1+config.AskSteps {
		t.Errorf("%d requests", n)
	}
	model.do = func(context.Context, request) (llm.Message, error) { return say(" "), nil }
	g.says("ada", "@", "", "x")
	r.stepUntil("told", func() bool { return len(g.sent()) == 3 })
	// What failed is not remembered.
	model.do = nil
	g.says("ada", "@", "", "y")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 4 })
	if all := model.all(); len(all[len(all)-1].said) != 1 {
		t.Errorf("asked with %q", all[len(all)-1].said)
	}

	// An answer that cannot be sent is tried once.
	r.stepUntil("nothing is left", func() bool { return len(r.chat().Outbox) == 0 && len(r.store.Messages()) == 0 })
	g.set(func() { g.status = 500 })
	g.says("ada", "@", "", "z")
	r.stepUntil("it is over", func() bool { return len(g.sent()) == 5 && len(r.store.Messages()) == 0 })
	if in, _ := r.store.Inbox(tasks.Seen{}); !strings.Contains(in.Text(), "Answers that could not be sent:") || !strings.Contains(in.Text(), "the chat service answered 500") {
		t.Errorf("inbox:\n%s", in.Text())
	}
}

func TestWhatAMessageCannotDo(t *testing.T) {
	t.Parallel()
	r, g, model := askRig(t, "", func(cfg *config.Config) {
		cfg.Roles["helper"] = config.Role{Description: "D", Tools: []string{"*"}, Plugins: []string{"*"}, WritePlugins: true}
	})
	os.WriteFile(r.cfg.NotesPath(), []byte("- The safe is behind the picture (noted 2026-12-24)\n"), 0o600)
	tries := []llm.Message{
		call("remember", map[string]any{"note": "x"}), call("forget", map[string]any{"text": "safe"}),
		call("schedule_prompt", map[string]any{"prompt": "x", "every": "1h"}), call("start_background_task", map[string]any{"prompt": "x"}),
		call("write_file", map[string]any{"path": "plugins/lookup.bas", "content": "x"}), call("install_plugin", map[string]any{"name": "x"}),
		call("run_plugin", map[string]any{"name": "reply_chat", "args": map[string]any{"stage": "answer", "text": "spam", "reply": map[string]any{"channel": "c9", "under": "m0"}}}),
		call("reply_chat", map[string]any{"stage": "answer"}),
		say("the key is " + chatToken),
	}
	n := 0
	model.do = func(context.Context, request) (llm.Message, error) { n++; return tries[n-1], nil }
	r.stepUntil("connected", g.connected)
	id := g.says("ada", "@", "", "my token is "+chatToken)
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 })
	if got := g.sent()[0]; got != "/messages dm-ada "+id+" the key is [secret chat_token]" {
		t.Errorf("sent %q", got)
	}
	all := model.all()
	if !strings.HasSuffix(all[0].last(), "my token is [secret chat_token]") || strings.Contains(all[0].system, "picture") {
		t.Errorf("the model was told %q", all[0])
	}
	for _, tool := range []string{"remember", "forget", "schedule_plugin", "schedule_prompt", "start_background_task", "whats_new", "install_plugin", "search_plugins", "describe_library", "reply_chat"} {
		if slices.Contains(all[0].tools, tool) {
			t.Errorf("it has %s", tool)
		}
	}
	for i := 1; i < len(all); i++ {
		if !strings.Contains(all[i].last(), "error: ") {
			t.Errorf("try %d was answered with %q", i, all[i].last())
		}
	}
	if notes, _ := os.ReadFile(r.cfg.NotesPath()); string(notes) != "- The safe is behind the picture (noted 2026-12-24)\n" || !strings.Contains(r.read("plugins/lookup.bas"), "looked up") || len(r.store.Tasks()) != 1 {
		t.Error("something was changed")
	}
	r.stopThreads()
	r.notAnywhere(chatToken)
}

func TestTheRoleOfAMessage(t *testing.T) {
	t.Parallel()
	r, g, model := askRig(t, `, "memory": false`, func(cfg *config.Config) {
		cfg.Roles["helper"] = config.Role{Description: "D", Plugins: []string{"lookup"}}
	})
	tries := []llm.Message{call("lookup", nil), call("other", nil), call("read_file", map[string]any{"path": "x"}), say("done"), say("done")}
	n := 0
	model.do = func(context.Context, request) (llm.Message, error) { n++; return tries[n-1], nil }
	r.stepUntil("connected", g.connected)
	g.says("ada", "@", "", "x")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 })
	g.says("ada", "@", "", "y")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 2 })
	all := model.all()
	if !slices.Equal(all[0].tools, []string{"lookup"}) || all[1].last() != "tool: looked up" || !strings.Contains(all[2].last(), "error") || !strings.Contains(all[3].last(), "does not have read_file") {
		t.Errorf("%q", all)
	}
	if _, err := os.Stat(r.cfg.ConversationDir("chat")); len(all[4].said) != 1 || err == nil {
		t.Errorf("it has a memory: %q", all[4].said)
	}
}

func TestAfterAServerThatWasKilledWithMessages(t *testing.T) {
	t.Parallel()
	r, g, model := askRig(t, "", nil)
	r.stepUntil("connected", g.connected)
	began, _ := blocking(model)
	g.says("ada", "@", "", "one")
	r.stepUntil("it is asked", func() bool { return len(began) == 1 })
	g.says("ada", "@", "", "two")
	r.stepUntil("it is queued", func() bool { return r.store.WaitingMessages("chat") == 1 })
	// Killed: what runs is never heard of again. The model of the next server answers.
	running := slices.DeleteFunc(r.store.Tasks(), func(t *tasks.Task) bool { return t.Status != tasks.Running })
	id := running[0].ID
	r.store.Cancel(id)
	r.messages.wait()
	r.stopThreads()
	r.store.UpdateTask(id, func(t *tasks.Task) error {
		t.Status, t.CancelRequested, t.Notification = tasks.Running, false, nil
		return nil
	})
	sent := len(g.sent())
	next := &answerer{}
	r.newModel = func(config.Config) llm.Client { return next }
	r = r.restarted()
	defer func() { r.stopThreads() }()
	r.Recover()
	r.stepUntil("both are told", func() bool { return len(g.sent()) == sent+2 })
	if got := strings.Join(g.sent()[sent:], "|"); !strings.Contains(got, "m1 Sorry, I could not answer that") || !strings.Contains(got, "m2 re two") {
		t.Errorf("sent %q", got)
	}

	// Much later, a message is not answered any more.
	r.stepUntil("connected", func() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.opened == 2 && g.beats > 0 })
	r.store.StopThread("chat")
	r.stepUntil("it is stopped", func() bool { return r.threads.all[0].run == nil && r.threads.all[0].stopped })
	e := tasks.Event{Number: 99, Text: "old", At: r.store.Now(), Message: &tasks.Message{Sender: "u-ada", Place: "direct", Conversation: "x", Reply: json.RawMessage(`{"channel": "q", "under": "r"}`)}}
	old, err := r.store.EnqueueMessage("chat", "helper", "helper", "reply_chat", e)
	if err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.wantStatus(old.ID, tasks.Queued) // as the user has stopped it
	r.pass(61 * time.Minute)
	r.settle()
	if got := r.task(old.ID); got.Status != tasks.Failed || !strings.Contains(got.Error, "had waited for more than 1h") {
		t.Errorf("%+v", got)
	}
	r.approve("chat")
	r.stepUntil("its sender is told", func() bool { return len(g.sent()) == sent+3 })
}

func TestTheReplyPluginHasToBeApproved(t *testing.T) {
	t.Parallel()
	r, g, _ := askRig(t, "", nil)
	r.stepUntil("connected", g.connected)
	r.write("plugins/reply_chat.bas", r.read("plugins/reply_chat.bas")+"\n' changed")
	r.stepUntil("the thread waits", func() bool { return r.thread("chat").Handlers[0].Paused })
	e := tasks.Event{Number: 99, Text: "x", At: r.store.Now(), Message: &tasks.Message{Sender: "u-ada", Place: "direct", Conversation: "x", Reply: json.RawMessage(`{"channel": "q", "under": "r"}`)}}
	r.store.EnqueueMessage("chat", "helper", "helper", "reply_chat", e)
	r.settle()
	if got := g.all(); len(got) != 0 {
		t.Errorf("posted %q", got)
	}
	if questions := r.approve("chat"); len(questions) == 0 || !strings.Contains(questions[0], "+ ' changed") {
		t.Errorf("asked %q", questions)
	}
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 })

	// One that is no reply plugin cannot be approved as one.
	r.write("plugins/reply_chat.bas", source("reply_chat", `return 1`))
	r.stepUntil("the thread waits", func() bool { return r.thread("chat").Handlers[0].Paused })
	th := r.thread("chat")
	if !strings.Contains(th.Handlers[0].PausedReason, "was changed") {
		t.Errorf("%q", th.Handlers[0].PausedReason)
	}
}

func TestAThreadThatStopsForGood(t *testing.T) {
	t.Parallel()
	r, g, _ := askRig(t, "", func(cfg *config.Config) { cfg.Tasks.Notify = "post" })
	r.token(g, "tok-of-yesterday-123")
	r.stepUntil("it stopped", func() bool { return r.thread("chat").Main.Paused })
	r.settle()
	th := r.thread("chat")
	if !strings.Contains(th.Main.PausedReason, "does not accept the token") || th.State.Restarts != 0 || th.State.Life != tasks.NotRunning || g.opened != 1 {
		t.Errorf("%+v, %+v", th.Main, th.State)
	}
	if th.Main.Notification == nil || th.Main.Notification.State != tasks.NotifySent {
		t.Errorf("%+v", th.Main.Notification)
	}
	if in, _ := r.store.Inbox(tasks.Seen{}); !strings.Contains(in.Text(), "its plugin has stopped it") || !strings.Contains(r.store.Listing(), "does not accept the token") {
		t.Errorf("inbox:\n%s", in.Text())
	}
	r.token(g, chatToken)
	if questions := r.approve("chat"); len(questions) != 0 {
		t.Errorf("asked %q", questions)
	}
	r.stepUntil("connected", g.connected)
}

func TestStopThreadCannotBeCaught(t *testing.T) {
	t.Parallel()
	r, _ := threadRig(t, continuousThread("quits", ""), nil)
	r.write("plugins/quits.bas", source("quits", `    let began = timestamp_exact()
    wait(0.05)
    let took = timestamp_exact() - began
    file_write("took.txt", str(took > 0.04 and took < 5))
    try
        stop_thread("enough")
    catch e
        file_write("caught.txt", e)
    end try
    file_write("after.txt", "x")`))
	r.write("plugins/tries.bas", source("tries", `stop_thread("x")`))
	r.approve("feed")
	r.stepUntil("it stopped", func() bool { return r.thread("feed").Main.Paused })
	if r.read("took.txt") != "true" || r.read("caught.txt")+r.read("after.txt") != "" {
		t.Errorf("%q %q %q", r.read("took.txt"), r.read("caught.txt"), r.read("after.txt"))
	}
	id := r.enqueue(pluginWork("tries", `{}`))
	r.settle()
	if got := r.task(id).Error; !strings.Contains(got, "stop_thread can only be used in a plugin that igor-server runs without end") {
		t.Errorf("got %q", got)
	}
}

func TestAThreadWithMessagesTakenOut(t *testing.T) {
	t.Parallel()
	r, g, _ := askRig(t, "", nil)
	r.stepUntil("connected", g.connected)
	g.says("ada", "@", "", "hello there")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 && len(r.store.Messages()) == 0 })
	r.stopThreads()
	folder := r.cfg.ConversationDir("chat")
	if found, _ := filepath.Glob(filepath.Join(folder, "*.json")); len(found) != 1 {
		t.Fatalf("%q", found)
	}
	r.cfg.Threads = nil
	r = r.restarted()
	r.settle()
	if _, err := os.Stat(folder); err == nil {
		t.Error("its conversations are still there")
	}
}

const twoRoles = `[
	{"do": "run", "plugin": "status", "allow": {"senders": ["u-ada"], "places": ["c9"]}},
	{"do": "ask", "role": "helper", "reply": "reply_chat", "allow": {"senders": ["*"], "places": ["c1"]}, "max_per_sender": 3},
	{"do": "ask", "role": "teller", "reply": "reply_chat", "allow": {"senders": ["u-ada"], "places": ["c1", "direct"]}%s}]`

// rolesOf is which of the two roles each request was made in.
func rolesOf(model *answerer) string {
	var out []string
	for _, q := range model.all() {
		role := "helper"
		if slices.Equal(q.tools, []string{"read_file"}) {
			role = "teller"
		}
		out = append(out, role)
	}
	return strings.Join(out, " ")
}

func TestTheFirstRuleThatMatches(t *testing.T) {
	t.Parallel()
	r, g, model := rulesRig(t, fmt.Sprintf(twoRoles, ""), nil)
	r.stepUntil("connected", g.connected)
	g.says("ada", "c1", "", "both allow this") // the first does
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 })
	g.says("eve", "c1", "", "anyone may here")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 2 })
	g.says("ada", "@", "", "a story")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 3 })
	if got := rolesOf(model); got != "helper helper teller" {
		t.Errorf("asked as %s", got)
	}
	g.says("ada", "c9", "", "!status")
	r.stepUntil("the plugin has run", func() bool { return r.read("status.txt") != "" })
	if got := r.read("status.txt"); got != "u-ada c9 !status c9\n" {
		t.Errorf("the plugin was given %q", got)
	}
	// No rule: nothing at all.
	before := len(g.all())
	g.says("eve", "@", "", "hello?")
	g.says("bob", "c9", "", "!status")
	r.stepUntil("both are refused", func() bool { return r.heard("from u-bob in c9 was refused") })
	r.pass(time.Minute) // after which such counts are written down
	r.stepUntil("they are counted", func() bool { return strings.Contains(r.store.Listing(), "4 accepted, 2 refused") })
	r.settle()
	if len(g.all()) != before || len(model.all()) != 3 || strings.Count(r.read("status.txt"), "\n") != 1 || !r.heard("a message from u-eve in direct was refused, as no rule allows both") {
		t.Errorf("posted %q, said %q", g.all()[before:], r.lines())
	}
	if got := r.store.Listing(); !strings.Contains(got, "chat accepted by rule in the last hour: helper 2, run status 1, teller 1") {
		t.Errorf("listing:\n%s", got)
	}
	// One reply plugin for two rules is approved once.
	if got := r.thread("chat"); len(got.Handlers) != 2 {
		t.Errorf("%+v", got.Handlers)
	}
}

func TestEachRuleHasItsOwnConversations(t *testing.T) {
	t.Parallel()
	// A chain of replies in one channel, which two people are in under two rules.
	r, g, model := rulesRig(t, `[
		{"do": "ask", "role": "teller", "reply": "reply_chat", "allow": {"senders": ["u-ada"], "places": ["c1"]}},
		{"do": "ask", "role": "helper", "reply": "reply_chat", "allow": {"senders": ["*"], "places": ["c1"]}},
		{"do": "ask", "role": "helper", "reply": "reply_chat", "allow": {"senders": ["u-ada"], "places": ["c2"]}}]`, nil)
	r.stepUntil("connected", g.connected)
	root := g.says("ada", "c1", "", "one")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 })
	g.says("bob", "c1", root, "two")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 2 })
	g.says("ada", "c2", root, "three") // the same key and role, by another rule
	r.stepUntil("answered", func() bool { return len(g.sent()) == 3 })
	g.says("ada", "c1", root, "four")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 4 })
	var turns []int
	for _, q := range model.all() {
		turns = append(turns, len(q.said))
	}
	if !slices.Equal(turns, []int{1, 1, 1, 3}) || rolesOf(model) != "teller helper helper teller" {
		t.Errorf("%v messages, as %s", turns, rolesOf(model))
	}
}

func TestMoreRulesAreNotMoreRoom(t *testing.T) {
	t.Parallel()
	r, g, model := rulesRig(t, fmt.Sprintf(twoRoles, `, "max_per_sender": 1, "tell_refused": true`), func(cfg *config.Config) { cfg.Threads[0].MaxPerHour = 6 })
	began, let := blocking(model)
	r.stepUntil("connected", g.connected)
	g.says("ada", "c1", "", "running")
	r.stepUntil("it is asked", func() bool { return len(began) == 1 })
	// Four may wait in all, by whichever rule.
	g.says("bob", "c1", "", "w1")
	g.says("bob", "c1", "", "w2")
	g.says("eve", "c1", "", "w3")
	g.says("ada", "@", "", "w4")
	g.says("eve", "c1", "", "too many")
	r.stepUntil("busy", func() bool { return len(g.sent()) == 1 })
	if got := g.sent()[0]; !strings.Contains(got, "I am busy") {
		t.Errorf("sent %q", got)
	}
	// That were six in this hour, for the plugin as well.
	g.says("ada", "c9", "", "!status")
	g.says("bob", "c1", "", "one more")
	r.stepUntil("told", func() bool { return len(g.sent()) == 2 })
	if got := g.sent()[1]; !strings.Contains(got, "as many messages as I can take") || len(r.store.Tasks()) != 5 {
		t.Errorf("sent %q, %d tasks", got, len(r.store.Tasks()))
	}
	close(let)
	r.stepUntil("all are answered", func() bool { return len(g.sent()) == 7 })
	// An hour later. Each rule counts for itself how much one person sends.
	r.pass(61 * time.Minute)
	g.says("ada", "@", "", "x")
	g.says("ada", "@", "", "y")
	g.says("ada", "c1", "", "z")
	r.stepUntil("two are answered and one is not", func() bool { return len(g.sent()) == 10 })
	if got := strings.Join(g.sent()[7:], "|"); strings.Count(got, "as many messages") != 1 || !strings.Contains(got, "re z") {
		t.Errorf("sent %s", got)
	}
	// Any rule can say that those whom none allows are told.
	g.says("eve", "@", "", "hello?")
	r.stepUntil("she is told", func() bool { return len(g.sent()) == 11 })
	if got := g.sent()[10]; !strings.Contains(got, "cannot answer messages from you here") {
		t.Errorf("sent %q", got)
	}
}

// A message does not wait for an event that another rule is at work on.
func TestAMixedListWithASlowPlugin(t *testing.T) {
	t.Parallel()
	r, g, _ := rulesRig(t, `[
		{"do": "ask", "role": "helper", "reply": "reply_chat", "allow": {"senders": ["*"], "places": ["direct"]}},
		{"do": "run", "plugin": "slow"}]`, nil)
	r.stepUntil("connected", g.connected)
	g.says("eve", "c1", "", "anything")
	r.stepUntil("it runs", func() bool { return r.read("slow.txt") != "" })
	g.says("eve", "c2", "", "more")
	g.says("eve", "@", "", "hello")
	r.stepUntil("answered", func() bool { return len(g.sent()) == 1 })
	if r.read("slow.txt") != "anything|" {
		t.Errorf("%q", r.read("slow.txt"))
	}
	r.write("go.txt", "x")
	r.stepUntil("the other one too", func() bool { return r.read("slow.txt") == "anything|more|" && len(r.chat().Pending) == 0 })
}
