package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	// Ask is Confirm for a schedule whose plugin was changed, where the user can
	// also have the approved version put back. Nil means they are not offered
	// that, and Confirm is used.
	Ask func(ctx context.Context, q Question) (Answer, error)
	// Profile is the model profile this chat uses, which the prompts it sets up
	// run on too. It is nil if the config has none.
	Profile *config.Target
	// Profiles are all there are, for the model to choose from.
	Profiles []ProfileInfo
	// Roles are all there are, with the default. The one of a chat is that of its plugins.
	Roles []config.Role
	// Target returns where a profile leads now. MayMove reports whether work may
	// go from one server to another without asking. Both may be nil.
	Target  func(profile string) (*config.Target, error)
	MayMove func(from, to string) bool
	// Seen is how far the user had been told what happened when this chat
	// began. whats_new reports from there, so it can answer questions about
	// what the user was shown at the start.
	Seen tasks.Seen
}

// ProfileInfo is what the model is told about a model profile.
type ProfileInfo struct {
	Name, Description string
	WritesPlugins     bool
}

// ErrNobodyToAsk is returned by a Confirm callback when igor is running
// without a user at the prompt.
var ErrNobodyToAsk = errors.New("there is nobody to ask")

// ErrDeclined means the user was asked to approve a schedule and did not.
var ErrDeclined = errors.New("the user was asked and did not approve it")

var taskToolNames = []string{"schedule_plugin", "schedule_prompt", "start_background_task", "list_tasks", "task_status", "cancel_task", "resume_schedule", "whats_new"}

// TaskToolNames lists the tools that UseTasks adds.
func TaskToolNames() []string { return slices.Clone(taskToolNames) }

// ReserveTaskTools stops plugins from taking the names of the task tools, in a
// chat and in a background task alike. Each has some that the other does not,
// and a plugin with one of those names would work in one place and fail to load
// in the other. UseTasks does this by itself.
func ReserveTaskTools(plugins *plugin.Registry) {
	for _, name := range append(TaskToolNames(), previousRunsTool) {
		plugins.Reserve(name)
	}
}

type taskTools struct {
	TaskOptions
	plugins *plugin.Registry
	// noWriting is set if the model may not write plugins.
	noWriting bool
	told      told // of the chat that has the tools; empty if it is the user who does this
}

