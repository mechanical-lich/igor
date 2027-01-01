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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/chat"
	"github.com/mechanical-lich/igor/internal/commands"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/notes"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/pluginlog"
	"github.com/mechanical-lich/igor/internal/review"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/secrets"
	"github.com/mechanical-lich/igor/internal/server"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// Approver asks the user a yes-or-no question about a schedule. Approve is
// called from the goroutine that is running a turn, and must return once ctx is
// cancelled. Anything but a clear yes is false.
type Approver interface {
	Approve(ctx context.Context, question string) (bool, error)
	// Ask is for a schedule whose plugin was changed. The kind of question says
	// which answers it has.
	Ask(ctx context.Context, q Question) (Decision, error)
}

// Question and Decision are for Approver.Ask.
type (
	Question     = agent.Question
	QuestionKind = agent.QuestionKind
	Decision     = agent.Answer
)

const (
	Refuse  = agent.Refuse
	Approve = agent.Approve
	Restore = agent.Restore
	Show    = agent.Show

	AskChanged   = agent.AskChanged
	AskBroken    = agent.AskBroken
	AskOverwrite = agent.AskOverwrite
	AskServer    = agent.AskServer

	AskSecret     = agent.AskSecret
	AskSecretCode = agent.AskSecretCode

	AskCommand = agent.AskCommand

	AskInstall     = agent.AskInstall
	AskInstallCode = agent.AskInstallCode

	AskThread = agent.AskThread
	AskRole   = agent.AskRole
)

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
	newModel func(config.Config) llm.Client
	approver Approver
	// streaming is whether chats report replies as they are written.
	streaming bool
	// asked is set if the profile in use was asked for by name, which goes
	// before the one a saved chat remembers.
	asked bool
	// role is the one for new chats, or empty for the default. If roleAsked is set, the
	// chat that is opened first carries on in it even if it is a saved one.
	role      string
	roleAsked bool
	// home is the address of the model server that the config itself names.
	home    string
	secrets *secrets.Store

	checking sync.Mutex
	checked  map[string]bool // profiles that CheckThinking has asked about
}

// Warnings are things about the setup that the user should know when igor
// starts.
func (a *App) Warnings() []string {
	out := append(a.secrets.Warnings(), a.cfg.CommandWarnings()...)
	for _, warning := range append(agent.DestinationWarnings(a.cfg, a.tasks), agent.ThreadWarnings(a.cfg, a.tasks)...) {
		out = append(out, tasks.OneLine(warning, 1000))
	}
	for _, warning := range agent.RoleWarnings(a.cfg) {
		out = append(out, tasks.OneLine(warning, 1000))
	}
	return out
}

// CheckThinking finds out in the background whether the model in cfg accepts its
// reasoning_effort. The channel gets a warning if it does not, and is closed when
// that is known or cannot be found out. Each profile is asked about
// once: after that the channel is closed without a warning.
func (a *App) CheckThinking(cfg config.Config) <-chan string {
	found := make(chan string, 1)
	a.checking.Lock()
	defer a.checking.Unlock()
	if a.checked[cfg.Profile] {
		close(found)
		return found
	}
	if a.checked == nil {
		a.checked = map[string]bool{}
	}
	a.checked[cfg.Profile] = true
	go func() {
		defer close(found)
		if warning, _ := llm.ThinkingWarning(context.Background(), cfg); warning != "" {
			found <- warning
		}
	}()
	return found
}

// Open reads the config. Nothing is created until something needs it.
func Open(configPath string) (*App, error) { return OpenProfile(configPath, "") }

