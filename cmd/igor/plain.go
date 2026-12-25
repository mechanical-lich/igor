package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/mechanical-lich/igor/internal/app"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/safetext"
)

// The line-by-line chat and -p. Answers go to standard output and everything
// else to standard error, so that scripts can tell them apart.

// askOnTerminal approves schedules by asking on the terminal and reading the
// answer from the same input as the chat.
type askOnTerminal struct {
	input *lineReader
	out   io.Writer
}

func (t *askOnTerminal) Approve(ctx context.Context, question string) (bool, error) {
	return t.input.confirm(ctx, t.out, question), nil
}

// printProgress shows what happens during a turn, as it happens.
func printProgress(e app.Event) {
	switch e.Kind {
	case app.ToolCall:
		fmt.Fprintf(os.Stderr, "  -> %s %s\n", e.Name, oneLine(e.Text, 200))
	case app.ToolResult:
		mark := "<-"
		if e.Failed {
			mark = "<- FAILED"
		}
		fmt.Fprintf(os.Stderr, "  %s %s\n", mark, oneLine(e.Text, 200))
	case app.Trimmed:
		fmt.Fprintf(os.Stderr, "  (conversation trimmed to fit the model's memory, %s)\n", e.Text)
	case app.Retrying:
		fmt.Fprintf(os.Stderr, "  (the model server failed, trying again: %s)\n", oneLine(e.Text, 160))
	case app.SaveFailed:
		fmt.Fprintln(os.Stderr, "warning: could not save this chat:", e.Err)
	}
}

// onePrompt carries out -p. There is no approver, because nobody is there to
// approve anything.
func onePrompt(open func() (*app.Session, error), prompt string) error {
	session, err := open()
	if err != nil {
		return err
	}
	defer session.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	answer, err := session.Send(ctx, prompt, printProgress)
	if err != nil {
		return err
	}
	fmt.Println(answer)
	return nil
}

func plainChat(a *app.App, open func() (*app.Session, error), configPath string) error {
	approver := &askOnTerminal{out: os.Stderr}
	a.SetApprover(approver)
	session, err := open()
	if err != nil {
		return err
	}
	defer session.Close()
	logPath, err := session.StartLog()
	if err != nil {
		return err
	}

	cfg := a.Config()
	if !a.ConfigFound() {
		fmt.Fprintf(os.Stderr, "No %s found; using defaults.\n", configPath)
	}
	fmt.Fprintf(os.Stderr, "igor: model %s at %s, workspace %s\n", cfg.Model.Name, cfg.Model.BaseURL, cfg.Workspace)
	if logPath != "" {
		fmt.Fprintln(os.Stderr, "Session log:", logPath)
	}
	if session.Resumed() {
		saved := session.Saved()
		fmt.Fprintf(os.Stderr, "Resumed chat %s (%d turns so far): %s\n", saved.ID, saved.Turns(), saved.Title)
		if last := lastAnswer(saved.Messages); last != "" {
			fmt.Fprintf(os.Stderr, "Last answer: %s\n", oneLine(last, 300))
		}
	} else {
		fmt.Fprintf(os.Stderr, "New chat %s. Continue it later with: igor -resume\n", session.ID())
	}
	fmt.Fprintln(os.Stderr, "Type a message. Ctrl-C stops the current turn; Ctrl-D quits.")
	greetWithInbox(os.Stderr, a)

	input := readLines(os.Stdin)
	approver.input = input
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
		answer, err := session.Send(ctx, line, printProgress)
		stop()
		switch {
		case errors.Is(err, context.Canceled):
			fmt.Fprintln(os.Stderr, "(stopped)")
		case err != nil:
			fmt.Fprintln(os.Stderr, "error:", err)
		default:
			fmt.Println(answer)
		}
	}
}

// greetWithInbox shows what happened since the last chat, if anything did, and
// records that the user has been told. Only an interactive chat does this:
// the output of -p may be read by a script, and nobody would see it.
func greetWithInbox(w io.Writer, a *app.App) {
	inbox, err := a.Inbox()
	if err != nil {
		fmt.Fprintln(w, "warning: could not check for finished tasks:", err)
		return
	}
	if inbox.Empty() {
		return
	}
	fmt.Fprint(w, "\nWhile you were away\n\n", inbox.Text())
	if err := a.MarkSeen(inbox); err != nil {
		fmt.Fprintln(w, "warning: this will be shown again next time:", err)
	}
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
	s = strings.Join(strings.Fields(safetext.Clean(s)), " ")
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}
