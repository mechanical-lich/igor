package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/safetext"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// TaskOptions is what the task tools need from the program they run in.
type TaskOptions struct {
	Store  *tasks.Store
	Limits config.Tasks
	// ServerRunning reports whether an igor-server is there to do the work.
	ServerRunning func() bool
	// Confirm shows the user a question and reports whether they said yes.
	// It returns ErrNobodyToAsk if there is no user to answer. Nil means the
	// same.
	Confirm func(ctx context.Context, question string) (bool, error)
	// Seen is how far the user had been told what happened when this chat
	// began. whats_new reports from there, so it can answer questions about
	// what the user was shown at the start.
	Seen tasks.Seen
}

// ErrNobodyToAsk is returned by a Confirm callback when igor is running
// without a user at the prompt.
var ErrNobodyToAsk = errors.New("there is nobody to ask")

// ErrDeclined means the user was asked to approve a schedule and did not.
var ErrDeclined = errors.New("the user was asked and did not approve it")

var taskToolNames = []string{"schedule_plugin", "schedule_prompt", "start_background_task", "list_tasks", "task_status", "cancel_task", "resume_schedule", "whats_new"}

// ReserveTaskTools stops plugins from taking the names of the task tools.
// UseTasks does this by itself. A background task does not have the tools but
// needs the names kept free, or it could write a plugin that works there and
// then fails to load in every chat.
func ReserveTaskTools(plugins *plugin.Registry) {
	for _, name := range taskToolNames {
		plugins.Reserve(name)
	}
}

type taskTools struct {
	TaskOptions
	plugins *plugin.Registry
}

// UseTasks gives the model the tools to schedule plugins, queue background
// tasks and see how they are going. They only write and read files in the
// tasks folder; igor-server does the work.
func (a *Agent) UseTasks(opts TaskOptions) {
	t := &taskTools{TaskOptions: opts, plugins: a.plugins}
	a.AddToSystemPrompt(taskPrompt)

	idParam := func(what string) map[string]any {
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{"type": "string", "description": what + ", from list_tasks"},
			},
			"required": []string{"id"},
		}
	}

	// scheduleParams adds the parameters that say when to what is to be run.
	scheduleParams := func(what map[string]any, required string) map[string]any {
		maps.Copy(what, map[string]any{
			"at": map[string]any{"type": "string", "description": `Local time of day to run, such as "08:00"`},
			"days": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
				"description": `Only with at: which days, such as ["mon", "thu"] or ["weekdays"]. Leave out for every day`},
			"every": map[string]any{"type": "string", "description": `Time between runs, such as "30m" or "12h". The first run is that long from now`},
			"title": map[string]any{"type": "string", "description": "A few words saying what this is for"},
		})
		return map[string]any{"type": "object", "properties": what, "required": []string{required, "title"}}
	}

	a.AddTool("schedule_plugin",
		"Run a plugin again and again, with the same arguments each time and without you, until it is cancelled. "+
			"Test the plugin with run_plugin first. Give either at, for a time of day, or every, for a fixed gap; never both.",
		scheduleParams(map[string]any{
			"plugin": map[string]any{"type": "string", "description": "The plugin's tool name"},
			"args":   map[string]any{"type": "object", "description": "The arguments to pass on every run"},
		}, "plugin"), t.schedulePlugin)

	a.AddTool("schedule_prompt",
		"Give a prompt to a new conversation with you again and again, until it is cancelled. Only for recurring work that needs the model each time; "+
			"if a script can do it, use schedule_plugin. Give either at or every, as for schedule_plugin.",
		scheduleParams(map[string]any{
			"prompt": map[string]any{"type": "string", "description": "Complete instructions for one run, which sees nothing of this conversation or of earlier runs"},
		}, "prompt"), t.schedulePrompt)

	a.AddTool("start_background_task",
		"Queue a one-off job for igor-server: a new conversation with you that starts from the prompt and works until it has an answer. "+
			"It cannot see this conversation and cannot ask questions. Read its answer later with task_status.",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt": map[string]any{"type": "string", "description": "Complete instructions for the job, including every file name and detail it needs"},
				"title":  map[string]any{"type": "string", "description": "A few words saying what this is for"},
			},
			"required": []string{"prompt", "title"},
		}, t.startBackgroundTask)

	a.AddTool("list_tasks",
		"List the schedules, with next run and last outcome, and the recent background tasks.",
		map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}},
		func(context.Context, string) (string, error) {
			return t.withServerState(t.Store.Listing()), nil
		})

	a.AddTool("task_status",
		"Show one task or schedule in full, including its result or error.",
		idParam("The id of the task or schedule"),
		func(_ context.Context, args string) (string, error) {
			id, err := stringArg(args, "id")
			if err != nil {
				return "", err
			}
			text, err := t.Store.Details(strings.TrimSpace(id))
			if err != nil {
				return "", hintID(err)
			}
			return t.withServerState(text), nil
		})

	a.AddTool("whats_new",
		"Tell what happened while the user was away: schedules that ran or failed, background tasks that finished, and paused schedules.",
		map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}},
		func(context.Context, string) (string, error) {
			inbox, err := t.Store.Inbox(t.Seen)
			if err != nil {
				return "", err
			}
			text := inbox.Text()
			if inbox.Empty() {
				text = "Nothing has run or finished since the user was last told, and no schedule is paused."
			}
			return t.withServerState(text), nil
		})

	a.AddTool("cancel_task",
		"Cancel a queued or running task, or remove a schedule so that it never runs again. Use this only when the user asks for it, or to replace a schedule they asked you to change.",
		idParam("The id of the task or schedule"),
		func(_ context.Context, args string) (string, error) {
			id, err := stringArg(args, "id")
			if err != nil {
				return "", err
			}
			said, err := t.Store.Cancel(strings.TrimSpace(id))
			if err != nil {
				return "", hintID(err)
			}
			return t.withServerState(said), nil
		})

	a.AddTool("resume_schedule",
		"Set a paused schedule going again, or accept the new version of a scheduled plugin after editing it. "+
			"If the plugin changed, the user may be asked to approve it. Fix and test the plugin first. Use this only when the user wants the schedule to carry on.",
		idParam("The id of the schedule"),
		func(ctx context.Context, args string) (string, error) {
			id, err := stringArg(args, "id")
			if err != nil {
				return "", err
			}
			id = strings.TrimSpace(id)
			if _, err := t.Store.Schedule(id); err != nil {
				return "", hintID(err)
			}
			said, err := ResumeSchedule(ctx, t.TaskOptions, t.plugins, id)
			if err != nil {
				return "", err
			}
			return t.withServerState(said), nil
		})
}

