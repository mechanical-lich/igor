// Command igor is a small agent harness whose tools are BASIC plugins
// confined to one workspace folder.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/chat"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/notes"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/server"
	"github.com/mechanical-lich/igor/internal/sessionlog"
	"github.com/mechanical-lich/igor/internal/tasks"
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
	resume := flag.Bool("resume", false, "continue the most recent saved chat")
	chatID := flag.String("chat", "", "continue the saved chat with this id (see -chats)")
	listTasks := flag.Bool("tasks", false, "list schedules and recent background tasks and exit")
	taskID := flag.String("task", "", "show the task or schedule with this id in full and exit")
	cancelID := flag.String("cancel", "", "cancel the task, or remove the schedule, with this id and exit")
	showInbox := flag.Bool("inbox", false, "show what happened since the last chat, and paused schedules, and exit")
	unpauseID := flag.String("unpause", "", "resume the paused schedule with this id and exit")
	flag.Parse()

	cfg, found, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	taskStore := tasks.Open(cfg.TaskDir())
	serverRunning := func() bool { return server.Running(&cfg) }
	if *listTasks || *taskID != "" || *cancelID != "" {
		return manageTasks(taskStore, agent.ServerState(serverRunning(), cfg.Tasks), *taskID, *cancelID)
	}

	seen := taskStore.Seen()
	if *showInbox {
		return printInbox(taskStore, seen, agent.ServerState(serverRunning(), cfg.Tasks))
	}

	chats := chat.Open(cfg.ChatDir())
	if *listChats {
		return printChats(chats)
	}

	// Find the chat to continue before doing anything slower, so a mistyped
	// id is reported straight away.
	var current *chat.Chat
	switch {
	case *chatID != "":
		if current, err = chats.Load(*chatID); err != nil {
			return err
		}
	case *resume:
		if current, err = chats.Latest(); err != nil {
			return err
		}
		if current == nil {
			return errors.New("there is no saved chat to resume")
		}
	}

	sb, err := sandbox.New(cfg)
	if err != nil {
		return err
	}
	defer sb.Close()

	plugins, err := plugin.NewRegistry(sb, cfg.Limits)
	if err != nil {
		return err
	}
	plugins.Reload()

	if *listTools {
		for _, t := range plugins.Tools() {
			kind := "plugin"
			if t.Builtin {
				kind = "built-in"
			}
			fmt.Printf("%-16s %-9s %s\n", t.Name, kind, t.Description)
		}
		for file, msg := range plugins.Errors() {
			fmt.Fprintf(os.Stderr, "failed to load %s/%s: %s\n", plugin.Dir, file, msg)
		}
		for file, warnings := range plugins.NewWarnings() {
			for _, w := range warnings {
				fmt.Fprintf(os.Stderr, "warning in %s/%s: %s\n", plugin.Dir, file, w)
			}
		}
		return nil
	}

	// input is only set when there is a user to answer. With -p nobody
	// can approve anything.
	var input *lineReader
	taskOptions := agent.TaskOptions{
		Store: taskStore, Limits: cfg.Tasks, ServerRunning: serverRunning, Seen: seen,
		Confirm: func(ctx context.Context, question string) (bool, error) {
			if input == nil {
				return false, agent.ErrNobodyToAsk
			}
			return input.confirm(ctx, os.Stderr, question), nil
		},
	}
	if *unpauseID != "" {
		input = readLines(os.Stdin)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		said, err := agent.ResumeSchedule(ctx, taskOptions, plugins, *unpauseID)
		if errors.Is(err, agent.ErrDeclined) {
			return errors.New("not approved, so the schedule stays as it was")
		}
		if err != nil {
			return err
		}
		fmt.Println(said)
		return nil
	}

	model := llm.FromConfig(cfg.Model, os.Getenv(cfg.Model.APIKeyEnv))
	observer := agent.Observer{
		ToolCall: func(name, args string) {
			fmt.Fprintf(os.Stderr, "  -> %s %s\n", name, oneLine(args, 200))
		},
		Retrying: func(attempt int, reason string) {
			fmt.Fprintf(os.Stderr, "  (the model server failed, trying again: %s)\n", oneLine(reason, 160))
		},
		Trimmed: func(summary string) {
			fmt.Fprintf(os.Stderr, "  (conversation trimmed to fit the model's memory, %s)\n", summary)
		},
		ToolResult: func(name, result string, failed bool) {
			mark := "<-"
			if failed {
				mark = "<- FAILED"
			}
			fmt.Fprintf(os.Stderr, "  %s %s\n", mark, oneLine(result, 200))
		},
	}
	ag := agent.New(model, plugins, cfg.Limits, observer)
	ag.SetContextTokens(cfg.Model.ContextTokens)
	ag.UseTasks(taskOptions)
	// Last, because the instructions say the notes are at the end.
	ag.UseNotes(notes.Open(cfg.NotesPath()))

	resumed := current != nil
	if resumed {
		ag.Restore(current.Messages)
	} else {
		current = chats.New(cfg.Model.Name)
	}
	// save keeps the chat on disk up to date. A failure to save must not
	// end the conversation, so it is reported and the chat carries on.
	save := func() {
		if err := chats.Save(current, ag.Messages()); err != nil {
			fmt.Fprintln(os.Stderr, "warning: could not save this chat:", err)
		}
	}

	logPath := ""
	if cfg.LogDir != "" {
		log, err := sessionlog.Create(cfg.LogDir)
		if err != nil {
			return err
		}
		defer log.Close()
		log.Record("session", map[string]any{
			"model": cfg.Model.Name, "base_url": cfg.Model.BaseURL, "workspace": cfg.Workspace,
			"chat": current.ID, "resumed": resumed,
		})
		ag.SetRecorder(log)
		logPath = log.Path()
	}

	send := func(ctx context.Context, text string) (string, error) {
		if cfg.Tasks.ChatIdleSeconds > 0 {
			// Lets igor-server see that the model is wanted here.
			defer taskStore.ChatTurn()()
		}
		return ag.Send(ctx, text)
	}

	if *prompt != "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		answer, err := send(ctx, *prompt)
		if err != nil {
			return err
		}
		save()
		fmt.Println(answer)
		return nil
	}

	if !found {
		fmt.Fprintf(os.Stderr, "No %s found; using defaults.\n", *configPath)
	}
	fmt.Fprintf(os.Stderr, "igor: model %s at %s, workspace %s\n", cfg.Model.Name, cfg.Model.BaseURL, cfg.Workspace)
	if logPath != "" {
		fmt.Fprintln(os.Stderr, "Session log:", logPath)
	}
	if resumed {
		fmt.Fprintf(os.Stderr, "Resumed chat %s (%d turns so far): %s\n", current.ID, current.Turns(), current.Title)
		if last := lastAnswer(current.Messages); last != "" {
			fmt.Fprintf(os.Stderr, "Last answer: %s\n", oneLine(last, 300))
		}
	} else {
		fmt.Fprintf(os.Stderr, "New chat %s. Continue it later with: igor -resume\n", current.ID)
	}
	fmt.Fprintln(os.Stderr, "Type a message. Ctrl-C stops the current turn; Ctrl-D quits.")
	greetWithInbox(os.Stderr, taskStore, seen)

	input = readLines(os.Stdin)
	for {
		fmt.Fprint(os.Stderr, "\n> ")
		line, ok := input.next(context.Background())
		if !ok {
			fmt.Fprintln(os.Stderr)
			return input.err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		// Ctrl-C cancels this turn only, then the chat carries on.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		answer, err := send(ctx, line)
		stop()
		switch {
		case errors.Is(err, context.Canceled):
			fmt.Fprintln(os.Stderr, "(stopped)")
		case err != nil:
			fmt.Fprintln(os.Stderr, "error:", err)
		default:
			save()
			fmt.Println(answer)
		}
	}
}

