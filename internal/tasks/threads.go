package tasks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/filelock"
)

// A thread in the user's config has a record like that of a schedule, and so has the
// plugin that its rule runs. What applies to a schedule's plugin then applies to theirs:
// which version is approved, what happens when it is changed, how the user is shown that
// and told of it. They are marked with the name of the thread and with their Role, and
// come and go with the config, never through a tool of the model's.
//
// What happens while a thread runs is in a file of its own, ThreadState, as it changes
// with every event. Only igor-server writes that.

// Role is what the record of a schedule is for, if it belongs to a thread. It is empty for
// an ordinary schedule.
type Role string

const (
	// RoleThread is the plugin of the thread itself, which runs until it is stopped.
	RoleThread Role = "thread"
	// RoleHandler is the plugin that gets the events. A run of it is a task like that of
	// a schedule, but it is an event that brings it about and not the time.
	RoleHandler Role = "handler"
	// RoleReply is the plugin that sends the answers to messages. It takes the place of a
	// handler. Its runs are no tasks.
	RoleReply Role = "reply"
)

// InWords says when it runs.
func (s *Schedule) InWords() string {
	switch s.Role {
	case RoleThread:
		return "continuously"
	case RoleHandler:
		return "for each event of the thread " + s.Thread
	case RoleReply:
		return "for each message of the thread " + s.Thread + " that is answered"
	}
	return s.Timing.InWords()
}

// ToResume is the command with which the user sets it going again.
func (s *Schedule) ToResume() string {
	if s.Thread != "" {
		return "igor -start-thread " + s.Thread
	}
	return "igor -unpause " + s.ID
}

// TaskEvent says which event a task is about.
type TaskEvent struct {
	Thread string `json:"thread"`
	Number int64  `json:"number"` // counted by igor, for each thread
}

// -----------------------------------------------------------------------------
// Records
// -----------------------------------------------------------------------------

// Thread is what there is about one thread.
type Thread struct {
	Name string
	// Main is the record of its plugin.
	Main *Schedule
	// Handlers are those of the plugins that its rules run or answer with, each once.
	Handlers []*Schedule
	State    *ThreadState
}

