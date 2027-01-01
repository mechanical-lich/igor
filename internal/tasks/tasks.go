// Package tasks stores the work igor-server does without anyone at the
// prompt: one-off background tasks, and schedules that create a task each
// time they come due.
//
// Everything is a JSON file in the tasks folder of igor's home. The chat
// and the server are separate programs and never talk directly: the chat
// writes a file to queue something, the server notices it and runs it, and
// either can read the files to see how things stand. That keeps the two
// independent. The chat works with no server running, a queued task waits
// until one starts, and nothing is lost if either stops.
package tasks

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/mechanical-lich/igor/internal/commands"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/filelock"
	"github.com/mechanical-lich/igor/internal/plugin"
)

// Kind says how a task is carried out.
type Kind string

const (
	// KindPlugin runs one plugin with fixed arguments. No model is involved,
	// so it is fast, costs nothing and does the same thing every time.
	KindPlugin Kind = "plugin"
	// KindPrompt gives a prompt to the model in a fresh conversation and
	// lets it work with its tools until it answers.
	KindPrompt Kind = "prompt"
)

// Status is where a task is in its life.
type Status string

const (
	Queued    Status = "queued"
	Running   Status = "running"
	Done      Status = "done"
	Failed    Status = "failed"
	Cancelled Status = "cancelled"
)

// Finished reports whether the status is a final one.
func (s Status) Finished() bool { return s == Done || s == Failed || s == Cancelled }

