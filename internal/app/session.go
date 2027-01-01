package app

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/chat"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/sessionlog"
	"github.com/mechanical-lich/igor/internal/shelf"
)

// EventKind says what an Event is about.
type EventKind int

const (
	ToolCall    EventKind = iota // igor is about to run the tool Name with the arguments in Text
	ToolResult                   // the tool Name returned Text; Failed says whether it went wrong
	Trimmed                      // the conversation was shortened to fit; Text says what was cut
	Retrying                     // the model server failed and is to be tried again after Wait, as Text says in words
	SaveFailed                   // the turn worked but the chat could not be saved; see Err
	Answer                       // the turn is over and Text is igor's answer
	TurnFailed                   // the turn is over without an answer; see Err
	StepStarted                  // igor is about to ask the model what to do; Step is the number
	Said                         // Text is what the model wrote alongside the tool calls that follow

	// The rest come only after App.SetStreaming, from a server that streams.
	// They show a reply that is not complete. The Said or Answer that follows
	// has the whole text, and after a Retrying or TurnFailed they count for
	// nothing.
	Thinking  // the model added Text to its thinking
	Writing   // the model added Text to its answer, or to what it says with a tool call
	Preparing // the model is writing a tool call, and Label is what is known of it
)

// Event is one thing that happened during a turn.
type Event struct {
	Kind   EventKind
	Name   string
	Text   string
	Label  string // for a ToolCall, what it does in words; see StepNames
	Step   int
	Failed bool
	Err    error
	Wait   time.Duration
}

// ErrBusy means a chat is in the middle of a turn.
var ErrBusy = errors.New("igor is still working on the last message")

// ErrNoChats means there is no saved chat to continue.
var ErrNoChats = errors.New("there is no saved chat to resume")

// closeWait is how long Close waits for a cancelled turn to end. Tools check
// for cancellation as they run, so it is only reached if one is stuck.
var closeWait = 5 * time.Second

// Session is one chat that is open. Its methods may be called from any
// goroutine, but it runs one turn at a time.
type Session struct {
	app     *App
	bench   *workbench
	agent   *agent.Agent
	chat    *chat.Chat
	resumed bool
	context atomic.Int64
	emit    func(Event) // where the turn in progress reports to
	names   StepNames
	calling llm.FunctionCall // the tool call that is running
	note    string
	cleared string // the server the user agreed to send this chat to
	picked  bool   // the profile was chosen for this chat, and not by its role
	coming  comingCall

	mu     sync.Mutex
	cfg    config.Config // with the chat's profile
	busy   bool
	turn   *Turn
	closed bool
	// unsaved is set when the conversation holds something its file does not.
	unsaved bool
	log     *sessionlog.Log
}

// NewChat starts a chat. It is saved after its first turn.
func (a *App) NewChat() (*Session, error) {
	c := a.chats.New(a.cfg.Model.Name)
	c.Role = a.role
	return a.open(c, false)
}

// OpenChat continues the saved chat with this id.
func (a *App) OpenChat(id string) (*Session, error) {
	c, err := a.chats.Load(id)
	if err != nil {
		return nil, err
	}
	return a.open(c, true)
}

// OpenLatest continues the chat that was used last, or returns ErrNoChats.
func (a *App) OpenLatest() (*Session, error) {
	c, err := a.chats.Latest()
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, ErrNoChats
	}
	return a.open(c, true)
}

func roleName(saved string) string {
	if saved == "" {
		return config.DefaultRole
	}
	return saved
}