// Threads returns those that have records, by name. That is what the config said when
// igor-server last started or the user last started one.
func (s *Store) Threads() []*Thread {
	var out []*Thread
	for _, th := range s.ThreadRecords() {
		th.State = s.ThreadState(th.Name)
		out = append(out, th)
	}
	slices.SortFunc(out, func(a, b *Thread) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// ThreadRecords is Threads by name and without their State.
func (s *Store) ThreadRecords() map[string]*Thread {
	byName := map[string]*Thread{}
	for _, sch := range s.Schedules() {
		if sch.Thread == "" {
			continue
		}
		th := byName[sch.Thread]
		if th == nil {
			th = &Thread{Name: sch.Thread}
			byName[sch.Thread] = th
		}
		if sch.Role == RoleThread {
			th.Main = sch
		} else {
			th.Handlers = append(th.Handlers, sch)
		}
	}
	maps.DeleteFunc(byName, func(_ string, th *Thread) bool { return th.Main == nil })
	return byName
}

// Thread returns one of them.
func (s *Store) Thread(name string) (*Thread, bool) {
	for _, th := range s.Threads() {
		if th.Name == name {
			return th, true
		}
	}
	return nil, false
}

// Waits returns the first of its records that keeps the thread from running, or nil.
func (th *Thread) Waits() *Schedule {
	if th.Main.Paused {
		return th.Main
	}
	for _, sch := range th.Handlers {
		if sch.Paused {
			return sch
		}
	}
	return nil
}

// Records are all of them, the one of its own plugin first.
func (th *Thread) Records() []*Schedule { return append([]*Schedule{th.Main}, th.Handlers...) }

// HandlerFor returns the record of the plugin that a rule runs or answers with, or nil if it
// has none or there is no record of it.
func (th *Thread) HandlerFor(r *config.EventRule) *Schedule {
	want := handlerOf(th.Name, r)
	if want == nil {
		return nil
	}
	i := slices.IndexFunc(th.Handlers, want.serves)
	if i < 0 {
		// The user may have changed its arguments since this server read the config.
		like := func(sch *Schedule) bool { return sch.Role == want.Role && sch.Plugin == want.Plugin }
		if i = slices.IndexFunc(th.Handlers, like); i < 0 || slices.ContainsFunc(th.Handlers[i+1:], like) {
			return nil
		}
	}
	return th.Handlers[i]
}

// handlerOf is what the record for a rule has to say, or nil if it needs none.
func handlerOf(thread string, r *config.EventRule) *Schedule {
	switch r.Do {
	case config.DoRun:
		return &Schedule{Role: RoleHandler, Work: Work{Kind: KindPlugin, Title: thread + ": " + r.Plugin, Plugin: r.Plugin, Args: r.Args}}
	case config.DoAsk:
		return &Schedule{Role: RoleReply, Work: Work{Kind: KindPlugin, Title: thread + ": " + r.Ask.Reply, Plugin: r.Ask.Reply}}
	}
	return nil
}

// serves reports whether another record is for the same, so that two rules share it.
func (s *Schedule) serves(other *Schedule) bool {
	return s.Role == other.Role && s.Plugin == other.Plugin && s.ArgsText() == other.ArgsText()
}

// HandlersOf is how many records the rules of a thread need, besides its own.
func HandlersOf(th config.Thread) int { return len(handlersOf(th)) }

func handlersOf(th config.Thread) []*Schedule {
	var out []*Schedule
	for i := range th.Rules {
		if want := handlerOf(th.Name, &th.Rules[i]); want != nil && !slices.ContainsFunc(out, want.serves) {
			out = append(out, want)
		}
	}
	return out
}

// notYetApproved is why a new thread does not run.
func notYetApproved(plugin string) string {
	return "its plugin " + plugin + " has not been approved yet"
}

// SyncThread makes the records of a thread fit the config. Those that are new, or name
// another plugin than before, wait for the user to approve that. An approval given
// before stays. It returns the records.
func (s *Store) SyncThread(th config.Thread) (*Thread, error) {
	main := Schedule{Role: RoleThread, Work: Work{Kind: KindPlugin, Title: th.Name, Plugin: th.Plugin, Args: th.Args}}
	if th.Description != "" {
		main.Title = OneLine(th.Name+": "+th.Description, 80)
	}
	wanted := append([]*Schedule{&main}, handlersOf(th)...)

	release, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer release()
	var there []*Schedule
	for _, sch := range s.Schedules() {
		if sch.Thread == th.Name {
			there = append(there, sch)
		}
	}
	// Each keeps the record it has. That is first looked for among those that are just the
	// same, and last among any that is for something else now and has to be approved anew.
	found := make([]*Schedule, len(wanted))
	for _, fits := range []func(want, sch *Schedule) bool{
		func(want, sch *Schedule) bool {
			return (want.Role == RoleThread) == (sch.Role == RoleThread) && want.serves(sch)
		},
		func(want, sch *Schedule) bool { return want.Role == sch.Role && want.Plugin == sch.Plugin },
		func(want, sch *Schedule) bool { return (want.Role == RoleThread) == (sch.Role == RoleThread) },
	} {
		for i, want := range wanted {
			if found[i] != nil {
				continue
			}
			if k := slices.IndexFunc(there, func(sch *Schedule) bool { return fits(want, sch) }); k >= 0 {
				found[i] = there[k]
				there = slices.Delete(there, k, k+1)
			}
		}
	}
	for i, want := range wanted {
		sch := found[i]
		before, _ := json.Marshal(sch)
		if sch == nil {
			sch = &Schedule{ID: s.unusedID("s"), Thread: th.Name, Created: s.now(), Paused: true, PausedAt: s.now(), PausedReason: notYetApproved(want.Plugin)}
		} else if sch.Plugin != want.Plugin || sch.Role != want.Role { // or approved for something else
			sch.Paused, sch.PausedAt, sch.PausedReason = true, s.now(), notYetApproved(want.Plugin)+". Before, the config named "+OneLine(sch.Plugin, 64)
			sch.Fingerprint, sch.Commands, sch.Changes, sch.Accepted, sch.Failures = "", nil, nil, nil, 0
		}
		sch.Role, sch.Kind, sch.Title, sch.Plugin, sch.Args = want.Role, want.Kind, want.Title, want.Plugin, want.Args
		var after bytes.Buffer
		if data, err := json.Marshal(sch); err != nil {
			return nil, err
		} else if after.Write(data); bytes.Equal(before, after.Bytes()) {
			continue
		}
		if err := s.write(sch.ID, sch); err != nil {
			return nil, err
		}
	}
	for _, sch := range there { // a handler that is not wanted any more
		if err := s.drop(sch); err != nil {
			return nil, err
		}
	}
	out, ok := s.Thread(th.Name)
	if !ok {
		return nil, errors.New("its record could not be read back")
	}
	return out, nil
}

// drop deletes the record of a schedule, and cancels its runs that have not started. Call
// it with the store locked.
func (s *Store) drop(sch *Schedule) error {
	path, err := s.path(sch.ID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, t := range s.Tasks() {
		if t.ScheduleID == sch.ID && t.Status == Queued {
			t.Status, t.Finished, t.Error = Cancelled, s.now(), "its thread was taken out of the config"
			if err := s.write(t.ID, t); err != nil {
				return err
			}
		}
	}
	return nil
}

// KeepThreads deletes all that is known of threads with other names than these, and
// returns the names of those. If one comes back, it is new.
func (s *Store) KeepThreads(names []string) (gone []string, err error) {
	var out []*Schedule
	for _, sch := range s.Schedules() {
		if sch.Thread != "" && !slices.Contains(names, sch.Thread) {
			out = append(out, sch)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	release, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer release()
	defer s.dropCopies() // before the release
	for _, sch := range out {
		if err := s.drop(sch); err != nil {
			return gone, err
		}
		if slices.Contains(gone, sch.Thread) {
			continue
		}
		gone = append(gone, sch.Thread)
		if config.ValidThreadName(sch.Thread) {
			if err := os.Remove(s.statePath(sch.Thread)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return gone, err
			}
		}
	}
	return gone, nil
}

// StopThread has a thread not run until the user starts it. igor-server sees that within
// a moment.
func (s *Store) StopThread(name string) (string, error) {
	th, ok := s.Thread(name)
	if !ok {
		return "", fmt.Errorf("%w: there is no thread named %q", ErrNotFound, OneLine(name, 64))
	}
	already := false
	_, err := s.UpdateSchedule(th.Main.ID, func(sch *Schedule) error {
		if already = sch.Stopped; already {
			return nil
		}
		if !sch.Paused {
			sch.Paused, sch.PausedReason, sch.PausedAt = true, "you stopped it", s.now()
		}
		sch.Stopped = true
		return nil
	})
	if err != nil {
		return "", err
	}
	if already {
		return fmt.Sprintf("The thread %s is stopped already. To start it: %s", name, th.Main.ToResume()), nil
	}
	return fmt.Sprintf("Stopped the thread %s. It stays stopped, also when igor-server starts again, until you start it: %s", name, th.Main.ToResume()), nil
}

// -----------------------------------------------------------------------------
// Events
// -----------------------------------------------------------------------------

const (
	// maxPending is how many events of a thread may wait to be dealt with.
	maxPending = 100
	// maxSeen is how many ids of each thread are remembered, the latest used last.
	maxSeen = 5000
	// maxSendFailures is how many of the messages that could not be sent are kept.
	maxSendFailures = 20
)

// Event is one that was accepted and has not been dealt with.
type Event struct {
	Number int64           `json:"number,omitempty"`
	ID     string          `json:"id,omitempty"` // that the plugin gave it
	Text   string          `json:"text"`
	Data   json.RawMessage `json:"data,omitempty"`
	At     time.Time       `json:"at"`
	// Message is there if somebody wrote it, for the model to answer.
	// For a rule that does something else, it is there if the event said who sent it.
	Message *Message `json:"message,omitempty"`
	// Rule is the key of the rule that it goes by, for counting, if there are several.
	Rule string `json:"-"`
	// TaskID is the task that deals with it, if there is one.
	TaskID string `json:"task_id,omitempty"`
	// Notice is set for one of igor's own: that events were dropped.
	Notice bool `json:"notice,omitempty"`
	// Sending is set just before it is sent. If a server finds that when it starts,
	// nobody can say whether it arrived.
	Sending bool `json:"sending,omitempty"`
}

// Arg is the argument in which a plugin gets the event.
func (e *Event) Arg(thread string) map[string]any {
	arg := map[string]any{"text": e.Text, "id": e.ID, "thread": thread, "time": e.At.Format(time.RFC3339)}
	if len(e.Data) > 0 {
		arg["data"] = e.Data
	} else {
		arg["data"] = nil
	}
	if m := e.Message; m != nil { // only then, as most events have none of this
		arg["sender"], arg["sender_name"], arg["place"], arg["place_name"] = m.Sender, m.SenderName, m.Place, m.PlaceName
		arg["conversation"], arg["reply"] = m.Conversation, nil
		if len(m.Reply) > 0 {
			arg["reply"] = m.Reply
		}
	}
	return arg
}

// Life is how far the plugin of a thread is.
type Life string

const (
	NotRunning Life = ""
	IsRunning  Life = "running"
	Restarting Life = "restarting" // it has ended, and is started again at Again
)

// EventCount is what one thread reported in one minute.
type EventCount struct {
	Minute   time.Time `json:"minute"`
	Accepted int       `json:"accepted,omitempty"`
	Dropped  int       `json:"dropped,omitempty"`
	// The rest is about messages for the model; see ask.go.
	Refused int `json:"refused,omitempty"`
	Busy    int `json:"busy,omitempty"`
	Failed  int `json:"failed,omitempty"`
	// Rules is how many were accepted by each rule, if there are several.
	Rules map[string]int `json:"rules,omitempty"`
}

// SendFailure is one event whose text could not be sent.
type SendFailure struct {
	At     time.Time `json:"at"`
	To     string    `json:"to"`
	Plugin string    `json:"plugin,omitempty"` // as in a Notification
	Error  string    `json:"error"`
}

// ThreadState is what happens with a thread, for the user to see and for the next server
// to go on from.
type ThreadState struct {
	Name string `json:"name"`

	// These are about its plugin.
	Life     Life      `json:"life,omitempty"`
	Since    time.Time `json:"since,omitzero"` // of Life
	Again    time.Time `json:"again,omitzero"`
	Restarts int       `json:"restarts,omitempty"` // since it was started
	// LastEnd is why it ended the last time that it did so by itself.
	LastEnd   string    `json:"last_end,omitempty"`
	LastEndAt time.Time `json:"last_end_at,omitzero"`
	// BusySince is set if it has not called wait() or ws_read() for long.
	BusySince time.Time `json:"busy_since,omitzero"`
	// Connections are the websockets it has open. NotConnected is since when it has none,
	// if it is a plugin that uses them.
	Connections  []Connection `json:"connections,omitempty"`
	NotConnected time.Time    `json:"not_connected,omitzero"`

	LastEvent time.Time    `json:"last_event,omitzero"`
	Events    int64        `json:"events,omitempty"` // accepted so far
	Hour      []EventCount `json:"hour,omitempty"`   // the minutes of the last one
	// Dropped is how many were dropped in a row of drops that are no more than an hour
	// apart, and LastDrop when the latest was. The user is told once for each such row.
	Dropped  int       `json:"dropped,omitempty"`
	LastDrop time.Time `json:"last_drop,omitzero"`

	Pending  []Event       `json:"pending,omitempty"`
	Failures []SendFailure `json:"failures,omitempty"`
	Seen     []string      `json:"seen,omitempty"` // of the ids, a hash

	// The rest is for a thread whose messages the model answers; see ask.go. Senders are by
	// a hash of who they are. RefusedRow is for refusals what Dropped is for drops.
	Senders     map[string]*SenderHour `json:"senders,omitempty"`
	Outbox      []Delivery             `json:"outbox,omitempty"`
	RefusedRow  int                    `json:"refused_row,omitempty"`
	LastRefused time.Time              `json:"last_refused,omitzero"`
}

// Connection is a websocket that the plugin of a thread has open.
type Connection struct {
	Host  string    `json:"host"`
	Since time.Time `json:"since"`
	// LastMessage is when the latest message came, to the minute, or zero.
	LastMessage time.Time `json:"last_message,omitzero"`
}

func (s *Store) statePath(name string) string {
	return filepath.Join(s.dir, "threads", name+".json")
}

// ThreadState reads the state of a thread. It is a new one if there is none, or it is
// damaged.
func (s *Store) ThreadState(name string) *ThreadState {
	state := &ThreadState{}
	if config.ValidThreadName(name) {
		if data, err := os.ReadFile(s.statePath(name)); err != nil || json.Unmarshal(data, state) != nil {
			state = &ThreadState{}
		}
	}
	state.Name = name
	return state
}

// SaveThreadState writes it. Only one program may do so: the server.
func (s *Store) SaveThreadState(state *ThreadState) error {
	if !config.ValidThreadName(state.Name) {
		return fmt.Errorf("%q is not the name of a thread", state.Name)
	}
	return writeFile(s.statePath(state.Name), state)
}

// Verdict is what becomes of an event.
type Verdict int

const (
	EventTaken Verdict = iota
	EventSeen          // before, going by its id
	EventOver          // the limit
)

func hashID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:8])
}

// Take adds an event, unless its id was seen before, or there have been perHour in the
// last hour, or too many are waiting. first is set for the first that is dropped in a row
// of them.
func (s *ThreadState) Take(e Event, now time.Time, perHour int) (v Verdict, first bool) {
	hash := ""
	if e.ID != "" {
		hash = hashID(e.ID)
		if i := slices.Index(s.Seen, hash); i >= 0 {
			// To the end, so that one which is reported again and again is not forgotten.
			s.Seen = append(slices.Delete(s.Seen, i, i+1), hash)
			return EventSeen, false
		}
	}
	sum := s.hour(now)
	count := s.minute(now)
	if sum.Accepted+sum.Busy >= perHour || len(s.Pending) >= maxPending {
		if first = now.Sub(s.LastDrop) > time.Hour; first {
			s.Dropped = 0
		}
		s.Dropped++
		s.LastDrop = now
		count.Dropped++
		// Its id is not kept: the plugin may try again.
		return EventOver, first
	}
	if hash != "" {
		s.Seen = append(s.Seen, hash)
		s.Seen = s.Seen[max(0, len(s.Seen)-maxSeen):]
	}
	count.accept(e.Rule)
	s.Events++
	s.LastEvent = now
	e.Number, e.At = s.Events, now
	s.Pending = append(s.Pending, e)
	return EventTaken, false
}

// minute returns the count for this minute, and forgets those that are too old.
func (s *ThreadState) minute(now time.Time) *EventCount {
	s.Hour = slices.DeleteFunc(s.Hour, func(c EventCount) bool { return !c.within(now) })
	at := now.Truncate(time.Minute)
	if n := len(s.Hour); n == 0 || !s.Hour[n-1].Minute.Equal(at) {
		s.Hour = append(s.Hour, EventCount{Minute: at})
	}
	return &s.Hour[len(s.Hour)-1]
}

// within reports whether any of the minute is in the last hour. One from later than now
// is not, as the clock was put back since.
func (c EventCount) within(now time.Time) bool {
	return c.Minute.Add(time.Minute).After(now.Add(-time.Hour)) && !c.Minute.After(now)
}

// LastHour counts the events of the last hour.
func (s *ThreadState) LastHour(now time.Time) (accepted, dropped int) {
	for _, c := range s.Hour {
		if c.within(now) {
			accepted += c.Accepted
			dropped += c.Dropped
		}
	}
	return accepted, dropped
}

// Clone is a copy that shares nothing which changes.
func (s *ThreadState) Clone() *ThreadState {
	c := *s
	c.Hour, c.Pending, c.Failures, c.Seen = slices.Clone(s.Hour), slices.Clone(s.Pending), slices.Clone(s.Failures), slices.Clone(s.Seen)
	for i := range c.Hour {
		c.Hour[i].Rules = maps.Clone(c.Hour[i].Rules)
	}
	c.Connections, c.Outbox = slices.Clone(s.Connections), slices.Clone(s.Outbox)
	c.Senders = maps.Clone(s.Senders)
	for who, one := range c.Senders {
		c.Senders[who] = &SenderHour{slices.Clone(one.Messages), one.Told}
	}
	return &c
}

// NotSent records that an event could not be sent.
func (s *ThreadState) NotSent(f SendFailure) {
	s.Failures = append(s.Failures, f)
	s.Failures = s.Failures[max(0, len(s.Failures)-maxSendFailures):]
}

// EnqueueEvent queues a run of the plugin that gets the events of a thread.
func (s *Store) EnqueueEvent(handler *Schedule, e Event) (*Task, error) {
	args := map[string]any{}
	if len(handler.Args) > 0 {
		dec := json.NewDecoder(bytes.NewReader(handler.Args))
		dec.UseNumber() // which keeps a long number exact
		if err := dec.Decode(&args); err != nil {
			return nil, err
		}
	}
	args[config.EventArg] = e.Arg(handler.Thread)
	work := handler.Work
	var err error
	if work.Args, err = json.Marshal(args); err != nil {
		return nil, err
	}
	return s.enqueue(work, handler.ID, func(t *Task) error {
		t.Event = &TaskEvent{Thread: handler.Thread, Number: e.Number}
		return nil
	})
}

// EventTask returns the task about an event of a thread, if there is one.
func (s *Store) EventTask(thread string, number int64) *Task {
	for _, t := range s.Tasks() {
		if t.Event != nil && t.Event.Thread == thread && t.Event.Number == number && !t.NotRun {
			return t
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// For the user
// -----------------------------------------------------------------------------

// SetServerCheck replaces how the store finds out whether igor-server is running, for
// tests.
func (s *Store) SetServerCheck(running func() bool) { s.serverRuns = running }

func (s *Store) serverRunning() bool {
	if s.serverRuns != nil {
		return s.serverRuns()
	}
	// The tasks folder is in the home folder, and the lock beside it.
	home := config.Config{Home: filepath.Dir(s.dir)}
	return filelock.Held(home.ServerLockPath())
}

// How says in a few words whether a thread runs, and if not, why. long adds the reason.
func (s *Store) How(th *Thread, long bool) string {
	reason := func(text string) string {
		if !long || text == "" {
			return ""
		}
		return ": " + OneLine(text, 600)
	}
	state := th.State
	switch waits := th.Waits(); {
	case th.Main.Stopped:
		return "stopped by you"
	case waits != nil && waits.Fingerprint == "":
		return "waits for your approval" + reason(waits.PausedReason)
	case waits != nil:
		return "stopped, needs you" + reason(waits.PausedReason)
	case !s.serverRunning():
		return "not running, as igor-server is not"
	case state.Life == IsRunning && !state.BusySince.IsZero():
		return "running since " + s.Show(state.Since) + ", but has not called wait() or ws_read() since " + s.Show(state.BusySince)
	case state.Life == IsRunning:
		return "running since " + s.Show(state.Since)
	case state.Life == Restarting:
		return "ended, starts again at " + s.when(state.Again) + reason(state.LastEnd)
	}
	return "not started yet; if it stays so, look at what igor-server says"
}

// Connected says which websockets a thread has open, or that it has none. It is empty for a
// thread that does not run or does not use them.
func (s *Store) Connected(th *Thread) string {
	state := th.State
	if state.Life != IsRunning || th.Waits() != nil || !s.serverRunning() {
		return ""
	}
	var all []string
	for _, c := range state.Connections {
		last := "no message yet"
		if !c.LastMessage.IsZero() {
			last = "last message " + s.Show(c.LastMessage)
		}
		all = append(all, fmt.Sprintf("connected to %s since %s, %s", OneLine(c.Host, 100), s.Show(c.Since), last))
	}
	if len(all) == 0 && !state.NotConnected.IsZero() {
		return "not connected since " + s.Show(state.NotConnected)
	}
	return strings.Join(all, "; ")
}

// Counts says how many events there were.
func (s *Store) Counts(th *Thread) (said string) {
	if rules := s.byRule(th); rules != "" {
		defer func() { said += "; accepted by rule: " + rules }()
	}
	if th.Asks() {
		return s.askCounts(th)
	}
	accepted, dropped := th.State.LastHour(s.now())
	text := fmt.Sprintf("%d accepted and %d dropped in the last hour", accepted, dropped)
	if n := th.State.hour(s.now()).Refused; n > 0 {
		text = fmt.Sprintf("%d accepted, %d refused and %d dropped in the last hour", accepted, n, dropped)
	}
	if n := len(th.State.Pending); n > 0 {
		text += fmt.Sprintf(", %d waiting", n)
	}
	if at := th.State.LastEvent; !at.IsZero() {
		return text + ", the last on " + s.when(at)
	}
	return text + ", none ever"
}

func (s *Store) threadListing(b *strings.Builder, all []*Thread) {
	b.WriteString("\nThreads:\n")
	w := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "  NAME\tID\tPLUGIN\tSTATE\tLAST EVENT\tLAST HOUR\tRESTARTS")
	for _, th := range all {
		last := "never"
		if at := th.State.LastEvent; !at.IsZero() {
			last = s.when(at)
		}
		accepted, dropped := th.State.LastHour(s.now())
		hour := fmt.Sprintf("%d accepted, %d dropped", accepted, dropped)
		if th.Asks() {
			hour = s.askHour(th)
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\t%s\t%d\n", th.Name, th.Main.ID, OneLine(th.Main.Plugin, 64), s.How(th, false), last, hour, th.State.Restarts)
	}
	w.Flush()
	for _, th := range all {
		if text := s.Connected(th); text != "" {
			fmt.Fprintf(b, "  %s is %s\n", th.Name, text)
		}
		if th.Asks() {
			fmt.Fprintf(b, "  %s is answered by the model: %s\n", th.Name, s.askNow(th))
		}
		if text := s.byRule(th); text != "" {
			fmt.Fprintf(b, "  %s accepted by rule in the last hour: %s\n", th.Name, text)
		}
		if waits := th.Waits(); waits != nil && !th.Main.Stopped {
			fmt.Fprintf(b, "  %s: %s\n    To look at it and decide: %s\n", th.Name, OneLine(waits.PausedReason, 600), waits.ToResume())
		} else if th.State.LastEnd != "" && waits == nil {
			fmt.Fprintf(b, "  %s last ended by itself on %s: %s\n", th.Name, s.when(th.State.LastEndAt), OneLine(th.State.LastEnd, 300))
		}
	}
}

// threadDetails is the part of the details of a record that is about its thread.
func (s *Store) threadDetails(b *strings.Builder, sch *Schedule) {
	th, ok := s.Thread(sch.Thread)
	if !ok {
		return
	}
	line(b, "Thread", "%s", th.Name)
	line(b, "State", "%s", s.How(th, true))
	if text := s.Connected(th); text != "" {
		line(b, "Websocket", "%s", text)
	}
	line(b, "Events", "%s", s.Counts(th))
	line(b, "Restarts", "%d", th.State.Restarts)
	if th.State.LastEnd != "" {
		line(b, "Ended", "%s: %s", s.when(th.State.LastEndAt), OneLine(th.State.LastEnd, 600))
	}
	if n := len(th.State.Failures); n > 0 {
		f := th.State.Failures[n-1]
		line(b, "Not sent", "the latest failure, on %s, %s: %s", s.when(f.At), Through(f.To, f.Plugin), OneLine(f.Error, 600))
	}
	for _, h := range th.Handlers {
		if h.ID == sch.ID {
			continue
		}
		does := "gets each event"
		if h.Role == RoleReply {
			does = "sends the answers of the model"
		}
		line(b, "Handler", "%s %s; see igor -task %s", OneLine(h.Plugin, 64), does, h.ID)
	}
	line(b, "Log", "igor -plugin-log %s", OneLine(sch.Plugin, 64))
}

// threadNews is the part of the inbox about threads.
func (s *Store) threadNews(since Seen, in *Inbox) (out []Entry) {
	var waiting, dropped, unsent []Entry
	for _, th := range s.Threads() {
		for _, sch := range th.Records() {
			if !sch.Paused || th.Main.Stopped {
				continue
			}
			in.WaitingThreads++
			if sch.PausedAt.After(since.At) {
				in.News++
				in.NewWaitingThreads++
			}
			waiting = append(waiting, Entry{Heading: "Threads in your config that need you, and do not run until then:", ID: "thread " + sch.ID, About: sch.ID,
				Text: fmt.Sprintf("%s (%s): %s\n  To look at it and decide: %s", th.Name, sch.ID, OneLine(sch.PausedReason, 600), sch.ToResume())})
		}
		if state := th.State; state.LastDrop.After(since.At) {
			in.News++
			what := "events were dropped"
			if th.Asks() {
				what = "messages were turned away"
			}
			dropped = append(dropped, Entry{Heading: "Threads that reported more than they may:", ID: "dropped " + th.Name, About: th.Main.ID,
				Text: fmt.Sprintf("%s (%s): %d of its %s, the latest on %s. Its limit is max_per_hour in the config", th.Name, th.Main.ID, state.Dropped, what, s.Show(state.LastDrop))})
		}
		dropped = append(dropped, s.refusedNews(th, since, in)...)
		count := 0
		for _, f := range th.State.Failures {
			if f.At.After(since.At) {
				count++
			}
		}
		if count > 0 {
			in.News++
			f := th.State.Failures[len(th.State.Failures)-1]
			text := "1 event"
			if count > 1 {
				text = fmt.Sprintf("%d events, or more; the latest", count)
				if count < maxSendFailures {
					text = fmt.Sprintf("%d events; the latest", count)
				}
			}
			try := "To try sending: igor -notify-test " + OneLine(f.To, 64)
			if th.Asks() {
				text = strings.ReplaceAll(text, "event", "notice")
				try = "These say how far a message is, such as that it was accepted. Answers are told of apart"
			}
			unsent = append(unsent, Entry{Heading: "Events that could not be sent:", ID: "unsent " + th.Name, About: th.Main.ID,
				Text: fmt.Sprintf("%s (%s): %s could not be sent %s on %s: %s\n  It is not sent again. %s", th.Name, th.Main.ID, text, Through(f.To, f.Plugin), s.Show(f.At), OneLine(f.Error, 600), try)})
		}
	}
	return slices.Concat(unsent, dropped, waiting)
}