// UseTasks gives the model the tools to schedule plugins, queue background
// tasks and see how they are going. They only write and read files in the
// tasks folder; igor-server does the work.
func (a *Agent) UseTasks(opts TaskOptions) {
	is := a.told()
	t := &taskTools{TaskOptions: opts, plugins: a.plugins, noWriting: a.noWriting, told: is}
	ReserveTaskTools(a.plugins)
	a.AddToSystemPrompt(taskPrompt(is))
	a.AddToSystemPrompt(commandsTaskPrompt(is))
	a.AddToSystemPrompt(notifyPrompt(is, opts.Limits))

	idParam := func(what string) map[string]any {
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{"type": "string", "description": what + fit("[[list_tasks|, from list_tasks]]", is.has)},
			},
			"required": []string{"id"},
		}
	}

	a.AddTool("schedule_plugin",
		"Run a plugin later: once, or again and again until it is cancelled. It runs without you, with the same arguments each time. "+
			"With summarize, a model then words a report on what the plugin returned. "+
			fit("Test the plugin[[run_plugin| with run_plugin]] first. Give", is.has)+" exactly one of once, at and every.",
		t.withNotify(t.withSummaryProfile(scheduleParams(map[string]any{
			"plugin":     map[string]any{"type": "string", "description": "The plugin's tool name"},
			"args":       map[string]any{"type": "object", "description": "The arguments to pass on every run"},
			"summarize":  map[string]any{"type": "string", "description": `Only if the user wants the output put into words: what to say, such as "Say in three lines what changed in disk use since last time". The model gets this, the plugin's output and its previous summary, and no tools`},
			"time_limit": timeLimitParam(t.Limits),
		}, "plugin"))), t.schedulePlugin)

	a.AddTool("schedule_prompt",
		"Give a prompt to a new conversation with you later: once, or again and again until it is cancelled. Only for work where the model must decide what to look at, or write something fresh"+
			fit("[[schedule_plugin|; if a script can do it or collect the data for it, use schedule_plugin]]. Give", is.has)+" exactly one of once, at and every.",
		t.withNotify(t.withRole(t.withProfile(scheduleParams(map[string]any{
			"prompt": map[string]any{"type": "string", "description": "Complete instructions for one run, which sees nothing of this conversation. If it should differ from or build on earlier runs, tell it to call previous_runs first"},
		}, "prompt")))), t.schedulePrompt)

	a.AddTool("start_background_task",
		"Queue a one-off job for igor-server: a new conversation with you that starts from the prompt and works until it has an answer. "+
			fit("It cannot see this conversation and cannot ask questions.[[task_status| Read its answer later with task_status.]]", is.has),
		t.withNotify(t.withRole(t.withProfile(map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt": map[string]any{"type": "string", "description": "Complete instructions for the job, including every file name and detail it needs"},
				"title":  map[string]any{"type": "string", "description": "A few words saying what this is for"},
			},
			"required": []string{"prompt", "title"},
		}))), t.startBackgroundTask)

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
			text, err := t.Store.DetailsForModel(strings.TrimSpace(id))
			if err != nil {
				return "", t.hintID(err)
			}
			return t.withServerState(text), nil
		})

	a.AddTool("whats_new",
		"Read the user's inbox, which tells what happened while they were away: schedules that ran or failed, background tasks that finished, and paused schedules.",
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
				return "", t.hintID(err)
			}
			return t.withServerState(said), nil
		})

	a.AddTool("resume_schedule",
		"Set a paused schedule going again, or accept the new version of a scheduled plugin after editing it. "+
			"If the plugin changed, the user is shown what changed and may approve it, refuse, or have the version they approved before put back over your changes. Fix and test the plugin first. Use this only when the user wants the schedule to carry on.",
		idParam("The id of the schedule"),
		func(ctx context.Context, args string) (string, error) {
			id, err := stringArg(args, "id")
			if err != nil {
				return "", err
			}
			id = strings.TrimSpace(id)
			if sch, err := t.Store.Schedule(id); err != nil {
				return "", t.hintID(err)
			} else if sch.Thread != "" {
				return "", fmt.Errorf("%s belongs to the thread %s in the user's config, and only they can start or approve it. They look at it and decide with: %s", id, sch.Thread, sch.ToResume())
			} else if err := t.mayResume(sch); err != nil {
				return "", err
			}
			said, err := ResumeSchedule(ctx, t.TaskOptions, t.plugins, id)
			if err != nil {
				return "", err
			}
			return t.withServerState(said), nil
		})
}

// CheckArgs reports what keeps a plugin from being run with these arguments.
func CheckArgs(tool *plugin.Tool, args json.RawMessage) error {
	_, given, err := objectArg(args)
	if err != nil {
		return err
	}
	return checkRequired(tool, given)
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

func (t *taskTools) hintID(err error) error {
	if !t.told.has("list_tasks") {
		return err
	}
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
			state += fmt.Sprintf(" Prompts, scheduled or not, and summaries start only when no chat has been used for %s; scheduled plugins run regardless.",
				time.Duration(limits.ChatIdleSeconds)*time.Second)
		}
		return state
	}
	return "igor-server is NOT running, so no task or schedule will run " + until
}