func (a *App) open(c *chat.Chat, resumed bool) (*Session, error) {
	s := &Session{app: a, chat: c, resumed: resumed, picked: a.asked}
	role := c.Role
	if a.roleAsked {
		role = a.role
	}
	cfg, err := a.chatConfig(role, "")
	if err != nil {
		if resumed && !a.roleAsked {
			// Not in the default role instead, which may be allowed much more.
			return nil, fmt.Errorf("the chat %s cannot be opened in its role: %w. Put the role back, or carry on in another with: igor -chat %s -role <name>", c.ID, err, c.ID)
		}
		return nil, err
	}
	if resumed {
		if was, err := a.cfg.FindRole(c.Role); err != nil || was.Name != cfg.Role {
			s.note = "This chat was in the role " + roleName(c.Role) + " and is now in " + cfg.Role + ". " + afterRoleChange(roleName(c.Role))
		}
	}
	// A profile that is not the usual one of the role it was used in was chosen. If that
	// role is gone, so is what was usual.
	if was, err := a.cfg.FindRole(c.Role); err == nil && c.Profile != "" && c.Profile != a.usualProfile(was) {
		s.picked = true
	}
	// A chat goes on with the profile it used last, but not if that was only the usual
	// one of a role that it is no longer in.
	if c.Profile != "" && c.Profile != cfg.Profile && !a.asked && (s.picked || roleName(c.Role) == cfg.Role) {
		if own, err := cfg.UseProfile(c.Profile); err == nil {
			cfg = own
			if config.ServerKey(cfg.Model.BaseURL) != config.ServerKey(a.cfg.Model.BaseURL) {
				s.addNote("This chat goes on with the profile it used last, which is on another server than your usual one.")
			}
		} else {
			s.addNote("The profile this chat used last, " + c.Profile + ", is no longer in the config.")
		}
	}
	if err := s.equip(cfg); err != nil {
		return nil, err
	}
	if resumed {
		s.agent.Restore(c.Messages)
		s.names.Replay(c.Messages)
	}
	s.context.Store(int64(s.agent.ContextUse()))
	a.roleAsked = false
	return s, nil
}

func (s *Session) addNote(text string) { s.note = strings.TrimSpace(s.note + " " + text) }

// equip gives the chat a new agent, with the model and settings of cfg. The
// conversation has to be put back afterwards.
func (s *Session) equip(cfg config.Config) error {
	a := s.app
	bench, err := a.openWorkbench(cfg)
	if err != nil {
		return err
	}
	report := func(e Event) {
		s.context.Store(int64(s.agent.ContextUse()))
		s.emit(e)
	}
	observer := agent.Observer{
		Step: func(number int) {
			s.coming = comingCall{}
			report(Event{Kind: StepStarted, Step: number})
		},
		Said: func(text string) { report(Event{Kind: Said, Text: text}) },
		ToolCall: func(name, args string) {
			s.calling = llm.FunctionCall{Name: name, Arguments: args}
			report(Event{Kind: ToolCall, Name: name, Text: args, Label: s.names.Name(name, args)})
		},
		ToolResult: func(name, result string, failed bool) {
			s.names.Finished(name, s.calling.Arguments, result, failed)
			report(Event{Kind: ToolResult, Name: name, Text: result, Failed: failed})
		},
		Trimmed: func(summary string) { report(Event{Kind: Trimmed, Text: summary}) },
		Retrying: func(_ int, wait time.Duration, notice string) {
			s.coming = comingCall{}
			report(Event{Kind: Retrying, Text: notice, Wait: wait})
		},
	}
	if a.streaming {
		observer.Delta = s.delta
	}
	s.bench = bench
	s.agent = agent.New(a.newModel(cfg), bench.plugins, cfg.Limits, observer)
	s.agent.SetWritePlugins(cfg.WritePlugins)
	s.agent.SetPluginMode(cfg.PluginMode)
	s.agent.SetContextTokens(cfg.Model.ContextTokens)
	s.agent.UseTasks(a.taskOptions(cfg))
	s.agent.UseShelf(shelf.Open(cfg, a.tasks), a.taskOptions(cfg))
	// Last, because the instructions say the notes are at the end.
	s.agent.UseNotes(a.notes)
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	return nil
}

// comingCall is a tool call that the model is still writing.
type comingCall struct {
	index int
	args  string
	label string
}

