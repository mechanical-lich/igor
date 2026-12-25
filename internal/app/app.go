// Package app is igor without a face: it puts together the config, the
// plugins, the model, saved chats, notes and background tasks, and offers what
// a front end needs to work with them. It knows nothing about terminals. The
// line-by-line chat and the full-screen one are both built on it.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/chat"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/notes"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/server"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// Approver asks the user a yes-or-no question about a schedule. Approve is
// called from the goroutine that is running a turn, and must return once ctx is
// cancelled. Anything but a clear yes is false.
type Approver interface {
	Approve(ctx context.Context, question string) (bool, error)
}

// App is igor for one config file and home folder.
type App struct {
	cfg         config.Config
	configFound bool
	chats       *chat.Store
	tasks       *tasks.Store
	notes       *notes.Store
	// seen is how far the user had been told what happened when this program
	// started. It stays put when the inbox is marked as seen, so that igor and
	// the inbox can still say what that news was.
	seen     tasks.Seen
	newModel func() llm.Client
	approver Approver
	// streaming is whether chats report replies as they are written.
	streaming bool
}

// Open reads the config. Nothing is created until something needs it.
func Open(configPath string) (*App, error) {
	cfg, found, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	store := tasks.Open(cfg.TaskDir())
	return &App{
		cfg: cfg, configFound: found,
		chats: chat.Open(cfg.ChatDir()),
		tasks: store,
		notes: notes.Open(cfg.NotesPath()),
		seen:  store.Seen(),
		newModel: func() llm.Client {
			return llm.FromConfig(cfg.Model, os.Getenv(cfg.Model.APIKeyEnv))
		},
	}, nil
}

// SetModel replaces the model that chats talk to, for tests.
func (a *App) SetModel(model llm.Client) { a.newModel = func() llm.Client { return model } }

// SetApprover supplies the user who can approve schedules. Without one, igor
// refuses to create a schedule that needs approval. Call it before opening a
// chat.
func (a *App) SetApprover(approver Approver) { a.approver = approver }

// SetStreaming makes chats report replies while the model is writing them, as
// Thinking, Writing and Preparing events. Call it before opening a chat.
func (a *App) SetStreaming(on bool) { a.streaming = on }

// Config returns the settings in use.
func (a *App) Config() config.Config { return a.cfg }

// ConfigFound reports whether there was a config file.
func (a *App) ConfigFound() bool { return a.configFound }

// ServerRunning reports whether an igor-server is there to run tasks.
func (a *App) ServerRunning() bool { return server.Running(&a.cfg) }

// ServerState says the same in a sentence for the user.
func (a *App) ServerState() string { return agent.ServerState(a.ServerRunning(), a.cfg.Tasks) }

// workbench is a sandbox and the plugins in it. Every chat has its own, because
// a registry is not safe to use from two goroutines.
type workbench struct {
	sandbox *sandbox.Sandbox
	plugins *plugin.Registry
}

func (a *App) openWorkbench() (*workbench, error) {
	sb, err := sandbox.New(a.cfg)
	if err != nil {
		return nil, err
	}
	plugins, err := plugin.NewRegistry(sb, a.cfg.Limits)
	if err != nil {
		sb.Close()
		return nil, err
	}
	plugins.Reload()
	return &workbench{sb, plugins}, nil
}

// Tools is what igor can call, and what is wrong with the plugins it cannot.
type Tools struct {
	Tools    []*plugin.Tool
	Errors   map[string]string   // by plugin file name
	Warnings map[string][]string // by plugin file name
}

// Tools loads the plugins and reports on them.
func (a *App) Tools() (*Tools, error) {
	w, err := a.openWorkbench()
	if err != nil {
		return nil, err
	}
	defer w.sandbox.Close()
	return &Tools{w.plugins.Tools(), w.plugins.Errors(), w.plugins.NewWarnings()}, nil
}

func (a *App) taskOptions() agent.TaskOptions {
	return agent.TaskOptions{
		Store: a.tasks, Limits: a.cfg.Tasks, ServerRunning: a.ServerRunning, Seen: a.seen,
		Confirm: func(ctx context.Context, question string) (bool, error) {
			if a.approver == nil {
				return false, agent.ErrNobodyToAsk
			}
			return a.approver.Approve(ctx, question)
		},
	}
}

// -----------------------------------------------------------------------------
// Chats
// -----------------------------------------------------------------------------

// Chats lists the saved chats, most recently used first.
func (a *App) Chats() ([]chat.Summary, error) { return a.chats.Summaries() }

// DeleteChat removes a saved chat and its session logs, and returns how many
// logs there were. Close the chat first if it is open here, or its next turn
// would save it again.
func (a *App) DeleteChat(id string) (logs int, err error) {
	return a.chats.Delete(id, a.cfg.LogDir)
}