func (t *taskTools) schedulePlugin(ctx context.Context, raw string) (string, error) {
	var req struct {
		Plugin    string          `json:"plugin"`
		Args      json.RawMessage `json:"args"`
		Title     string          `json:"title"`
		Summarize string          `json:"summarize"`
		Profile   string          `json:"profile"`
		Notify    string          `json:"notify"`
		TimeLimit string          `json:"time_limit"`
		timingArgs
	}
	if err := decodeArgs(raw, &req); err != nil {
		return "", err
	}
	if req.Plugin == "" {
		return "", errors.New(`missing required argument "plugin"`)
	}
	summarize := strings.TrimSpace(safetext.Clean(req.Summarize)) // as the user will see it
	least, what := t.Limits.MinIntervalSeconds, ""
	if summarize != "" {
		least, what = max(least, t.Limits.MinPromptIntervalSeconds), " with a summary, which uses the model server each time"
	}
	p, err := t.plan(req.timingArgs, least, what)
	if err != nil {
		return "", err
	}

	limit, err := chooseTimeLimit(t.Limits, req.TimeLimit)
	if err != nil {
		return "", fmt.Errorf("the schedule was not created: %w", err)
	}

	tool, ok := t.plugins.Lookup(req.Plugin)
	if !ok {
		if err := t.plugins.NotInRole(req.Plugin); err != nil {
			return "", fmt.Errorf("the schedule was not created: %w", err)
		}
		if t.noWriting {
			return "", fmt.Errorf("there is no plugin named %q to schedule, and you cannot write one; tell the user", req.Plugin)
		}
		return "", fmt.Errorf("there is no plugin named %q to schedule; write it first and run it once with run_plugin", req.Plugin)
	}
	if tool.Replier {
		return "", fmt.Errorf("the schedule was not created: %w", plugin.OnlyForReplies(tool.Name))
	}
	args, given, err := objectArg(req.Args)
	if err != nil {
		return "", err
	}
	if err := checkRequired(tool, given); err != nil {
		return "", fmt.Errorf("%w; put it in args", err)
	}

	if tool.Notifier {
		if err := t.checkMessage(tool, args); err != nil {
			return "", fmt.Errorf("the schedule was not created: %w", err)
		}
		if strings.TrimSpace(req.Notify) == "" {
			req.Notify = config.NoNotify // it sends something itself
		}
	}
	work := tasks.Work{Kind: tasks.KindPlugin, Title: tasks.OneLine(req.Title, 80), Plugin: tool.Name, Args: args, Summarize: summarize, Notify: req.Notify, TimeLimit: limit}
	moves, err := t.summaryProfile(ctx, &work, req.Profile)
	if err != nil {
		return "", err
	}
	return t.schedule(ctx, work, p, t.plugins.WithCommands(tool.Version()), func(when string) string {
		secrets := secretLines(t.plugins, tool.Secrets())
		when = messageLine(t.plugins.Destinations(), &work) + secrets + commandLines(t.plugins, tool.Commands()) + when + secretsNote(secrets, &work)
		intro := "igor wants to set up a recurring job:"
		switch {
		case !p.once.IsZero():
			intro = "igor wants to run a job later, once:"
		case p.startNow:
			intro = "igor wants to set up a recurring job, starting at once:"
		case p.timing.Every != "":
			intro = "igor wants to set up a recurring job, starting one interval from now:"
		}
		if moves {
			when += summaryMoves
		}
		return pluginQuestion(intro, tool.Name, tool.File, &work, when, p.afterwards())
	})
}

// checkMessage returns what is wrong with where the arguments of a notification plugin
// that is itself scheduled say it is to send. They are checked again on each run.
func (t *taskTools) checkMessage(tool *plugin.Tool, args json.RawMessage) error {
	given := map[string]any{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &given); err != nil {
			return err
		}
	}
	_, err := t.plugins.MessageTo(tool, given)
	return err
}