// delta reports a piece of a reply. The arguments of a tool call can be a whole
// plugin, so they are not passed on, only what they say about the call.
func (s *Session) delta(d llm.Delta) {
	switch d.Kind {
	case llm.DeltaThinking:
		s.emit(Event{Kind: Thinking, Text: d.Text})
	case llm.DeltaContent:
		s.emit(Event{Kind: Writing, Text: d.Text})
	case llm.DeltaToolCall:
		if d.Index != s.coming.index {
			s.coming = comingCall{index: d.Index}
		}
		s.coming.args += d.Text
		// An argument is complete only after a quote or a bracket, so other
		// pieces cannot change the label.
		if s.coming.label != "" && !strings.ContainsAny(d.Text, `"]}`) {
			return
		}
		if label := s.names.Preparing(d.Name, s.coming.args); label != s.coming.label {
			s.coming.label = label
			s.emit(Event{Kind: Preparing, Label: label})
		}
	}
}

// ID is the chat's id.
func (s *Session) ID() string { return s.chat.ID }

// Resumed reports whether this is an earlier chat being continued.
func (s *Session) Resumed() bool { return s.resumed }

// Saved returns the chat as it was last saved. A turn changes it, so do not call
// it, or look at what it returned, while one is running.
func (s *Session) Saved() *chat.Chat { return s.chat }

// ContextUse estimates how many tokens of the model's context window the chat
// takes up.
func (s *Session) ContextUse() int { return int(s.context.Load()) }

// StartLog creates the session log, if logging is on, and returns its path. The
// first turn does this by itself, so that looking through old chats does not
// leave an empty log behind for each.
func (s *Session) StartLog() (path string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := &s.cfg
	if cfg.LogDir == "" {
		return "", nil
	}
	if s.log != nil {
		return s.log.Path(), nil
	}
	log, err := sessionlog.Create(cfg.LogDir)
	if err != nil {
		return "", err
	}
	log.Record("session", map[string]any{
		"model": cfg.Model.Name, "base_url": cfg.Model.BaseURL, "workspace": cfg.Workspace,
		"chat": s.chat.ID, "resumed": s.resumed, "plugin_mode": cfg.PluginMode, "profile": cfg.Profile, "role": cfg.Role,
	})
	s.log = log
	s.agent.SetRecorder(log)
	return log.Path(), nil
}

func (s *Session) begin() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("this chat has been closed")
	}
	if s.busy {
		return ErrBusy
	}
	s.busy = true
	return nil
}

func (s *Session) end() {
	s.mu.Lock()
	s.busy = false
	s.mu.Unlock()
}

// Send runs one turn and returns the answer. progress is called for each thing
// that happens on the way, in order and on this goroutine; the answer or the
// error is returned and not reported there. The chat is saved after a turn that
// worked. One that failed or was cancelled is forgotten.
func (s *Session) Send(ctx context.Context, text string, progress func(Event)) (string, error) {
	if err := s.begin(); err != nil {
		return "", err
	}
	defer s.end()
	return s.send(ctx, text, progress)
}

func (s *Session) send(ctx context.Context, text string, progress func(Event)) (string, error) {
	if _, err := s.StartLog(); err != nil {
		return "", err
	}
	cfg := s.Config()
	if err := s.clear(ctx, cfg); err != nil {
		return "", fmt.Errorf("your message was not sent, as this chat would go to another server: %w. To carry on where it was, choose another profile", err)
	}
	// From here on it has been there, even if no answer comes back.
	s.chat.Server = cfg.Model.Server()
	if s.app.cfg.Tasks.ChatIdleSeconds > 0 {
		// Lets igor-server see that the model is wanted here.
		defer s.app.tasks.ChatTurn()()
	}
	s.emit = progress
	s.names.NewTurn()
	before := s.agent.Messages()
	answer, err := s.agent.Send(ctx, text)
	s.context.Store(int64(s.agent.ContextUse()))
	if err != nil {
		// Some failures, such as reaching the step limit, leave the work done
		// so far in the conversation.
		if !same(before, s.agent.Messages()) {
			s.mu.Lock()
			s.unsaved = true
			s.mu.Unlock()
		}
		return "", err
	}
	s.mu.Lock()
	s.unsaved = true
	s.mu.Unlock()
	if err := s.save(); err != nil {
		progress(Event{Kind: SaveFailed, Err: err})
	}
	return answer, nil
}

