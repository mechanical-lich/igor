// Command igor is a small agent harness whose tools are BASIC plugins
// confined to one workspace folder.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/app"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/safetext"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "igor:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "igor.json", "path to the config file")
	prompt := flag.String("p", "", "run one prompt and exit instead of starting a chat")
	listTools := flag.Bool("tools", false, "list the available tools and exit")
	listChats := flag.Bool("chats", false, "list saved chats and exit")
	deleteChat := flag.String("delete-chat", "", "delete the saved chat with this id, and its session logs, and exit")
	listTalks := flag.Bool("conversations", false, "list the conversations with people who write to igor through a thread, and exit")
	readTalk := flag.String("conversation", "", "show what was said in the conversation with this id (see -conversations) and exit")
	deleteTalk := flag.String("delete-conversation", "", "delete the conversation with this id, with its logs and the records of its tasks, and exit")
	resume := flag.Bool("resume", false, "continue the most recent saved chat")
	chatID := flag.String("chat", "", "continue the saved chat with this id (see -chats)")
	listTasks := flag.Bool("tasks", false, "list schedules and recent background tasks and exit")
	taskID := flag.String("task", "", "show the task or schedule with this id, or the thread with this name, in full and exit")
	cancelID := flag.String("cancel", "", "cancel the task, or remove the schedule, with this id and exit")
	showInbox := flag.Bool("inbox", false, "show what happened since the last chat, and paused schedules, and exit")
	unpauseID := flag.String("unpause", "", "resume the paused schedule with this id and exit")
	approveName := flag.String("approve", "", "look at the plugin with this name and decide whether it may use the secrets it names, and exit")
	pluginLog := flag.String("plugin-log", "", "show what the plugin with this name has logged and exit")
	plain := flag.Bool("plain", false, "chat line by line instead of using the whole screen")
	showThinking := flag.Bool("thinking", false, "show the model's thinking; with -p and -plain it goes to standard error")
	profile := flag.String("profile", "", "chat with this model profile instead of the one the config names (see -profiles)")
	listProfiles := flag.Bool("profiles", false, "list the model profiles in the config and exit")
	role := flag.String("role", "", "use igor in this role (see -roles): for a new chat, -p, or the saved chat that is continued")
	listRoles := flag.Bool("roles", false, "list the roles, with what each can use, and exit")
	showTold := flag.Bool("show", false, "print the instructions and the names of the tools that the model gets, in the role given with -role, and exit")
	setProfile := flag.String("set-profile", "", "with -task: have that task or schedule run on this model profile from now on")
	setNotify := flag.String("set-notify", "", "with -task: send what comes of that task or schedule to this destination or through this notification plugin from now on, or \"none\" or \"default\"")
	setTimeLimit := flag.String("set-time-limit", "", "with -task: stop each run of that scheduled plugin after this long from now on, such as 30m, or \"default\"")
	notifyTest := flag.String("notify-test", "", "send a test message to the destination, or through the notification plugin, with this name and exit")
	listCommands := flag.Bool("commands", false, "list the commands defined in the config, with any warnings about them, and exit")
	startThread := flag.String("start-thread", "", "start the thread with this name in the config, after showing you its plugin if that is new or was changed, and exit")
	stopThread := flag.String("stop-thread", "", "stop the thread with this name until you start it again, and exit")
	listLibraries := flag.Bool("libraries", false, "list the libraries in the workspace, with what uses them and any problems, and exit")
	others := defineShelfFlags()
	flag.Parse()
	if err := others.parse(); err != nil {
		return err
	}
	if done, err := others.beforeOpening(*configPath); done {
		return err
	}
	if *setProfile != "" && *taskID == "" {
		return errors.New("-set-profile needs -task with the id of the task or schedule to change")
	}

	if *setNotify != "" && *taskID == "" {
		return errors.New("-set-notify needs -task with the id of the task or schedule to change")
	}
	if *setTimeLimit != "" && *taskID == "" {
		return errors.New("-set-time-limit needs -task with the id of the task or schedule to change")
	}
	changes := 0
	for _, given := range []string{*setProfile, *setNotify, *setTimeLimit} {
		if given != "" {
			changes++
		}
	}
	if changes > 1 {
		return errors.New("give -set-profile, -set-notify and -set-time-limit one at a time")
	}

	a, err := app.OpenProfile(*configPath, *profile)
	if err != nil {
		return err
	}
	if *role != "" {
		if err := a.SetRole(*role); err != nil {
			return err
		}
	}
	if others.chosen() > 0 {
		return others.carryOut(a)
	}
	switch {
	case *cancelID != "":
		return say(a.Cancel(*cancelID))
	case *setProfile != "":
		return setTaskProfile(a, *taskID, *setProfile)
	case *setNotify != "":
		return setTaskNotify(a, *taskID, *setNotify)
	case *setTimeLimit != "":
		return say(a.SetTaskTimeLimit(*taskID, *setTimeLimit))
	case *notifyTest != "":
		return testNotify(a, *notifyTest)
	case *taskID != "":
		return showTask(a, *taskID)
	case *listTasks:
		fmt.Print(a.TaskListing())
		fmt.Println("\n" + a.ServerState())
		return nil
	case *showInbox:
		return printInbox(a)
	case *listChats:
		return printChats(a)
	case *deleteChat != "":
		return removeChat(a, *deleteChat)
	case *listTalks:
		return printConversations(a)
	case *readTalk != "":
		text, err := a.ConversationText(*readTalk)
		if err != nil {
			return err
		}
		fmt.Print(safetext.Clean(text))
		return nil
	case *deleteTalk != "":
		logs, err := a.DeleteConversation(*deleteTalk)
		if err != nil {
			return err
		}
		fmt.Printf("Deleted the conversation %s and %s.\n", *deleteTalk, app.CountLogs(logs))
		return nil
	case *listProfiles:
		printProfiles(a)
		return nil
	case *listRoles:
		printRoles(a)
		return nil
	case *showTold:
		return printTold(a)
	case *listCommands:
		printCommands(a)
		return nil
	case *listLibraries:
		return printLibraries(a)
	case *listTools:
		return printTools(a)
	case *startThread != "":
		return beginThread(a, *startThread)
	case *stopThread != "":
		return say(a.StopThread(*stopThread))
	case *unpauseID != "":
		return unpause(a, *unpauseID)
	case *approveName != "":
		return approve(a, *approveName)
	case *pluginLog != "":
		return printPluginLog(a, *pluginLog)
	}

	open := func() (*app.Session, error) {
		switch {
		case *chatID != "":
			return a.OpenChat(*chatID)
		case *resume:
			return a.OpenLatest()
		}
		return a.NewChat()
	}
	if *prompt != "" || *plain || !canDraw() { // the screen shows them itself
		for _, warning := range a.Warnings() {
			fmt.Fprintln(os.Stderr, "warning:", warning)
		}
	}
	if *prompt != "" {
		return onePrompt(a, open, *prompt, *showThinking)
	}
	if *plain || !canDraw() {
		return plainChat(a, open, *configPath, *showThinking)
	}
	return fullScreenChat(a, open, *configPath, *showThinking)
}