// ResumeSchedule sets a paused schedule going again, or accepts an edited
// plugin for one that is still active. If the plugin is not the version that
// was approved, the user is asked again, because it is new code that will run
// unattended. The chat's tool and the igor command both use this.
func ResumeSchedule(ctx context.Context, opts TaskOptions, plugins *plugin.Registry, id string) (string, error) {
	t := &taskTools{TaskOptions: opts, plugins: plugins}
	sch, err := t.Store.Schedule(id)
	if err != nil {
		return "", err
	}
	if err := sch.Work.Validate(); err != nil {
		return "", fmt.Errorf("the file of schedule %s has a mistake in it: %w", id, err)
	}
	next, err := sch.Upcoming(t.Store.Now())
	if err != nil {
		return "", fmt.Errorf("the file of schedule %s has a mistake in it: %w", id, err)
	}

	fingerprint := sch.Fingerprint
	changed := false
	if sch.Kind == tasks.KindPlugin {
		tool, ok := plugins.Lookup(sch.Plugin)
		if !ok {
			return "", fmt.Errorf("the plugin %s does not exist or fails to load; put it right first, or cancel the schedule", sch.Plugin)
		}
		_, given, err := objectArg(sch.Args)
		if err != nil {
			return "", err
		}
		if err := checkRequired(tool, given); err != nil {
			return "", fmt.Errorf("%w. The arguments of a schedule cannot be changed, so cancel it and make a new one", err)
		}
		fingerprint = tool.Fingerprint()
		changed = fingerprint != sch.Fingerprint
		if changed && t.Limits.ConfirmSchedules {
			intro := "igor wants to resume a recurring job. Its plugin is not the version you approved before:"
			if err := t.approve(ctx, pluginQuestion(intro, tool, &sch.Work, t.when(sch.Timing, "Next run", next)), "the schedule was not resumed: "); err != nil {
				return "", err
			}
		}
	}
	if !sch.Paused && !changed {
		unchanged := ""
		if sch.Kind == tasks.KindPlugin {
			unchanged = " and its plugin has not changed"
		}
		return "", fmt.Errorf("schedule %s is not paused%s, so there is nothing to resume", id, unchanged)
	}
	if sch, err = t.Store.Resume(id, fingerprint); err != nil {
		return "", err
	}
	return fmt.Sprintf("Schedule %s is active. Its next run is at %s.", id, t.Store.Show(sch.NextRun)), nil
}

// checkRequired reports an argument the plugin needs that is not there.
func checkRequired(tool *plugin.Tool, given map[string]json.RawMessage) error {
	for _, p := range tool.Params {
		if _, ok := given[p.Name]; p.Required && !ok {
			return fmt.Errorf("%s needs the argument %q, so every scheduled run would fail", tool.Name, p.Name)
		}
	}
	return nil
}

func hintID(err error) error {
	return fmt.Errorf("%w; list_tasks shows the ids", err)
}