// manageTasks carries out -cancel, -task and -tasks.
func manageTasks(store *tasks.Store, serverState, showID, cancelID string) error {
	switch {
	case cancelID != "":
		said, err := store.Cancel(cancelID)
		if err != nil {
			return err
		}
		fmt.Println(said)
		return nil
	case showID != "":
		text, err := store.Details(showID)
		if err != nil {
			return err
		}
		fmt.Print(text)
	default:
		fmt.Print(store.Listing())
	}
	fmt.Println("\n" + serverState)
	return nil
}

// greetWithInbox shows what happened since the last chat, if anything did, and
// records that the user has been told. Only an interactive chat does this:
// the output of -p may be read by a script, and nobody would see it.
func greetWithInbox(w io.Writer, store *tasks.Store, seen tasks.Seen) {
	inbox, err := store.Inbox(seen)
	if err != nil {
		fmt.Fprintln(w, "warning: could not check for finished tasks:", err)
		return
	}
	if inbox.Empty() {
		return
	}
	fmt.Fprint(w, "\nWhile you were away\n\n", inbox.Text())
	if err := store.MarkSeen(inbox); err != nil {
		fmt.Fprintln(w, "warning: this will be shown again next time:", err)
	}
}

// printInbox carries out -inbox. It does not count as telling the user, so the
// next chat shows the same things: looking twice does no harm, while losing
// news to a script or a closed terminal would.
func printInbox(store *tasks.Store, seen tasks.Seen, serverState string) error {
	inbox, err := store.Inbox(seen)
	if err != nil {
		return err
	}
	switch {
	case !inbox.Empty():
		fmt.Print(inbox.Text())
	case seen.At.IsZero():
		fmt.Println("Nothing has happened yet.")
	default:
		fmt.Printf("Nothing new since %s.\n", store.Show(seen.At))
	}
	fmt.Println("\n" + serverState)
	return nil
}

// printChats lists saved chats, most recently used first.
func printChats(chats *chat.Store) error {
	all, err := chats.List()
	if err != nil {
		return err
	}
	if len(all) == 0 {
		fmt.Println("No saved chats yet.")
		return nil
	}
	fmt.Printf("%-17s  %-16s  %5s  %s\n", "ID", "LAST USED", "TURNS", "STARTED WITH")
	for _, c := range all {
		fmt.Printf("%-17s  %-16s  %5d  %s\n", c.ID, c.Updated.Format("2006-01-02 15:04"), c.Turns(), c.Title)
	}
	fmt.Println("\nContinue one with: igor -chat <ID>    or the most recent with: igor -resume")
	return nil
}

// lastAnswer returns igor's most recent reply to the user in a saved chat.
func lastAnswer(messages []llm.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if m := messages[i]; m.Role == llm.RoleAssistant && m.Content != "" && len(m.ToolCalls) == 0 {
			return m.Content
		}
	}
	return ""
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}