// OpenProfile is Open with a model profile to use in place of the one that the
// config names. It may be empty.
func OpenProfile(configPath, profile string) (*App, error) {
	cfg, found, err := config.LoadProfile(configPath, profile)
	if err != nil {
		return nil, err
	}
	if err := cfg.OpenCommands(); err != nil {
		return nil, err
	}
	home := cfg.Model.BaseURL
	if profile != "" {
		if plain, _, err := config.Load(configPath); err == nil {
			home = plain.Model.BaseURL
		}
	}
	kept := secrets.Open(cfg.SecretsPath(), cfg.Workspace, cfg.HTTP.AllowPrivate)
	if err := kept.Err(); err != nil {
		return nil, err
	}
	store := tasks.Open(cfg.TaskDir())
	return &App{
		secrets: kept,
		asked:   profile != "", home: home,
		cfg: cfg, configFound: found,
		chats: chat.Open(cfg.ChatDir()),
		tasks: store,
		notes: notes.Open(cfg.NotesPath()),
		seen:  store.Seen(),
		newModel: func(cfg config.Config) llm.Client {
			return llm.FromConfig(cfg.Model, os.Getenv(cfg.Model.APIKeyEnv))
		},
	}, nil
}

// SetModel replaces the model that chats talk to, for tests.
func (a *App) SetModel(model llm.Client) {
	a.newModel = func(config.Config) llm.Client { return model }
}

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

func (a *App) openWorkbench(cfg config.Config) (*workbench, error) {
	w, err := a.openTools(cfg)
	if err != nil {
		return nil, err
	}
	if !cfg.WritePlugins {
		w.sandbox.Protect(plugin.Dir, cfg.WhyNoWriting())
	}
	w.plugins.Reload()
	return w, nil
}

// openTools is openWorkbench without loading the workspace's plugins, which
// would run code in them.
func (a *App) openTools(cfg config.Config) (*workbench, error) {
	sb, err := sandbox.New(cfg)
	if err != nil {
		return nil, err
	}
	plugins, err := plugin.Open(sb, cfg)
	if err != nil {
		sb.Close()
		return nil, err
	}
	agent.GuardSecrets(plugins, a.taskOptions(cfg), "")
	agent.GuardCommands(plugins, a.taskOptions(cfg))
	agent.SendProgressFromChat(plugins, cfg, a.tasks)
	return &workbench{sb, plugins}, nil
}

// Tools is what igor can call, and what is wrong with the plugins it cannot.
type Tools struct {
	Tools    []*plugin.Tool
	Repliers []*plugin.Tool      // reply plugins, which only igor-server calls
	Errors   map[string]string   // by plugin file name
	Warnings map[string][]string // by plugin file name
}

// Tools loads the plugins and reports on them. If a role was asked for, it is about the
// tools of that.
func (a *App) Tools() (*Tools, error) {
	cfg := a.cfg
	if a.roleAsked {
		var err error
		if cfg, err = a.cfg.UseRole(a.role); err != nil {
			return nil, err
		}
	}
	w, err := a.openWorkbench(cfg)
	if err != nil {
		return nil, err
	}
	defer w.sandbox.Close()
	repliers := slices.DeleteFunc(w.plugins.Plugins(), func(t *plugin.Tool) bool { return !t.Replier })
	return &Tools{w.plugins.Tools(), repliers, w.plugins.Errors(), w.plugins.NewWarnings()}, nil
}

// Libraries reports on the libraries in the workspace. Like Tools it loads the
// plugins, to see which use them.
func (a *App) Libraries() ([]plugin.LibraryStatus, error) {
	w, err := a.openWorkbench(a.cfg)
	if err != nil {
		return nil, err
	}
	defer w.sandbox.Close()
	return w.plugins.LibraryReport(), nil
}