// withServerState adds whether anything is there to do the work. Without it
// the model would tell the user a job is under way when nothing will happen.
func (t *taskTools) withServerState(text string) string {
	return strings.TrimRight(text, "\n") + "\n\n" + serverState(t.ServerRunning(), t.Limits,
		"until the user starts it with the igor-server command.")
}

// ServerState tells the user in a sentence whether igor-server is running and
// what that means.
func ServerState(running bool, limits config.Tasks) string {
	return serverState(running, limits, "until you start it. To do that, run igor-server in another terminal.")
}

// serverState is worded for its reader by until, which finishes the sentence
// saying that nothing will run.
func serverState(running bool, limits config.Tasks, until string) string {
	if running {
		state := "igor-server is running."
		if limits.ChatIdleSeconds > 0 {
			state += fmt.Sprintf(" Prompts, scheduled or not, start only when no chat has been used for %s; scheduled plugins run regardless.",
				time.Duration(limits.ChatIdleSeconds)*time.Second)
		}
		return state
	}
	return "igor-server is NOT running, so no task or schedule will run " + until
}

func (t *taskTools) schedulePlugin(ctx context.Context, raw string) (string, error) {
	var req struct {
		Plugin string          `json:"plugin"`
		Args   json.RawMessage `json:"args"`
		Title  string          `json:"title"`
		tasks.Timing
	}
	if err := decodeArgs(raw, &req); err != nil {
		return "", err
	}
	if req.Plugin == "" {
		return "", errors.New(`missing required argument "plugin"`)
	}
	timing, err := t.checkTiming(req.Timing, t.Limits.MinIntervalSeconds, "")
	if err != nil {
		return "", err
	}

	tool, ok := t.plugins.Lookup(req.Plugin)
	if !ok {
		return "", fmt.Errorf("there is no plugin named %q to schedule; write it first and run it once with run_plugin", req.Plugin)
	}
	args, given, err := objectArg(req.Args)
	if err != nil {
		return "", err
	}
	if err := checkRequired(tool, given); err != nil {
		return "", fmt.Errorf("%w; put it in args", err)
	}

	work := tasks.Work{Kind: tasks.KindPlugin, Title: tasks.OneLine(req.Title, 80), Plugin: tool.Name, Args: args}
	return t.schedule(ctx, work, timing, tool.Fingerprint(), func(when string) string {
		intro := "igor wants to set up a recurring job:"
		if timing.Every != "" {
			intro = "igor wants to set up a recurring job, starting one interval from now:"
		}
		return pluginQuestion(intro, tool, &work, when)
	})
}

func (t *taskTools) schedulePrompt(ctx context.Context, raw string) (string, error) {
	var req struct {
		Prompt string `json:"prompt"`
		Title  string `json:"title"`
		tasks.Timing
	}
	if err := decodeArgs(raw, &req); err != nil {
		return "", err
	}
	// Cleaned before it is saved and not just before it is shown, so that what
	// the user approves is exactly what will be sent.
	prompt := strings.TrimSpace(safetext.Clean(req.Prompt))
	if prompt == "" {
		return "", errors.New(`missing required argument "prompt"`)
	}
	timing, err := t.checkTiming(req.Timing, t.Limits.MinPromptIntervalSeconds, " for a prompt, which keeps the model server busy each time")
	if err != nil {
		return "", err
	}
	work := tasks.Work{Kind: tasks.KindPrompt, Title: tasks.OneLine(req.Title, 80), Prompt: prompt}
	return t.schedule(ctx, work, timing, "", func(when string) string { return promptQuestion(&work, when) })
}

// checkTiming puts the timing from a call in its standard form. least is the
// shortest interval allowed, in seconds, and what says what that is for.
func (t *taskTools) checkTiming(timing tasks.Timing, least int, what string) (tasks.Timing, error) {
	timing, err := timing.Normal()
	// A time of day comes round once a day at most, so it is never too often.
	if err != nil || timing.Every == "" {
		return timing, err
	}
	gap, err := tasks.ParseInterval(timing.Every)
	if err != nil {
		return timing, err
	}
	if shortest := time.Duration(least) * time.Second; gap < shortest {
		return timing, fmt.Errorf("every %s is too often%s; the shortest interval allowed is %s", timing.Every, what, shortest)
	}
	return timing, nil
}