func say(said string, err error) error {
	if err != nil {
		return err
	}
	fmt.Println(said)
	return nil
}

func showTask(a *app.App, id string) error {
	text, err := a.TaskDetails(id)
	if err != nil {
		return err
	}
	fmt.Print(safetext.Clean(text))
	fmt.Println("\n" + a.ServerState())
	return nil
}

// printInbox carries out -inbox. It does not count as telling the user, so the
// next chat shows the same things: looking twice does no harm, while losing
// news to a script or a closed terminal would.
func printInbox(a *app.App) error {
	inbox, err := a.Inbox()
	if err != nil {
		return err
	}
	when, ever := a.EverTold()
	switch {
	case !inbox.Empty():
		fmt.Print(inbox.Text())
	case !ever:
		fmt.Println("Nothing has happened yet.")
	default:
		fmt.Printf("Nothing new since %s.\n", when)
	}
	fmt.Println("\n" + a.ServerState())
	return nil
}

// printChats lists saved chats, most recently used first.
func printChats(a *app.App) error {
	all, err := a.Chats()
	if err != nil {
		return err
	}
	if len(all) == 0 {
		fmt.Println("No saved chats yet.")
		return nil
	}
	fmt.Printf("%-17s  %-16s  %5s  %s\n", "ID", "LAST USED", "TURNS", "STARTED WITH")
	for _, c := range all {
		fmt.Printf("%-17s  %-16s  %5d  %s\n", c.ID, c.Updated.Format("2006-01-02 15:04"), c.Turns, c.Title)
	}
	fmt.Println("\nContinue one with: igor -chat <ID>    or the most recent with: igor -resume")
	return nil
}