func (a *App) taskOptions(cfg config.Config) agent.TaskOptions {
	var profiles []agent.ProfileInfo
	for _, name := range a.cfg.ProfileNames() {
		if p, err := a.cfg.UseProfile(name); err == nil {
			profiles = append(profiles, agent.ProfileInfo{Name: name, Description: p.Description(), WritesPlugins: p.WritePlugins})
		}
	}
	var roles []config.Role
	for _, name := range a.cfg.RoleNames() {
		if r, err := a.cfg.FindRole(name); err == nil {
			roles = append(roles, r)
		}
	}
	return agent.TaskOptions{
		Profiles: profiles, Roles: roles,
		Profile: cfg.Target(), Target: a.target, MayMove: a.cfg.MayMove,
		Store: a.tasks, Limits: a.cfg.Tasks, ServerRunning: a.ServerRunning, Seen: a.seen,
		Confirm: func(ctx context.Context, question string) (bool, error) {
			if a.approver == nil {
				return false, agent.ErrNobodyToAsk
			}
			return a.approver.Approve(ctx, question)
		},
		Ask: func(ctx context.Context, q Question) (Decision, error) {
			if a.approver == nil {
				return Refuse, agent.ErrNobodyToAsk
			}
			return a.approver.Ask(ctx, q)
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

// Conversation is one with somebody who writes to igor through a thread.
type Conversation struct {
	chat.Summary
	ID string // with the name of the thread before it
}

// Conversations lists them, by thread and then the most recently used first. They are not
// among the user's own chats.
func (a *App) Conversations() ([]Conversation, error) {
	folders, err := os.ReadDir(filepath.Dir(a.cfg.ConversationDir("x")))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Conversation
	for _, f := range folders {
		if !config.ValidThreadName(f.Name()) {
			continue
		}
		of := chat.OpenThread(a.cfg.ConversationDir(f.Name()), f.Name())
		all, err := of.Summaries()
		if err != nil {
			return nil, err
		}
		for _, one := range all {
			out = append(out, Conversation{one, of.LogID(one.ID)})
		}
	}
	return out, nil
}

func (a *App) conversation(id string) (of *chat.Store, c *chat.Chat, err error) {
	thread, own, ok := strings.Cut(id, "/")
	if !ok || !config.ValidThreadName(thread) {
		return nil, nil, fmt.Errorf("%q is not the id of a conversation; they look like chat/20261224-093015, and -conversations lists them", id)
	}
	of = chat.OpenThread(a.cfg.ConversationDir(thread), thread)
	c, err = of.Load(own)
	return of, c, err
}

// ConversationText is what was said in a conversation, without what the tools did.
func (a *App) ConversationText(id string) (string, error) {
	_, c, err := a.conversation(id)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Conversation %s, begun on %s, last used on %s\n", id, a.ShowTime(c.Started), a.ShowTime(c.Updated))
	for _, m := range c.Messages {
		switch {
		case m.Role == llm.RoleUser:
			b.WriteString("\n" + m.Content + "\n")
		case m.Role == llm.RoleAssistant && m.Content != "":
			b.WriteString("\nigor: " + m.Content + "\n")
		}
	}
	return b.String(), nil
}

// DeleteConversation removes a conversation with its session logs and the records of its
// tasks, which hold the same.
func (a *App) DeleteConversation(id string) (logs int, err error) {
	of, c, err := a.conversation(id)
	if err != nil {
		return 0, err
	}
	thread, _, _ := strings.Cut(id, "/")
	if err := a.tasks.ForgetMessages(thread, c.Rule, c.Conversation); err != nil {
		return 0, err
	}
	return of.Delete(c.ID, a.cfg.LogDir)
}

// -----------------------------------------------------------------------------
// Tasks and schedules
// -----------------------------------------------------------------------------

// ErrDeclined means the user was asked to approve something and did not.
var ErrDeclined = agent.ErrDeclined

// TaskListing describes the schedules and recent tasks as text.
func (a *App) TaskListing() string { return a.tasks.Listing() }

// TaskDetails describes one task or schedule in full, by id. If its plugin is
// not the version that was approved, that includes what is different.
//
// The name of a thread stands for the record of its plugin.
func (a *App) TaskDetails(id string) (string, error) {
	if th, ok := a.tasks.Thread(id); ok {
		id = th.Main.ID
	}
	text, err := a.tasks.Details(id)
	if err != nil {
		return "", err
	}
	return text + a.differences(id), nil
}

// differences reads the plugin of a schedule, or of a one-off that waits or was
// not run, and compares it with what was approved. It runs nothing.
func (a *App) differences(id string) string {
	var work tasks.Work
	var fingerprint string
	var known []tasks.Change
	var approved []commands.Approved
	if sch, err := a.tasks.Schedule(id); err == nil {
		work, fingerprint, known, approved = sch.Work, sch.Yours(), sch.Changes, sch.Commands
		if sch.Accepted != nil {
			known = append(known, sch.Accepted.Changes...)
		}
	} else if t, err := a.tasks.Task(id); err == nil && t.Accepted != nil {
		return a.accepted(t)
	} else if t, err := a.tasks.Task(id); err == nil && (t.Waiting() || len(t.Changes) > 0) {
		work, fingerprint, known, approved = t.Work, t.Fingerprint, t.Changes, t.Commands
	}
	if t, err := a.tasks.Task(id); err == nil && fingerprint == "" && t.Status == tasks.Failed && len(t.Commands) > 0 {
		// It may not have run because a command it uses was changed.
		if v, ok := a.tasks.Approved(t.Fingerprint); ok {
			if sb, err := sandbox.New(a.cfg); err == nil {
				defer sb.Close()
				if news := agent.CommandChanges(sb, t.Commands, v); news != "" {
					return "\n" + news
				}
			}
		}
	}
	if work.Kind != tasks.KindPlugin || fingerprint == "" || fingerprint == "builtin" {
		return ""
	}
	sb, err := sandbox.New(a.cfg)
	if err != nil {
		return ""
	}
	defer sb.Close()
	look := review.Look(a.tasks, sb, id, work.Plugin, fingerprint, known)
	news := agent.CommandChanges(sb, approved, look.Now())
	if news != "" {
		news = "\n" + news
	}
	if !look.Same(fingerprint) {
		return news + "\n" + look.Text(review.AllLines)
	}
	if len(known) > 0 {
		return news + "\nThe plugin is now the version you approved again.\n"
	}
	return news
}

// accepted shows what a one-off task ran in place of what was approved. The
// files may have changed since, so it goes by the copies.
func (a *App) accepted(t *tasks.Task) string {
	ran, ok := a.tasks.Approved(t.Fingerprint)
	sb, err := sandbox.New(a.cfg)
	if !ok || err != nil {
		return ""
	}
	defer sb.Close()
	look := review.LookAt(a.tasks, sb, t.ID, ran, t.Accepted.Yours, nil)
	look.Changes = t.Accepted.Changes
	return "\n" + look.Text(review.AllLines)
}

// Cancel stops a task or removes a schedule, and says what it did.
func (a *App) Cancel(id string) (string, error) { return a.tasks.Cancel(id) }

// ResumeSchedule sets a paused schedule going again, and says when it runs next.
// If its plugin is not the version that was approved, the approver is asked
// first and ErrDeclined is returned if they refuse. It may be called while a
// chat is in the middle of a turn.
//
// For a record of a thread, it starts the thread.
func (a *App) ResumeSchedule(ctx context.Context, id string) (string, error) {
	if sch, err := a.tasks.Schedule(id); err == nil && sch.Thread != "" {
		return a.StartThread(ctx, sch.Thread)
	}
	w, err := a.openTools(a.cfg)
	if err != nil {
		return "", err
	}
	defer w.sandbox.Close()
	return agent.ResumeSchedule(ctx, a.taskOptions(a.cfg), w.plugins, id)
}

// StartThread has a thread in the config run from now on, and says what that means. The
// approver is asked about a plugin of it that is new or was changed. ErrDeclined is
// returned if they refuse. It may be called while a chat is in the middle of a turn.
func (a *App) StartThread(ctx context.Context, name string) (string, error) {
	conf, ok := a.cfg.Threads.Find(name)
	if !ok {
		names := "there are none in it"
		if len(a.cfg.Threads) > 0 {
			names = "those in it are: " + strings.Join(a.cfg.Threads.Names(), ", ")
		}
		return "", fmt.Errorf("the config has no thread named %q; %s", tasks.OneLine(name, 64), names)
	}
	// igor-server need not have seen it yet.
	if _, err := a.tasks.SyncThread(conf); err != nil {
		return "", err
	}
	w, err := a.openTools(a.cfg)
	if err != nil {
		return "", err
	}
	defer w.sandbox.Close()
	return agent.StartThread(ctx, a.taskOptions(a.cfg), w.plugins, name)
}

// StopThread stops a thread until the user starts it again.
func (a *App) StopThread(name string) (string, error) { return a.tasks.StopThread(name) }

// ApproveSecrets shows the user a plugin that uses secrets and asks whether it may.
// It runs nothing. ErrDeclined is returned if they refuse.
func (a *App) ApproveSecrets(ctx context.Context, plugin string) (string, error) {
	w, err := a.openTools(a.cfg)
	if err != nil {
		return "", err
	}
	defer w.sandbox.Close()
	return agent.ApproveSecrets(ctx, a.taskOptions(a.cfg), w.plugins, plugin)
}

// ServerKnows tells the user that a running server may have an older config.
const ServerKnows = agent.ServerKnows

// SetTaskNotify has the outcome of a schedule or task sent to another destination,
// through another notification plugin, or nowhere with "none", and says what that means. The user is
// asked if the plugin uses a secret that they have not approved.
func (a *App) SetTaskNotify(ctx context.Context, id, plugin string) (string, error) {
	w, err := a.openWorkbench(a.cfg)
	if err != nil {
		return "", err
	}
	defer w.sandbox.Close()
	return agent.SetNotify(ctx, a.taskOptions(a.cfg), w.plugins, id, plugin)
}

// SetTaskTimeLimit changes how long the runs of a schedule may take, or that of a task
// that has not started, and says what that means.
func (a *App) SetTaskTimeLimit(id, limit string) (string, error) {
	return agent.SetTimeLimit(a.taskOptions(a.cfg), id, limit)
}

// TestNotify sends a test message to a destination, or through a notification plugin
// that is named itself, and returns what the
// plugin answered. The user is asked first if it uses a secret that they have not
// approved.
func (a *App) TestNotify(ctx context.Context, name string) (string, error) {
	w, err := a.openWorkbench(a.cfg)
	if err != nil {
		return "", err
	}
	defer w.sandbox.Close()
	how := "through"
	if _, ok := a.cfg.Destinations.Find(name); ok {
		how = "to"
	}
	return w.plugins.Notify(ctx, name, plugin.Notice{
		Title: "Test from igor", Text: "If you can read this, notifications " + how + " " + name + " work.",
		Status: plugin.NoticeMessage, Time: a.tasks.Now(),
	})
}

// PluginLog returns what a plugin has logged, or "" if that is nothing.
func (a *App) PluginLog(plugin string) (string, error) {
	dir := a.cfg.PluginLogDir()
	if dir == "" {
		return "", errors.New("logging is turned off by log_dir in the config, so plugins keep no logs")
	}
	return pluginlog.Read(dir, plugin)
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

// Thread is a thread of the config with how it is doing in words.
type Thread struct {
	*tasks.Thread
	How, Counts string
	Connected   string // or empty
}

// Overview is how everything stands at one moment.
type Overview struct {
	Chats     []chat.Summary
	Tasks     []*tasks.Task // newest first
	Schedules []Schedule    // oldest first
	Threads   []Thread      // by name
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
	for _, th := range a.tasks.Threads() {
		o.Threads = append(o.Threads, Thread{th, a.tasks.How(th, true), a.tasks.Counts(th), a.tasks.Connected(th)})
	}
	for _, sch := range a.tasks.Schedules() {
		if sch.Thread != "" {
			continue
		}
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