// same reports whether the agent put its conversation back as it was.
func same(a, b []llm.Message) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// Save writes the chat to disk if it holds anything that is not there yet. It
// is only needed after a turn that failed, before leaving the chat.
func (s *Session) Save() error {
	if err := s.begin(); err != nil {
		return err
	}
	defer s.end()
	return s.save()
}

func (s *Session) save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.unsaved || s.closed {
		return nil
	}
	s.chat.Profile, s.chat.Model, s.chat.Role = s.cfg.Profile, s.cfg.Model.Name, s.cfg.Role
	if s.chat.Role == config.DefaultRole {
		s.chat.Role = ""
	}
	if err := s.app.chats.Save(s.chat, s.agent.Messages()); err != nil {
		return err
	}
	s.unsaved = false
	return nil
}

// Close stops the turn in progress, if there is one, and releases the chat. It
// does not save. Nothing is written to the chat afterwards.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	turn, busy := s.turn, s.busy
	s.mu.Unlock()
	if busy && turn != nil {
		turn.Stop()
		select {
		case <-turn.Done():
		case <-time.After(closeWait):
			s.mu.Lock()
			s.closed = true
			s.mu.Unlock()
			return errors.New("the last tool igor was running did not stop when asked")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.log != nil {
		s.log.Close()
	}
	return s.bench.sandbox.Close()
}

// Turn is a turn running in the background.
type Turn struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu     sync.Mutex
	more   *sync.Cond
	events []Event
	ended  bool
}

// Start runs one turn on a goroutine of its own. The last event is always an
// Answer or a TurnFailed.
func (s *Session) Start(text string) (*Turn, error) {
	if err := s.begin(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &Turn{cancel: cancel, done: make(chan struct{})}
	t.more = sync.NewCond(&t.mu)
	s.mu.Lock()
	s.turn = t
	s.mu.Unlock()

	go func() {
		defer cancel()
		last := s.guarded(ctx, text, t.add)
		// Free before the last event is out, so that whoever receives it can
		// start the next turn or close the chat.
		s.end()
		close(t.done)
		t.finish(last)
	}()
	return t, nil
}

// guarded runs a turn and returns its last event. A panic becomes a failed turn:
// on a goroutine it would end the program with no chance for the front end to
// put the terminal right.
func (s *Session) guarded(ctx context.Context, text string, progress func(Event)) (last Event) {
	before := s.agent.Messages()
	defer func() {
		if p := recover(); p != nil {
			s.agent.Restore(before)
			s.mu.Lock()
			if s.log != nil {
				s.log.Record("error", map[string]any{"error": fmt.Sprintf("panic: %v", p), "stack": string(debug.Stack())})
			}
			s.mu.Unlock()
			last = Event{Kind: TurnFailed, Err: fmt.Errorf("igor crashed during this turn: %v", p)}
		}
	}()
	answer, err := s.send(ctx, text, progress)
	if err != nil {
		return Event{Kind: TurnFailed, Err: err}
	}
	return Event{Kind: Answer, Text: answer}
}

// Stop cancels the turn. Its events end shortly afterwards with a TurnFailed
// holding context.Canceled, unless it had just finished.
func (t *Turn) Stop() { t.cancel() }

// Done is closed when the turn no longer touches the chat.
func (t *Turn) Done() <-chan struct{} { return t.done }

func (t *Turn) add(e Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// A reply arrives in thousands of pieces. Those that nobody has collected
	// yet become one.
	if last := len(t.events) - 1; last >= 0 && t.events[last].Kind == e.Kind && (e.Kind == Thinking || e.Kind == Writing) {
		t.events[last].Text += e.Text
		return
	}
	t.events = append(t.events, e)
	t.more.Signal()
}

func (t *Turn) finish(last Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, last)
	t.ended = true
	t.more.Broadcast()
}

// Next waits for the next event. It returns false once all have been handed out.
// The turn never waits for its events to be read, so a front end that goes away
// does not leave it stuck.
func (t *Turn) Next() (Event, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for len(t.events) == 0 {
		if t.ended {
			return Event{}, false
		}
		t.more.Wait()
	}
	e := t.events[0]
	t.events = t.events[1:]
	return e, true
}