// printConversations carries out -conversations.
func printConversations(a *app.App) error {
	all, err := a.Conversations()
	if err != nil {
		return err
	}
	if len(all) == 0 {
		fmt.Println("There are no conversations. Those with people who write to igor through a thread are listed here, and not your own chats.")
		return nil
	}
	fmt.Printf("%-32s  %-16s  %-20s  %5s  %s\n", "ID", "LAST USED", "RULE", "TURNS", "STARTED WITH")
	for _, c := range all {
		fmt.Printf("%-32s  %-16s  %-20s  %5d  %s\n", c.ID, c.Updated.Format("2006-01-02 15:04"), oneLine(c.Rule, 100), c.Turns, oneLine(c.Title, 80))
	}
	fmt.Println("\nRead one with: igor -conversation <ID>    or delete it with: igor -delete-conversation <ID>")
	return nil
}

// removeChat carries out -delete-chat. It does not ask first, because it is
// for scripts; the full-screen chat does.
func removeChat(a *app.App, id string) error {
	logs, err := a.DeleteChat(id)
	if err != nil {
		return err
	}
	fmt.Printf("Deleted chat %s and %s.\n", id, app.CountLogs(logs))
	return nil
}

func printProfiles(a *app.App) {
	cfg := a.Config()
	thinking := map[string]string{}
	llm.ThinkingWarnings(context.Background(), cfg, func(profile, warning string, err error) {
		if err != nil {
			thinking[profile] = "could not check reasoning_effort: " + oneLine(err.Error(), 500)
			return
		}
		thinking[profile] = "warning: " + strings.TrimPrefix(warning, "profile "+profile+": ")
	})
	if len(cfg.Profiles) == 0 {
		fmt.Printf("There are no profiles in the config. igor uses %s.\n", cfg.Using())
		if text := thinking[""]; text != "" {
			fmt.Println(text)
		}
		return
	}
	for _, name := range cfg.ProfileNames() {
		p, err := cfg.UseProfile(name)
		if err != nil { // they have all been checked
			continue
		}
		mark := " "
		if name == cfg.Profile {
			mark = "*"
		}
		fmt.Printf("%s %s: %s at %s\n", mark, name, safetext.Clean(p.Model.Name), p.Model.Server())
		if d := p.Description(); d != "" {
			fmt.Printf("    %s\n", oneLine(d, 300))
		}
		if !p.WritePlugins {
			fmt.Println("    May not write plugins.")
		}
		if text := thinking[name]; text != "" {
			fmt.Println("    " + text)
		}
	}
	fmt.Println("\n* is in use. For another, start igor, igor-server or igor-eval with: -profile <name>")
}

// printRoles carries out -roles.
func printRoles(a *app.App) {
	for _, r := range a.Roles() {
		kind := ""
		switch {
		case r.Builtin:
			kind = " (built-in)"
		case r.Replaces:
			kind = " (from the config, in place of the built-in one)"
		}
		fmt.Printf("%s%s: %s\n", r.Name, kind, oneLine(r.Description, 300))
		fmt.Println("    can use: " + oneLine(r.May(), 4000))
		if r.Profile != "" {
			fmt.Println("    profile: " + r.Profile)
		}
		if n := len(r.Text()); n > 0 {
			from := ""
			if r.InstructionsFile != "" {
				from = ", from " + oneLine(r.InstructionsFile, 300)
			}
			fmt.Printf("    instructions: %d characters%s\n", n, from)
		}
	}
	for i, warning := range agent.RoleWarnings(a.Config()) {
		if i == 0 {
			fmt.Println()
		}
		fmt.Println("warning:", oneLine(warning, 2000))
	}
	fmt.Println("\nStart igor in one with: igor -role <name>    or see all that it tells the model: igor -role <name> -show")
}