// -----------------------------------------------------------------------------
// Tasks and schedules
// -----------------------------------------------------------------------------

// ErrDeclined means the user was asked to approve something and did not.
var ErrDeclined = agent.ErrDeclined

// TaskListing describes the schedules and recent tasks as text.
func (a *App) TaskListing() string { return a.tasks.Listing() }

// TaskDetails describes one task or schedule in full, by id.
func (a *App) TaskDetails(id string) (string, error) { return a.tasks.Details(id) }

// Cancel stops a task or removes a schedule, and says what it did.
func (a *App) Cancel(id string) (string, error) { return a.tasks.Cancel(id) }

// ResumeSchedule sets a paused schedule going again, and says when it runs next.
// If its plugin is not the version that was approved, the approver is asked
// first and ErrDeclined is returned if they refuse. It may be called while a
// chat is in the middle of a turn.
func (a *App) ResumeSchedule(ctx context.Context, id string) (string, error) {
	w, err := a.openWorkbench()
	if err != nil {
		return "", err
	}
	defer w.sandbox.Close()
	return agent.ResumeSchedule(ctx, a.taskOptions(), w.plugins, id)
}

// Inbox is what has happened since the user was last told, as things stood when
// this program started.
func (a *App) Inbox() (*tasks.Inbox, error) { return a.tasks.Inbox(a.seen) }

// EverTold reports whether the user had been shown an inbox before this program
// started, and when, in words.
func (a *App) EverTold() (when string, ever bool) {
	if a.seen.At.IsZero() {
		return "", false
	}
	return a.tasks.Show(a.seen.At), true
}

// MarkSeen records that the user has been shown an inbox.
func (a *App) MarkSeen(inbox *tasks.Inbox) error { return a.tasks.MarkSeen(inbox) }

// -----------------------------------------------------------------------------
// Notes
// -----------------------------------------------------------------------------

// Notes lists what igor has been asked to remember, oldest first.
func (a *App) Notes() ([]string, error) { return a.notes.List() }

// DeleteNote removes one note, given exactly as Notes returned it. A chat that
// is already open keeps it in its instructions.
func (a *App) DeleteNote(note string) error { return a.notes.Delete(note) }

// -----------------------------------------------------------------------------
// Overview
// -----------------------------------------------------------------------------

// Schedule is a schedule with its next run in words.
type Schedule struct {
	*tasks.Schedule
	Next string // "paused" if it will not run
}

// Overview is how everything stands at one moment.
type Overview struct {
	Chats     []chat.Summary
	Tasks     []*tasks.Task // newest first
	Schedules []Schedule    // oldest first
	// Inbox is what happened since before this program started. Unseen is how
	// much of that the user has not been shown yet.
	Inbox         *tasks.Inbox
	Unseen        int
	Notes         []string
	ServerRunning bool
	ServerState   string // the same in a sentence
	// Err is set if any part could not be read. The rest is still filled in.
	Err error
}

// Overview reads the files afresh. igor-server and other chats change them at
// any time, so a front end that stays open calls this about once a second. It
// is safe to call during a turn.
func (a *App) Overview() Overview {
	running := a.ServerRunning()
	o := Overview{Inbox: &tasks.Inbox{}, ServerRunning: running, ServerState: agent.ServerState(running, a.cfg.Tasks)}
	var chatErr, inboxErr, unseenErr, noteErr error
	o.Chats, chatErr = a.chats.Summaries()
	o.Tasks = a.tasks.Tasks()
	slices.Reverse(o.Tasks)
	for _, sch := range a.tasks.Schedules() {
		next := "paused"
		if !sch.Paused {
			next = a.tasks.NextRunText(sch)
		}
		o.Schedules = append(o.Schedules, Schedule{sch, next})
	}
	if inbox, err := a.Inbox(); err != nil {
		inboxErr = err
	} else {
		o.Inbox, o.Unseen = inbox, inbox.News
		if now := a.tasks.Seen(); !now.At.Equal(a.seen.At) {
			if inbox, unseenErr = a.tasks.Inbox(now); unseenErr == nil {
				o.Unseen = inbox.News
			}
		}
	}
	o.Notes, noteErr = a.notes.List()
	o.Err = errors.Join(chatErr, inboxErr, unseenErr, noteErr)
	return o
}

// DueText says when a one-off that is waiting for its moment will run.
func (a *App) DueText(t *tasks.Task) string { return a.tasks.DueText(t) }

// ShowTime writes a time for a person, in the zone that schedules follow.
func (a *App) ShowTime(t time.Time) string { return a.tasks.Show(t) }

// CountLogs words the number DeleteChat returns.
func CountLogs(n int) string {
	switch n {
	case 0:
		return "no session logs"
	case 1:
		return "1 session log"
	}
	return fmt.Sprintf("%d session logs", n)
}