func (t *taskTools) schedulePrompt(ctx context.Context, raw string) (string, error) {
	var req struct {
		Prompt  string `json:"prompt"`
		Title   string `json:"title"`
		Profile string `json:"profile"`
		Role    string `json:"role"`
		Notify  string `json:"notify"`
		timingArgs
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
	p, err := t.plan(req.timingArgs, t.Limits.MinPromptIntervalSeconds, " for a prompt, which keeps the model server busy each time")
	if err != nil {
		return "", err
	}
	role, err := t.chooseRole(req.Role)
	if err != nil {
		return "", err
	}
	profile, moves, err := t.chooseProfile(role.profileFor(req.Profile))
	if err != nil {
		return "", err
	}
	work := tasks.Work{Kind: tasks.KindPrompt, Title: tasks.OneLine(req.Title, 80), Prompt: prompt, Profile: profile, InRole: role.record(), Notify: req.Notify}
	if moves && !t.Limits.ConfirmSchedules && !role.asks {
		// Otherwise the question about the schedule says so as well.
		if err := t.approveServer(ctx, &work, "the schedule was not created: "); err != nil {
			return "", err
		}
	}
	return t.scheduleIf(ctx, work, p, plugin.Version{}, t.Limits.ConfirmSchedules || role.asks, func(when string) string {
		return promptQuestion(&work, when, p, moves, unattendedCommands(t.plugins), role)
	})
}

// schedule asks the user to approve a plan, if the config says so, and puts it
// in place. question words the question around the lines saying when it runs.
func (t *taskTools) schedule(ctx context.Context, work tasks.Work, p plan, approved plugin.Version, question func(when string) string) (string, error) {
	return t.scheduleIf(ctx, work, p, approved, t.Limits.ConfirmSchedules, question)
}

// scheduleIf is schedule, with whether to ask the user.
func (t *taskTools) scheduleIf(ctx context.Context, work tasks.Work, p plan, approved plugin.Version, ask bool, question func(when string) string) (string, error) {
	// Checked again when the schedule is saved, but there is no point asking
	// the user about something that cannot be done.
	if n := t.Store.Pending(); n >= t.Limits.MaxSchedules {
		return "", fmt.Errorf("there are already %d schedules, counting one-offs that have not run yet, and the limit is %d; ask the user which one to cancel", n, t.Limits.MaxSchedules)
	}
	if tool, ok := t.plugins.Lookup(work.Plugin); ok && work.Kind == tasks.KindPlugin {
		if why := t.plugins.Sandbox().Commands().Unusable(tool.Commands()); why != "" {
			return "", errors.New("the schedule was not created: " + why)
		}
		// Asked now, as there will be nobody to ask when it runs.
		if err := t.plugins.CheckSecrets(ctx, tool); err != nil {
			return "", fmt.Errorf("the schedule was not created: %w", err)
		}
	}
	named, to, err := chooseNotify(ctx, t.plugins, t.Limits, work.Notify)
	if err != nil {
		return "", fmt.Errorf("the schedule was not created: %w", err)
	}
	work.Notify = named
	if ask {
		when, err := p.lines(t.Store)
		if err != nil {
			return "", err
		}
		approve := t.approve
		if !t.Limits.ConfirmSchedules {
			approve = t.approveInRole
		}
		if err := approve(ctx, question(when+t.notifyLines(named, to)), "the schedule was not created: "); err != nil {
			return "", err
		}
	}
	what := "the prompt"
	if work.Kind == tasks.KindPlugin {
		what = work.Plugin
	}
	if !p.once.IsZero() {
		task, err := t.Store.AddOnce(work, p.once, approved, t.Limits.MaxSchedules)
		if err != nil {
			return "", err
		}
		return t.scheduled(what, task.ID, t.Store.DueText(task), "It will not run again after that."), nil
	}
	add, first := t.Store.AddSchedule, ""
	if p.startNow {
		add, first = t.Store.StartSchedule, "The first run is due now."
	}
	sch, err := add(work, p.timing, approved, t.Limits.MaxSchedules)
	if err != nil {
		return "", err
	}
	if first == "" {
		first = "The first run is at " + t.Store.Show(sch.NextRun) + "."
	}
	return t.scheduled(what, sch.ID, sch.InWords(), first), nil
}

// pluginQuestion asks about running a plugin. The plugin, its arguments and the
// times come before the title, which is only the model's own description of
// them.
func pluginQuestion(intro, name, file string, work *tasks.Work, when, afterwards string) string {
	source := "a tool built into igor"
	if file != "" {
		source = "the script " + tasks.OneLine(file, 200) + " in the workspace"
	}
	return fmt.Sprintf(`%s
  Runs:       %s (%s)
  Arguments:  %s
%s
  Purpose:    %s
%s`, intro, name, source, work.ArgsText(), when+timeLimitLine(work)+summaryLines(work), work.Title, afterwards)
}

// promptQuestion asks about giving the model a prompt. Unlike a plugin, what
// each run will do cannot be known, so it says what a run is able to do. The
// prompt is marked off line by line, so that nothing in it can pass for igor's
// own words.
func promptQuestion(work *tasks.Work, when string, p plan, moves bool, commands string, role chosenRole) string {
	often, run, use := "again and again", "Each run", "it can look up its own earlier answers, and it uses the model server every time"
	if !p.once.IsZero() {
		often, run, use = "later, once", "The run", "and it uses the model server"
	}
	lines := roleLines(role.Role)
	if lines == "" && role.other {
		lines = "\n  Role:       " + role.Name
	}
	may := "lets it use igor's tools without asking you: it can change files in the workspace, write and run plugins," + commands + " and use the network as far as your settings allow."
	if !role.Whole() {
		may = "lets it use what the role has, which is given above, without asking you."
	}
	when += lines + modelLine(work.Profile)
	if moves {
		when += "\n  NOTE:       that is another model server than this chat uses. The prompt, your notes and whatever it reads, such as files in the workspace, are sent there."
	}
	return fmt.Sprintf(`igor wants to give the model a prompt %s, with nobody watching:
%s
  Purpose:    %s
%s starts a new conversation with the model and %s It sees nothing of this chat, %s.
The whole prompt:
  | %s
%s`, often, when, work.Title, run, may, use, strings.ReplaceAll(work.Prompt, "\n", "\n  | "), p.afterwards())
}

// withProfile adds a parameter for the model profile to a tool, if there is more
// than one to choose from. They are described in it and not in a tool of their
// own, so that the model sees them when it chooses. The list only changes with
// the config, so the prompt that the model server has cached stays good.
func (t *taskTools) withProfile(params map[string]any) map[string]any {
	if len(t.Profiles) < 2 || t.Profile == nil {
		return params
	}
	var names, lines []string
	for _, p := range t.Profiles {
		names = append(names, p.Name)
		about := tasks.OneLine(p.Description, 200)
		if about == "" {
			about = "(no description)"
		}
		if !p.WritesPlugins {
			about += " Cannot write plugins."
		}
		lines = append(lines, p.Name+": "+about)
	}
	params["properties"].(map[string]any)["profile"] = map[string]any{
		"type": "string", "enum": names,
		"description": "Which model does the work. Leave it out to use this chat's own, " + t.Profile.Profile +
			". Give another only if the user asks for it, or if its description clearly fits the job better. " + strings.Join(lines, " | "),
	}
	return params
}

// chooseProfile finds the profile the model asked for, or this chat's if it
// named none. moves is set if that is on another server than this chat, and the
// user has not approved that server in the config.
func (t *taskTools) chooseProfile(name string) (target *config.Target, moves bool, err error) {
	name = strings.TrimSpace(name)
	if name == "" || t.Profile != nil && name == t.Profile.Profile {
		return t.Profile, false, nil
	}
	if t.Profile == nil || t.Target == nil {
		return nil, false, errors.New("there are no model profiles to choose from; leave out profile")
	}
	if target, err = t.Target(name); err != nil {
		return nil, false, err
	}
	return target, t.MayMove == nil || !t.MayMove(t.Profile.BaseURL, target.BaseURL), nil
}

// approveServer asks the user about work that the model wants to have done on
// another model server.
func (t *taskTools) approveServer(ctx context.Context, work *tasks.Work, refused string) error {
	text := fmt.Sprintf(`igor wants to have a prompt carried out on another model server than this chat uses, with nobody watching:
  Purpose:  %s
  Server:   %s
  Profile:  %s
The prompt, your notes and whatever it reads, such as files in the workspace, are sent there.
The whole prompt:
  | %s`, work.Title, work.Profile.BaseURL, tasks.OneLine(work.Profile.Describe(), 200), strings.ReplaceAll(work.Prompt, "\n", "\n  | "))
	if work.Summarized() {
		text = summaryServerQuestion(work)
	}
	approved, err := false, ErrNobodyToAsk
	if t.Ask != nil {
		var answer Answer
		answer, err = t.Ask(ctx, Question{AskServer, text})
		approved = answer == Approve
	} else if t.Confirm != nil {
		approved, err = t.Confirm(ctx, text)
	}
	if errors.Is(err, ErrNobodyToAsk) {
		return fmt.Errorf("%sthe profile %s is on another model server, which needs the user's approval, and there is nobody here to give it. "+
			"Leave out profile to use this chat's model, or tell the user to add the server to approved_servers in the config file", refused, work.Profile.Profile)
	}
	return refusal(approved, err, refused)
}

// modelLine is the part of a question that says which model will do the work.
func modelLine(profile *config.Target) string {
	if profile == nil {
		return ""
	}
	return "\n  Model:      profile " + tasks.OneLine(profile.Describe(), 200)
}

// approve asks the user a question about a schedule. refused opens the error if
// the answer is not a yes.
func (t *taskTools) approve(ctx context.Context, question, refused string) error {
	err := ErrNobodyToAsk
	approved := false
	if t.Confirm != nil {
		approved, err = t.Confirm(ctx, question)
	}
	return refusal(approved, err, refused)
}

// refusal is the error for an answer that is not a yes, and nil for one that is.
func refusal(approved bool, err error, refused string) error {
	switch {
	case errors.Is(err, ErrNobodyToAsk):
		return errors.New(refused + "scheduled work needs the user's approval, and igor is running a single prompt with nobody there to give it. " +
			"Do not try again. Tell the user to ask for this in an interactive chat, or to set tasks.confirm_schedules to false in the config file")
	case err != nil:
		return fmt.Errorf(refused+"%w", err)
	case !approved:
		return fmt.Errorf(refused+"%w. Do not try again unless they ask you to", ErrDeclined)
	}
	return nil
}

func (t *taskTools) startBackgroundTask(ctx context.Context, raw string) (string, error) {
	prompt, err := stringArg(raw, "prompt")
	if err != nil {
		return "", err
	}
	title, _ := stringArg(raw, "title") // a missing title is not worth failing for
	name, _ := stringArg(raw, "profile")
	asked, _ := stringArg(raw, "role")
	role, err := t.chooseRole(asked)
	if err != nil {
		return "", err
	}
	profile, moves, err := t.chooseProfile(role.profileFor(name))
	if err != nil {
		return "", err
	}
	work := tasks.Work{Kind: tasks.KindPrompt, Title: tasks.OneLine(title, 80), Prompt: prompt, Profile: profile, InRole: role.record()}
	// Without approval for schedules, work in a role that can do less needs none either.
	byRole := role.other && (t.Limits.ConfirmSchedules || role.asks)
	if byRole {
		work.Prompt = strings.TrimSpace(safetext.Clean(prompt))
	} else if moves {
		// Shown to the user, so what is saved has to be what they saw.
		work.Prompt = strings.TrimSpace(safetext.Clean(prompt))
		if err := t.approveServer(ctx, &work, "the task was not queued: "); err != nil {
			return "", err
		}
	}
	notify, _ := stringArg(raw, "notify")
	named, to, err := chooseNotify(ctx, t.plugins, t.Limits, notify)
	if err != nil {
		return "", fmt.Errorf("the task was not queued: %w", err)
	}
	work.Notify = named
	if byRole {
		if err := t.approveRole(ctx, &work, role, moves, t.notifyLines(named, to)); err != nil {
			return "", err
		}
	}
	task, err := t.Store.EnqueueBackground(work, t.Limits.MaxQueued)
	if err != nil {
		return "", err
	}
	on := ""
	if role.other {
		on = " in the role " + role.Name
	}
	if profile != nil && role.profileFor(name) != "" {
		on += " on the model profile " + profile.Profile
	}
	if to.plugin != nil {
		on += "; its outcome will be sent " + to.String()
	}
	return t.withServerState(fmt.Sprintf("Queued as %s%s. It runs after any other prompts ahead of it%s.", task.ID, on, fit("[[task_status|; see how it is going with task_status]]", t.told.has))), nil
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