// printTold carries out -show. Nothing is sent to a model.
func printTold(a *app.App) error {
	session, err := a.NewChat()
	if err != nil {
		return err
	}
	defer session.Close()
	told, err := session.Told()
	if err != nil {
		return err
	}
	fmt.Printf("--- Instructions of the role %s: %d characters ---\n\n", session.Role(), len(told.Instructions))
	fmt.Println(safetext.Clean(told.Instructions))
	fmt.Printf("\n--- Tools: %d, with definitions of %d characters ---\n\n", len(told.Tools), told.ToolSize)
	for _, name := range told.Tools {
		fmt.Println(name)
	}
	return nil
}

// printCommands carries out -commands. A mistake in one has already stopped igor,
// with an error that says what it is.
func printCommands(a *app.App) {
	cfg := a.Config()
	all := cfg.Commands.List()
	if len(all) == 0 {
		fmt.Println("There are no commands in the config.")
		return
	}
	for i, c := range all {
		if i > 0 {
			fmt.Println()
		}
		fmt.Println(c.Name)
		for _, line := range c.About() {
			fmt.Println("    " + oneLine(line, 2000))
		}
		fmt.Println("    program: " + oneLine(c.Path(), 1000))
	}
	if slices.Contains(cfg.DisabledTools, config.RunCommandTool) {
		fmt.Println("\nOnly plugins can use them, as disabled_tools contains run_command.")
	}
	for i, warning := range cfg.CommandWarnings() {
		if i == 0 {
			fmt.Println()
		}
		fmt.Println("warning:", oneLine(warning, 2000))
	}
}

// printLibraries carries out -libraries. Manifests and plugins can hold anything, so
// each text is kept to its own line.
func printLibraries(a *app.App) error {
	all, err := a.Libraries()
	if err != nil {
		return err
	}
	if len(all) == 0 {
		fmt.Printf("There are no libraries in %s.\n", plugin.LibDir)
		return nil
	}
	for i, lib := range all {
		if i > 0 {
			fmt.Println()
		}
		switch {
		case lib.Manifest != nil:
			fmt.Printf("%s %s: %s\n", lib.Name, lib.Manifest.Version, oneLine(lib.Manifest.Description, 300))
			if ask := lib.Manifest.Ask(); ask != "" {
				fmt.Println("    needs a secret: " + oneLine(ask, 1000))
			}
		case lib.Described || lib.Problem != "":
			fmt.Println(oneLine(lib.Name, 100))
		default:
			fmt.Println(lib.Name + " (no manifest)")
		}
		if lib.Problem != "" {
			fmt.Println("    PROBLEM: " + firstLine(lib.Problem))
		}
		for _, w := range lib.Warnings {
			fmt.Println("    warning: " + oneLine(w, 1000))
		}
		if len(lib.UsedBy) == 0 {
			fmt.Println("    not used by any plugin")
		}
		for _, use := range lib.UsedBy {
			how := "imports it"
			switch {
			case use.Requires && use.Version != "" && use.Version != "*":
				how = "requires " + use.Version + " or later"
			case use.Requires:
				how = "requires any version"
			}
			if use.Requires && !use.Imports {
				how += ", without importing it itself"
			}
			fmt.Printf("    used by %s: %s\n", oneLine(use.By, 200), oneLine(how, 200))
			if use.Problem != "" {
				fmt.Println("        DOES NOT LOAD: " + firstLine(use.Problem))
			}
		}
	}
	return nil
}

// firstLine leaves out the line of code that an error can quote below itself.
func firstLine(problem string) string {
	first, _, _ := strings.Cut(problem, "\n")
	return oneLine(first, 2000)
}