// schedule asks the user to approve a schedule, if the config says so, and
// creates it. question words the question around the lines saying when it runs.
func (t *taskTools) schedule(ctx context.Context, work tasks.Work, timing tasks.Timing, fingerprint string, question func(when string) string) (string, error) {
	// Checked again when the schedule is saved, but there is no point asking
	// the user about something that cannot be done.
	if n := len(t.Store.Schedules()); n >= t.Limits.MaxSchedules {
		return "", fmt.Errorf("there are already %d schedules and the limit is %d; ask the user which one to cancel", n, t.Limits.MaxSchedules)
	}
	if t.Limits.ConfirmSchedules {
		now := t.Store.Now()
		first, err := timing.Next(now, now)
		if err != nil {
			return "", err
		}
		if err := t.approve(ctx, question(t.when(timing, "First run", first)), "the schedule was not created: "); err != nil {
			return "", err
		}
	}
	sch, err := t.Store.AddSchedule(work, timing, fingerprint, t.Limits.MaxSchedules)
	if err != nil {
		return "", err
	}
	what := "the prompt"
	if work.Kind == tasks.KindPlugin {
		what = work.Plugin
	}
	return t.withServerState(fmt.Sprintf("Scheduled %s to run %s, as %s. The first run is at %s.",
		what, sch.InWords(), sch.ID, t.Store.Show(sch.NextRun))), nil
}

// when is the part of a question that says how often and from when.
func (t *taskTools) when(timing tasks.Timing, label string, run time.Time) string {
	return fmt.Sprintf("  How often:  %s\n  %-10s  %s", timing.InWords(), label+":", t.Store.Show(run))
}

const keepsRunning = "It will keep running after this chat ends, whenever igor-server is running, until it is cancelled."

// pluginQuestion asks about running a plugin. The plugin, its arguments and the
// times come before the title, which is only the model's own description of
// them.
func pluginQuestion(intro string, tool *plugin.Tool, work *tasks.Work, when string) string {
	source := "a tool built into igor"
	if tool.File != "" {
		source = "the script " + tasks.OneLine(tool.File, 200) + " in the workspace"
	}
	return fmt.Sprintf(`%s
  Runs:       %s (%s)
  Arguments:  %s
%s
  Purpose:    %s
%s`, intro, tool.Name, source, work.ArgsText(), when, work.Title, keepsRunning)
}

// promptQuestion asks about giving the model a prompt. Unlike a plugin, what
// each run will do cannot be known, so it says what a run is able to do. The
// prompt is marked off line by line, so that nothing in it can pass for igor's
// own words.
func promptQuestion(work *tasks.Work, when string) string {
	return fmt.Sprintf(`igor wants to give the model a prompt again and again, with nobody watching:
%s
  Purpose:    %s
Each run starts a new conversation with the model and lets it use igor's tools without asking you: it can change files in the workspace, write and run plugins, and use the network as far as your settings allow. It sees nothing of this chat, and it uses the model server every time.
The whole prompt:
  | %s
%s`, when, work.Title, strings.ReplaceAll(work.Prompt, "\n", "\n  | "), keepsRunning)
}

// approve asks the user a question about a schedule. refused opens the error if
// the answer is not a yes.
func (t *taskTools) approve(ctx context.Context, question, refused string) error {
	err := ErrNobodyToAsk
	approved := false
	if t.Confirm != nil {
		approved, err = t.Confirm(ctx, question)
	}
	switch {
	case errors.Is(err, ErrNobodyToAsk):
		return errors.New(refused + "a recurring schedule needs the user's approval, and igor is running a single prompt with nobody there to give it. " +
			"Do not try again. Tell the user to ask for this in an interactive chat, or to set tasks.confirm_schedules to false in the config file")
	case err != nil:
		return fmt.Errorf(refused+"%w", err)
	case !approved:
		return fmt.Errorf(refused+"%w. Do not try again unless they ask you to", ErrDeclined)
	}
	return nil
}

func (t *taskTools) startBackgroundTask(_ context.Context, raw string) (string, error) {
	prompt, err := stringArg(raw, "prompt")
	if err != nil {
		return "", err
	}
	title, _ := stringArg(raw, "title") // a missing title is not worth failing for
	task, err := t.Store.EnqueueBackground(tasks.Work{Kind: tasks.KindPrompt, Title: tasks.OneLine(title, 80), Prompt: prompt}, t.Limits.MaxQueued)
	if err != nil {
		return "", err
	}
	return t.withServerState(fmt.Sprintf("Queued as %s. It runs after any tasks ahead of it; see how it is going with task_status.", task.ID)), nil
}

func decodeArgs(raw string, into any) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), into); err != nil {
		return fmt.Errorf("the arguments are not right: %v", err)
	}
	return nil
}

// objectArg reads an argument that holds a JSON object, which some models
// send as a string containing the JSON instead.
func objectArg(raw json.RawMessage) (text json.RawMessage, fields map[string]json.RawMessage, err error) {
	var quoted string
	if json.Unmarshal(raw, &quoted) == nil && len(raw) > 0 && raw[0] == '"' {
		raw = json.RawMessage(quoted)
	}
	if s := strings.TrimSpace(string(raw)); s == "" || s == "null" {
		return nil, nil, nil
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, nil, errors.New(`"args" must be a JSON object, such as {"path": "data.csv"}`)
	}
	return raw, fields, nil
}