// Work describes what to do. A Task and a Schedule each carry one.
type Work struct {
	Kind  Kind   `json:"kind"`
	Title string `json:"title"`
	// For KindPlugin: the plugin's tool name and the arguments to pass.
	// The arguments stay as the JSON object they arrived as: decoding them
	// would turn a long whole number, such as an id, into a rounded float.
	Plugin string          `json:"plugin,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
	// For KindPrompt: what to ask the model.
	Prompt string `json:"prompt,omitempty"`
	// Summarize is, for KindPlugin, what to ask the model to say about the
	// plugin's output. It gets that in a single request with no tools. Empty
	// means the output is the result as it is.
	Summarize string `json:"summarize,omitempty"`
	// Profile is the model profile to use for either, and where it led when it was
	// chosen. It is nil if the config had no profiles.
	Profile *config.Target `json:"profile,omitempty"`
	// InRole is, for KindPrompt, the role to do it in. Empty means the default one. Only the
	// name is kept: what the role is, the config says when the work is done. It is not
	// called Role because a Schedule has something else by that name.
	InRole string `json:"in_role,omitempty"`
	// Notify names the destination or notification plugin that the outcome is sent to. Empty
	// means the default in the config, and "none" that it is not sent.
	Notify string `json:"notify,omitempty"`
	// TimeLimit is, for KindPlugin, how long a run may take, such as "30m". Empty
	// means what the config says.
	TimeLimit string `json:"time_limit,omitempty"`
}

// Validate checks that the work is complete enough to run.
func (w *Work) Validate() error {
	switch w.Kind {
	case KindPlugin:
		if w.Plugin == "" {
			return errors.New("a plugin task needs the plugin's name")
		}
		if len(w.Args) > 0 {
			var object map[string]any
			if err := json.Unmarshal(w.Args, &object); err != nil {
				return errors.New("the arguments of a plugin task must be a JSON object")
			}
		}
		if w.InRole != "" {
			return errors.New("only a prompt can have a role")
		}
		if w.TimeLimit != "" {
			if _, err := ParseTimeLimit(w.TimeLimit); err != nil {
				return err
			}
		}
	case KindPrompt:
		if strings.TrimSpace(w.Prompt) == "" {
			return errors.New("a prompt task needs a prompt")
		}
		if strings.TrimSpace(w.Summarize) != "" {
			return errors.New("only a plugin task can have a summary")
		}
		if w.TimeLimit != "" {
			return errors.New("only a plugin task can have a time limit")
		}
	default:
		return fmt.Errorf("unknown kind of task %q", w.Kind)
	}
	return nil
}

// ArgsText is the plugin's arguments as JSON on one line. Characters that do
// not print are escaped, because this is shown to a person deciding whether to
// approve it and the text came from a model.
func (w *Work) ArgsText() string {
	var compact bytes.Buffer
	if len(w.Args) == 0 || json.Compact(&compact, w.Args) != nil || compact.String() == "null" {
		return "{}"
	}
	var b strings.Builder
	for _, r := range compact.String() {
		switch {
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r > 0xFFFF:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

// Name is the title if the work has one, and otherwise what it does.
func (w *Work) Name() string {
	if w.Title != "" {
		return w.Title
	}
	return w.Describe()
}

// OneLine makes text safe to put in a list: a single line, with nothing in it
// that could move the terminal's cursor.
func OneLine(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
	return clip(strings.Join(strings.Fields(s), " "), max)
}

// Describe is a one-line summary of the work for lists and events.
func (w *Work) Describe() string {
	if w.Kind == KindPlugin {
		then := ""
		if w.Summarized() {
			then = ", then have the model summarize what it returns"
		}
		return "run plugin " + w.Plugin + " with " + clip(w.ArgsText(), 120) + then
	}
	return "ask the model: " + OneLine(w.Prompt, 120)
}

// Task is one piece of work to run once.
type Task struct {
	ID string `json:"id"`
	Work
	// ScheduleID is set when a schedule created this task.
	ScheduleID string `json:"schedule_id,omitempty"`
	// NotBefore is set for a one-off that waits for a moment. It runs then,
	// or as soon after as there is a server to run it.
	NotBefore time.Time `json:"not_before,omitzero"`
	// Fingerprint is, for such a one-off, that of the plugin the user approved.
	// The task fails instead of running any other version.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Commands are the user's commands which that uses, as they were defined then.
	Commands []commands.Approved `json:"commands,omitempty"`

	// Held is why the server left the task waiting when it could have started,
	// if it did. It stays afterwards, to explain a run that was late.
	Held string `json:"held,omitempty"`

	Status   Status    `json:"status"`
	Created  time.Time `json:"created"`
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`

	// Collected is what the plugin returned, if there is a summary to make of
	// it. See AtSummary.
	Collected *Collected `json:"collected,omitempty"`
	// Quiet is set if the plugin said that there was nothing to report. If there
	// was to be a summary, none was made.
	Quiet bool `json:"quiet,omitempty"`

	// Result is the plugin's output or the model's final answer or summary.
	Result string `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
	// Log is the session log of a prompt task, for seeing what the model did.
	Log string `json:"log,omitempty"`
	// Wrote is, for a prompt task, the scripts it wrote or deleted, so that a
	// plugin found changed can be traced to it.
	Wrote []Written `json:"wrote,omitempty"`
	// Changes is, for a one-off that failed because its plugin was not the
	// approved version, what differed.
	Changes []Change `json:"changes,omitempty"`
	// Accepted is set for a one-off that ran a changed plugin.
	Accepted *Accepted `json:"accepted,omitempty"`
	// AcceptedProfile is set for a one-off whose summary was made with a changed
	// profile.
	AcceptedProfile *Accepted `json:"accepted_profile,omitempty"`
	// CancelRequested asks the server to stop a task that is running.
	CancelRequested bool `json:"cancel_requested,omitempty"`
	// Notification is what there was to send of the outcome, if anything.
	Notification *Notification `json:"notification,omitempty"`
	// Progress is about the messages that were sent during the run, if any.
	Progress *Progress `json:"progress,omitempty"`
	// Event is set if the task is to deal with an event of a thread.
	Event *TaskEvent `json:"event,omitempty"`
	// Message is set, beside Event, if that is a message for the model to answer.
	Message *Message `json:"message,omitempty"`
	// NotRun is set for such a task if its plugin was not run, as it was not the approved
	// version. The event then waits for the version that the user approves.
	NotRun bool `json:"not_run,omitempty"`
}

// Schedule creates a task every time it comes due.
type Schedule struct {
	ID string `json:"id"`
	Work
	Timing
	NextRun time.Time `json:"next_run"`
	Created time.Time `json:"created"`

	// Thread is the name of the thread in the config that this belongs to, if it does,
	// and Role what it is there; see threads.go.
	Thread string `json:"thread,omitempty"`
	Role   Role   `json:"role,omitempty"`
	// Stopped is set for a thread that the user has stopped, which is then paused as
	// well.
	Stopped bool `json:"stopped,omitempty"`
	// PausedAt is when that was, for a thread.
	PausedAt time.Time `json:"paused_at,omitzero"`

	// Paused schedules do not run. PausedReason says why, when the server
	// paused it rather than a person.
	Paused       bool   `json:"paused,omitempty"`
	PausedReason string `json:"paused_reason,omitempty"`
	// Notification is what there was to send about the latest pause.
	Notification *Notification `json:"notification,omitempty"`
	// Changes is what differed, if it was paused because its plugin was not the
	// approved version.
	Changes []Change `json:"changes,omitempty"`
	// Accepted is set while the schedule runs a version of its plugin that no
	// person has approved.
	Accepted *Accepted `json:"accepted,omitempty"`
	// AcceptedProfile is the same for the profile of its summary. See Profiled.
	AcceptedProfile *Accepted `json:"accepted_profile,omitempty"`

	// Fingerprint is the plugin's source fingerprint when the schedule was
	// made. If the plugin is edited later the schedule is paused, so a
	// change to the script cannot silently change an approved job. A schedule
	// file written by hand may leave it out; the server fills it in on the
	// first run.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Commands are the user's commands that the plugin uses, as they were defined
	// when it was approved. If one is defined otherwise later, the schedule is
	// paused in the same way.
	Commands []commands.Approved `json:"commands,omitempty"`

	Runs       int       `json:"runs"`
	FailedRuns int       `json:"failed_runs"`
	Failures   int       `json:"failures"` // failed runs in a row
	LastTaskID string    `json:"last_task_id,omitempty"`
	LastStatus Status    `json:"last_status,omitempty"`
	LastRun    time.Time `json:"last_run,omitzero"`    // when it ended
	LastQuiet  bool      `json:"last_quiet,omitempty"` // see Task.Quiet
	// LastOutput is from the latest run that succeeded. It can hold text from
	// the web, so it must never go into the model's instructions.
	LastOutput *Output `json:"last_output,omitempty"`
}

// Upcoming is when the schedule runs next, supposing it is active. That is
// NextRun, unless that has passed while the schedule was paused, or was left
// out of a file written by hand.
func (s *Schedule) Upcoming(now time.Time) (time.Time, error) {
	if s.Thread != "" { // no time brings it about
		return time.Time{}, nil
	}
	next, err := s.Timing.Next(s.NextRun, now)
	// A time of day has only one possible next run, so a NextRun saying
	// otherwise dates from before the file was edited.
	if err == nil && s.At == "" && s.NextRun.After(now) {
		return s.NextRun, nil
	}
	return next, err
}

var dayRE = regexp.MustCompile(`^(\d+)d$`)

// ParseInterval reads a gap such as "90s", "30m", "12h", "1h30m" or "2d".
func ParseInterval(text string) (time.Duration, error) {
	text = strings.ToLower(strings.TrimSpace(text))
	if m := dayRE.FindStringSubmatch(text); m != nil {
		days, err := strconv.Atoi(m[1])
		// A duration cannot hold more than about 290 years.
		if err != nil || days < 1 || days > 36500 {
			return 0, fmt.Errorf("%q is not a usable interval; give between 1d and 36500d", text)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(text)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf(`%q is not an interval; use a number and a unit, such as "30m", "12h" or "1d"`, text)
	}
	return d, nil
}

// -----------------------------------------------------------------------------
// Store
// -----------------------------------------------------------------------------

// Store reads and writes tasks and schedules in one folder.
type Store struct {
	dir string
	now func() time.Time

	// settled remembers tasks already seen in a final state and with nothing left
	// to send, which never change again, so polling for work does not re-read all
	// of them.
	mu      sync.Mutex
	settled map[string]bool

	serverRuns func() bool // nil for the usual way to find out
}

// Open returns a store for dir. Folders are created on first write.
func Open(dir string) *Store { return &Store{dir: dir, now: time.Now} }

// SetClock replaces the store's source of the current time, for tests.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// Now is the store's idea of the current time. Its time zone is the one that
// schedules with a time of day follow.
func (s *Store) Now() time.Time { return s.now() }

// Show writes a time for a person, with the day of the week, in the zone that
// schedules follow.
func (s *Store) Show(t time.Time) string {
	return t.In(s.now().Location()).Format("Mon 2006-01-02 15:04")
}

// ErrNotFound means there is no task or schedule with the id asked for.
var ErrNotFound = errors.New("nothing found")

var idRE = regexp.MustCompile(`^[ts]-[0-9]{8}-[0-9]{6}-[0-9a-f]{4}$`)

func (s *Store) newID(prefix string) string {
	var suffix [2]byte
	rand.Read(suffix[:])
	return fmt.Sprintf("%s-%s-%s", prefix, s.now().Format("20060102-150405"), hex.EncodeToString(suffix[:]))
}

func (s *Store) path(id string) (string, error) {
	if !idRE.MatchString(id) {
		return "", fmt.Errorf("%q is not a task or schedule id", id)
	}
	folder := "queue"
	if id[0] == 's' {
		folder = "schedules"
	}
	return filepath.Join(s.dir, folder, id+".json"), nil
}

// lock keeps the other program from changing anything until release is called.
// The chat and the server both read a file, change it and write it back. If
// those overlapped, one change would be lost: a finished task could go back to
// "running", or a schedule the user removed could be written back to life.
func (s *Store) lock() (release func(), err error) {
	l, err := filelock.Acquire(filepath.Join(s.dir, ".lock"))
	if errors.Is(err, filelock.ErrUnsupported) {
		// The server refuses to run on such a system, so there is only the
		// chat, and nothing for it to collide with.
		return func() {}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lock the tasks folder: %w", err)
	}
	return func() { l.Release() }, nil
}

// unusedID makes an id no file has yet. Call it with the lock held.
func (s *Store) unusedID(prefix string) string {
	for {
		id := s.newID(prefix)
		path, _ := s.path(id)
		if _, err := os.Stat(path); err != nil {
			return id
		}
	}
}

func (s *Store) write(id string, v any) error {
	path, err := s.path(id)
	if err != nil {
		return err
	}
	return writeFile(path, v)
}

// writeFile replaces a file in one step so a reader never sees half of it.
func writeFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetIndent("", " ")
	enc.SetEscapeHTML(false) // people read these files
	if err := enc.Encode(v); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".saving-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s *Store) read(id string, v any) error {
	path, err := s.path(id)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w with id %s", ErrNotFound, id)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("the record of %s is damaged: %w", id, err)
	}
	return nil
}

func (s *Store) ids(folder string) []string {
	entries, err := os.ReadDir(filepath.Join(s.dir, folder))
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && idRE.MatchString(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// Enqueue adds a task to the queue.
func (s *Store) Enqueue(work Work, scheduleID string) (*Task, error) {
	return s.enqueue(work, scheduleID, func(*Task) error { return nil })
}

// EnqueueBackground adds a one-off task, unless max of them are already
// waiting. Runs of schedules are not counted: each schedule has at most one
// unfinished, and a long queue here must not stop them. Nor are one-offs set
// for a moment, which count as schedules.
func (s *Store) EnqueueBackground(work Work, max int) (*Task, error) {
	return s.enqueue(work, "", func(*Task) error {
		waiting := 0
		for _, t := range s.Unfinished() {
			if t.Status == Queued && t.ScheduleID == "" && t.NotBefore.IsZero() && t.Message == nil {
				waiting++
			}
		}
		if waiting >= max {
			return fmt.Errorf("there are already %d background tasks waiting and the limit is %d; wait for some to start, or ask the user which to cancel", waiting, max)
		}
		return nil
	})
}

// AddOnce adds a one-off task that waits until at. It counts towards the limit
// on schedules, max, because like them it is a promise about the future.
func (s *Store) AddOnce(work Work, at time.Time, approved plugin.Version, max int) (*Task, error) {
	return s.enqueue(work, "", func(t *Task) error {
		t.NotBefore, t.Fingerprint, t.Commands = at, approved.Fingerprint, approved.Commands
		if err := s.roomFor(max); err != nil {
			return err
		}
		return s.KeepApproved(approved)
	})
}

// Pending is how many schedules there are, plus one-offs waiting for their
// moment. Schedules are counted by file, so a damaged one still takes a place. The
// records of threads do not: how many there are is for the user to say, in the config.
func (s *Store) Pending() int {
	n := len(s.ids("schedules"))
	for _, sch := range s.Schedules() {
		if sch.Thread != "" {
			n--
		}
	}
	for _, t := range s.Unfinished() {
		if t.Waiting() {
			n++
		}
	}
	return n
}

// HeldBack reports whether the task could have started but has to wait.
func (t *Task) HeldBack() bool { return t.Status == Queued && t.Held != "" && !t.AtSummary() }

// Late says how long after its time a task that was held back started, and why.
// It is empty for any other.
func (t *Task) Late() string {
	if t.Held == "" || t.Started.IsZero() {
		return ""
	}
	due := t.Created
	if !t.NotBefore.IsZero() {
		due = t.NotBefore
	}
	return fmt.Sprintf("started %s late because %s", t.Started.Sub(due).Round(time.Second), t.Held)
}

// Waiting reports whether this is a one-off that was set for a moment and has
// not started.
func (t *Task) Waiting() bool {
	return t.Status == Queued && !t.NotBefore.IsZero() && !t.AtSummary()
}

func (s *Store) roomFor(max int) error {
	if n := s.Pending(); n >= max {
		return fmt.Errorf("there are already %d schedules, counting one-offs that have not run yet, and the limit is %d; one has to be cancelled first", n, max)
	}
	return nil
}

// enqueue adds a task if prepare, which is called with the lock held and may
// change the task, agrees.
func (s *Store) enqueue(work Work, scheduleID string, prepare func(*Task) error) (*Task, error) {
	if err := work.Validate(); err != nil {
		return nil, err
	}
	release, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer release()
	t := &Task{ID: s.unusedID("t"), Work: work, ScheduleID: scheduleID, Status: Queued, Created: s.now()}
	if err := prepare(t); err != nil {
		return nil, err
	}
	if err := s.write(t.ID, t); err != nil {
		return nil, err
	}
	return t, nil
}

// Task reads one task.
func (s *Store) Task(id string) (*Task, error) {
	if !strings.HasPrefix(id, "t-") {
		return nil, fmt.Errorf("%q is not a task id", id)
	}
	var t Task
	if err := s.read(id, &t); err != nil {
		return nil, err
	}
	t.ID = id // the file's name is what counts, whatever a hand-edited file says
	return &t, nil
}

// UpdateTask changes one task: it reads the task, passes it to change and
// writes it back, with nothing able to come between. If change returns an
// error nothing is written and that error is returned.
func (s *Store) UpdateTask(id string, change func(*Task) error) (*Task, error) {
	release, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer release()
	t, err := s.Task(id)
	if err != nil {
		return nil, err
	}
	if err := change(t); err != nil {
		return nil, err
	}
	return t, s.write(id, t)
}

// Tasks returns every task, oldest first. Unreadable files are skipped.
func (s *Store) Tasks() []*Task { return s.tasks(func(string) bool { return true }) }

// Unfinished returns the tasks that are queued or running, oldest first.
func (s *Store) Unfinished() []*Task {
	return slices.DeleteFunc(s.unsettled(), func(t *Task) bool { return t.Status.Finished() })
}

func (s *Store) unsettled() []*Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	settled := map[string]bool{}
	var out []*Task
	for _, t := range s.tasks(func(id string) bool {
		if s.settled[id] {
			settled[id] = true
			return false
		}
		return true
	}) {
		if t.Status.Finished() && !t.Notification.Pending() {
			settled[t.ID] = true
		} else {
			out = append(out, t)
		}
	}
	s.settled = settled
	return out
}

func (s *Store) tasks(want func(id string) bool) []*Task {
	var out []*Task
	for _, id := range s.ids("queue") {
		if !want(id) {
			continue
		}
		if t, err := s.Task(id); err == nil {
			out = append(out, t)
		}
	}
	// Ids only carry the time to the second, and in local time, which jumps
	// back an hour each autumn, so they cannot give the order.
	sort.SliceStable(out, func(a, b int) bool { return out[a].Created.Before(out[b].Created) })
	return out
}

// AddSchedule creates a schedule. Its first run is one interval from now, or
// the next time its time of day comes round. It refuses if there are already
// max schedules.
func (s *Store) AddSchedule(work Work, timing Timing, approved plugin.Version, max int) (*Schedule, error) {
	return s.addSchedule(work, timing, approved, max, false)
}

// StartSchedule is AddSchedule with the first run now. An interval counts from
// then.
func (s *Store) StartSchedule(work Work, timing Timing, approved plugin.Version, max int) (*Schedule, error) {
	return s.addSchedule(work, timing, approved, max, true)
}

func (s *Store) addSchedule(work Work, timing Timing, approved plugin.Version, max int, atOnce bool) (*Schedule, error) {
	if err := work.Validate(); err != nil {
		return nil, err
	}
	timing, err := timing.Normal()
	if err != nil {
		return nil, err
	}
	release, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer release()
	if err := s.roomFor(max); err != nil {
		return nil, err
	}
	now := s.now()
	first, err := timing.Next(now, now)
	if err != nil {
		return nil, err
	}
	if atOnce {
		first = now
	}
	sch := &Schedule{ID: s.unusedID("s"), Work: work, Timing: timing, NextRun: first, Created: now, Fingerprint: approved.Fingerprint, Commands: approved.Commands}
	if err := s.KeepApproved(approved); err != nil {
		return nil, err
	}
	if err := s.write(sch.ID, sch); err != nil {
		return nil, err
	}
	return sch, nil
}

// Schedule reads one schedule.
func (s *Store) Schedule(id string) (*Schedule, error) {
	if !strings.HasPrefix(id, "s-") {
		return nil, fmt.Errorf("%q is not a schedule id", id)
	}
	var sch Schedule
	if err := s.read(id, &sch); err != nil {
		return nil, err
	}
	sch.ID = id
	return &sch, nil
}

// UpdateSchedule changes one schedule in the way UpdateTask changes a task.
// If the schedule has been removed it returns ErrNotFound and does not bring
// it back.
func (s *Store) UpdateSchedule(id string, change func(*Schedule) error) (*Schedule, error) {
	release, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer release()
	sch, err := s.Schedule(id)
	if err != nil {
		return nil, err
	}
	if err := change(sch); err != nil {
		return nil, err
	}
	return sch, s.write(id, sch)
}

// Resume sets a paused schedule going again, held from now on to the plugin
// as approved here. It also works on a schedule that is not paused,
// to accept a new version of its plugin before the server notices the change.
// Runs that were missed are not made up for.
func (s *Store) Resume(id string, approved plugin.Version) (*Schedule, error) {
	return s.resume(id, approved, true)
}

// ResumeUnseen is Resume when nobody was shown the plugin. If an earlier change
// was accepted automatically, that stays on record.
func (s *Store) ResumeUnseen(id string, version plugin.Version) (*Schedule, error) {
	return s.resume(id, version, false)
}

func (s *Store) resume(id string, approved plugin.Version, seen bool) (*Schedule, error) {
	sch, err := s.UpdateSchedule(id, func(sch *Schedule) error {
		next, err := sch.Upcoming(s.now())
		if err != nil {
			return err
		}
		sch.Paused, sch.PausedReason, sch.Changes, sch.Failures = false, "", nil, 0
		sch.Stopped, sch.PausedAt = false, time.Time{}
		sch.Notification = nil // the user knows
		if seen || sch.Kind == KindPlugin && approved.Fingerprint == sch.Yours() {
			sch.Accepted = nil
		}
		sch.Fingerprint, sch.Commands, sch.NextRun = approved.Fingerprint, approved.Commands, next
		return s.KeepApproved(approved)
	})
	s.tidyCopies()
	return sch, err
}

// SetProfile changes which model profile a prompt runs on, or a summary is made
// with: a schedule, or a task that has not started with it. It returns what to tell the user besides. Whoever calls
// it has asked them.
func (s *Store) SetProfile(id string, target *config.Target) (note string, err error) {
	if strings.HasPrefix(id, "s-") {
		sch, err := s.UpdateSchedule(id, func(sch *Schedule) error {
			if err := sch.hasProfile(); err != nil {
				return err
			}
			sch.Profile = target
			sch.SetProfiled(nil)
			// A run that is waiting has not begun, so it is a later run. Nor has
			// one used its profile yet whose plugin is still running.
			for _, t := range s.Tasks() {
				if t.ScheduleID != id {
					continue
				}
				switch {
				case t.Status == Running && (!t.Summarized() || t.AtSummary()):
					note = " The run in progress keeps the profile it started with; this takes effect from the next run."
				case !t.Status.Finished():
					t.Profile = target
					if err := s.write(t.ID, t); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err == nil && sch.Paused {
			note += " The schedule is still paused, until you resume it."
		}
		return note, err
	}
	_, err = s.UpdateTask(id, func(t *Task) error {
		if err := t.MayChangeProfile(); err != nil {
			return err
		}
		t.Profile = target
		return nil
	})
	return "", err
}

func (w *Work) hasProfile() error {
	if !w.UsesModel() {
		return errors.New("this runs a plugin and does not use a model, so it has no profile")
	}
	return nil
}

// MayChangeProfile returns why the profile of a task cannot be changed, if so.
func (t *Task) MayChangeProfile() error {
	switch {
	case t.hasProfile() != nil:
		return t.hasProfile()
	case t.Message != nil:
		return fmt.Errorf("task %s answers a message, and goes by the profile of its role", t.ID)
	case t.Status == Running:
		return fmt.Errorf("task %s is running, and its profile cannot be changed while it does", t.ID)
	case t.Status.Finished():
		return fmt.Errorf("task %s has already finished", t.ID)
	case t.ScheduleID != "":
		return fmt.Errorf("task %s is a run of schedule %s; change the profile of the schedule", t.ID, t.ScheduleID)
	}
	return nil
}

// MayChangeProfile is the same for a schedule. A run of it that is in progress
// does not matter.
func (s *Schedule) MayChangeProfile() error { return s.hasProfile() }

// tidyCopies is dropCopies for when the store is not locked.
func (s *Store) tidyCopies() {
	if release, err := s.lock(); err == nil {
		defer release()
		s.dropCopies()
	}
}

// NextRun returns the first time after now that is a whole number of
// intervals after planned. Keeping to the original times stops a schedule
// from drifting, and going straight to the future means a server that was
// down for days does one run on its return rather than all it missed.
func NextRun(planned time.Time, gap time.Duration, now time.Time) time.Time {
	missed := now.Sub(planned) / gap
	next := planned.Add(missed * gap).Add(gap)
	// A file written by hand may have no next_run at all, or one too long ago
	// for the sum to work.
	if !next.After(now) || next.After(now.Add(gap)) {
		return now.Add(gap)
	}
	return next
}

// Schedules returns every schedule, oldest first. Unreadable files are skipped.
func (s *Store) Schedules() []*Schedule {
	var out []*Schedule
	for _, id := range s.ids("schedules") {
		if sch, err := s.Schedule(id); err == nil {
			out = append(out, sch)
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Created.Before(out[b].Created) })
	return out
}

// Cancel stops a task or removes a schedule, by id, and says what it did.
// A queued task is cancelled at once. A running one is flagged, and the
// server stops it within a moment. A schedule is deleted along with any run
// of it still waiting; a run in progress is left to finish.
func (s *Store) Cancel(id string) (string, error) {
	release, err := s.lock()
	if err != nil {
		return "", err
	}
	defer release()
	defer s.dropCopies() // before the release

	switch {
	case strings.HasPrefix(id, "s-"):
		path, err := s.path(id)
		if err != nil {
			return "", err
		}
		// A damaged schedule can still be removed, so only a missing one is
		// an error here.
		name := ""
		if sch, err := s.Schedule(id); err == nil {
			if sch.Thread != "" {
				return "", fmt.Errorf("%s belongs to the thread %s in the user's config, and only they can remove that, there. To stop it until they start it again, they run: igor -stop-thread %s", id, sch.Thread, sch.Thread)
			}
			name = " (" + sch.Name() + ")"
		} else if errors.Is(err, ErrNotFound) {
			return "", err
		}
		if err := os.Remove(path); err != nil {
			return "", err
		}
		said := fmt.Sprintf("Removed schedule %s%s. It will not run again.", id, name)
		for _, t := range s.Tasks() {
			if t.ScheduleID != id {
				continue
			}
			switch t.Status {
			case Queued:
				t.Status, t.Finished, t.Error = Cancelled, s.now(), "its schedule was removed"
				if err := s.write(t.ID, t); err != nil {
					return "", err
				}
			case Running:
				said += fmt.Sprintf(" A run already in progress (task %s) will finish; cancel that task too to stop it.", t.ID)
			}
		}
		return said, nil

	case strings.HasPrefix(id, "t-"):
		t, err := s.Task(id)
		if err != nil {
			return "", err
		}
		switch t.Status {
		case Queued:
			t.Status, t.Finished = Cancelled, s.now()
			if t.Message != nil {
				t.Notification = t.answered(s.now()) // somebody waits for that
			}
			before := "it started"
			if t.AtSummary() {
				before = "its summary was made. Its plugin had already run"
			}
			return fmt.Sprintf("Cancelled task %s before %s.", id, before), s.write(id, t)
		case Running:
			t.CancelRequested = true
			return fmt.Sprintf("Asked the server to stop task %s.", id), s.write(id, t)
		}
		return "", fmt.Errorf("task %s has already finished (%s)", id, t.Status)
	}
	return "", fmt.Errorf("%q is not a task or schedule id", id)
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "..."
}