func printTools(a *app.App) error {
	tools, err := a.Tools()
	if err != nil {
		return err
	}
	for _, t := range tools.Tools {
		kind := "plugin"
		if t.Builtin {
			kind = "built-in"
		}
		fmt.Printf("%-16s %-9s %s\n", t.Name, kind, t.Description)
	}
	for i, t := range tools.Repliers {
		if i == 0 {
			fmt.Println("\nReply plugins, which only igor-server calls:")
		}
		fmt.Printf("%-16s %-9s %s\n", t.Name, "plugin", t.Description)
	}
	for file, msg := range tools.Errors {
		fmt.Fprintf(os.Stderr, "failed to load %s/%s: %s\n", plugin.Dir, file, msg)
	}
	for file, warnings := range tools.Warnings {
		for _, w := range warnings {
			fmt.Fprintf(os.Stderr, "warning in %s/%s: %s\n", plugin.Dir, file, w)
		}
	}
	return nil
}

func setTaskProfile(a *app.App, id, name string) error {
	a.SetApprover(&askOnTerminal{readLines(os.Stdin), os.Stderr})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return say(a.SetTaskProfile(ctx, id, name))
}

func setTaskNotify(a *app.App, id, plugin string) error {
	a.SetApprover(&askOnTerminal{readLines(os.Stdin), os.Stderr})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return say(a.SetTaskNotify(ctx, id, plugin))
}

// testNotify carries out -notify-test.
func testNotify(a *app.App, name string) error {
	a.SetApprover(&askOnTerminal{readLines(os.Stdin), os.Stderr})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	answered, err := a.TestNotify(ctx, name)
	if errors.Is(err, app.ErrDeclined) {
		return errors.New("not approved, so nothing was sent")
	}
	if err != nil {
		return fmt.Errorf("the test message could not be sent: %s", safetext.Clean(err.Error()))
	}
	to, isDestination := a.Config().Destinations.Find(name)
	if isDestination {
		fmt.Printf("%s sent a message to %s without an error. Check that it has arrived.\n", to.Plugin, name)
	} else {
		fmt.Printf("%s ran without an error. Check that the message has arrived.\n", name)
	}
	if answered != "" {
		fmt.Println("It answered:", safetext.Clean(answered))
	}
	if isDestination && a.ServerRunning() {
		fmt.Println(app.ServerKnows)
	}
	return nil
}

func unpause(a *app.App, id string) error {
	a.SetApprover(&askOnTerminal{readLines(os.Stdin), os.Stderr})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	said, err := a.ResumeSchedule(ctx, id)
	if errors.Is(err, app.ErrDeclined) {
		return errors.New("not approved, so the schedule stays as it was")
	}
	if err != nil {
		return err
	}
	fmt.Println(said + "\n\n" + a.ServerState())
	return nil
}

// beginThread carries out -start-thread.
func beginThread(a *app.App, name string) error {
	a.SetApprover(&askOnTerminal{readLines(os.Stdin), os.Stderr})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	said, err := a.StartThread(ctx, name)
	if errors.Is(err, app.ErrDeclined) {
		return errors.New("not approved, so the thread does not run")
	}
	if err != nil {
		return err
	}
	fmt.Println(said + "\n\n" + a.ServerState())
	return nil
}

// approve carries out -approve.
func approve(a *app.App, plugin string) error {
	a.SetApprover(&askOnTerminal{readLines(os.Stdin), os.Stderr})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	said, err := a.ApproveSecrets(ctx, plugin)
	if errors.Is(err, app.ErrDeclined) {
		return errors.New("not approved, so the plugin does not run")
	}
	return say(said, err)
}

func printPluginLog(a *app.App, plugin string) error {
	text, err := a.PluginLog(plugin)
	if err != nil {
		return err
	}
	if text == "" {
		fmt.Printf("The plugin %s has not logged anything.\n", plugin)
		return nil
	}
	fmt.Print(safetext.Clean(text))
	return nil
}
