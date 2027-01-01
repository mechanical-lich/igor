package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/app"
	"github.com/mechanical-lich/igor/internal/config"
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

func (t *askOnTerminal) Ask(ctx context.Context, q app.Question) (app.Decision, error) {
	return t.input.ask(ctx, t.out, q), nil
}

// progressPrinter shows what happens during a turn, as it happens.
type progressPrinter struct {
	out          io.Writer
	showThinking bool
	midLine      bool // thinking is being printed and its line is not finished
}

// listen makes the chats opened from now on report the model's thinking, if it
// is to be shown. Otherwise there is no use for a reply that is not complete.
func (p *progressPrinter) listen(a *app.App) { a.SetStreaming(p.showThinking) }

func (p *progressPrinter) print(e app.Event) {
	if e.Kind == app.Thinking {
		p.think(e.Text)
		return
	}
	p.endLine()
	switch e.Kind {
	case app.Said:
		fmt.Fprintf(p.out, "  %s\n", oneLine(e.Text, 300))
	case app.ToolCall:
		fmt.Fprintf(p.out, "  -> %s\n", oneLine(e.Label, 200))
	case app.ToolResult:
		mark := "<-"
		if e.Failed {
			mark = "<- FAILED"
		}
		fmt.Fprintf(p.out, "  %s %s\n", mark, oneLine(e.Text, 200))
	case app.Trimmed:
		fmt.Fprintf(p.out, "  (conversation trimmed to fit the model's memory, %s)\n", e.Text)
	case app.Retrying:
		fmt.Fprintf(p.out, "  (%s)\n", oneLine(e.Text, 240))
	case app.SaveFailed:
		fmt.Fprintln(p.out, "warning: could not save this chat:", e.Err)
	}
}

// think prints a piece of thinking, marking the start of every line.
func (p *progressPrinter) think(text string) {
	if !p.showThinking {
		return
	}
	for _, line := range strings.SplitAfter(safetext.Clean(text), "\n") {
		if !p.midLine {
			if strings.TrimSpace(line) == "" {
				continue
			}
			fmt.Fprint(p.out, "  | ")
		}
		fmt.Fprint(p.out, line)
		p.midLine = !strings.HasSuffix(line, "\n") && (p.midLine || line != "")
	}
}

// endLine is to be called before anything else is printed.
func (p *progressPrinter) endLine() {
	if p.midLine {
		fmt.Fprintln(p.out)
		p.midLine = false
	}
}

// onePrompt carries out -p. There is no approver, because nobody is there to
// approve anything.
func onePrompt(a *app.App, open func() (*app.Session, error), prompt string, showThinking bool) error {
	progress := &progressPrinter{out: os.Stderr, showThinking: showThinking}
	progress.listen(a)
	session, err := open()
	if err != nil {
		return err
	}
	defer session.Close()
	if note := session.Note(); note != "" && len(a.Roles()) > 1 {
		fmt.Fprintln(os.Stderr, note)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	thinking := thinkingCheck{a.CheckThinking(session.Config())}
	answer, err := session.Send(ctx, prompt, progress.print)
	progress.endLine()
	thinking.show(os.Stderr, 0)
	if err != nil {
		return err
	}
	fmt.Println(answer)
	return nil
}

func plainChat(a *app.App, open func() (*app.Session, error), configPath string, showThinking bool) error {
	progress := &progressPrinter{out: os.Stderr, showThinking: showThinking}
	progress.listen(a)
	approver := &askOnTerminal{out: os.Stderr}
	a.SetApprover(approver)
	session, err := open()
	if err != nil {
		return err
	}
	defer session.Close()
	thinking := thinkingCheck{a.CheckThinking(session.Config())}
	logPath, err := session.StartLog()
	if err != nil {
		return err
	}

	cfg := session.Config()
	if !a.ConfigFound() {
		fmt.Fprintf(os.Stderr, "No %s found; using defaults.\n", configPath)
	}
	in := ""
	if session.Role() != config.DefaultRole {
		in = "role " + session.Role() + ", "
	}
	fmt.Fprintf(os.Stderr, "igor: %s%s, workspace %s\n", in, cfg.Using(), cfg.Workspace)
	if note := session.Note(); note != "" {
		fmt.Fprintln(os.Stderr, note)
	}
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
	if len(cfg.Profiles) > 0 {
		fmt.Fprintln(os.Stderr, "/profile lists the model profiles, and /profile <name> changes to another.")
	}
	if len(a.Roles()) > 1 {
		fmt.Fprintln(os.Stderr, "/role lists the roles, and /role <name> changes to another.")
	}
	greetWithInbox(os.Stderr, a)
	thinking.show(os.Stderr, thinkingGrace)

	input := readLines(os.Stdin)
	approver.input = input
	for {
		thinking.show(os.Stderr, 0)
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
		if words := strings.Fields(line); (words[0] == "/profile" || words[0] == "/role") && len(words) <= 2 {
			before := session.Config().Profile
			change := changeProfile
			if words[0] == "/role" {
				change = func(ctx context.Context, out io.Writer, session *app.Session, name []string) {
					changeRole(ctx, out, a, session, name)
				}
			}
			change(ctx, os.Stderr, session, words[1:])
			stop()
			if session.Config().Profile != before {
				thinking = thinkingCheck{a.CheckThinking(session.Config())}
				thinking.show(os.Stderr, thinkingGrace)
			}
			continue
		}
		answer, err := session.Send(ctx, line, progress.print)
		progress.endLine()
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

// thinkingGrace is how long the line-by-line chat waits before a prompt for the
// server to say what its model accepts. A server that is well answers in less.
// If it does not, the warning comes before a later prompt, so that it never
// lands in the middle of what the user is typing.
const thinkingGrace = 300 * time.Millisecond

// thinkingCheck is a warning about the reasoning_effort that may be on its way.
type thinkingCheck struct{ found <-chan string }

// show prints the warning if it is there, or comes within wait.
func (t *thinkingCheck) show(out io.Writer, wait time.Duration) {
	var warning string
	select {
	case warning = <-t.found:
	default:
		if wait <= 0 {
			return
		}
		select {
		case warning = <-t.found:
		case <-time.After(wait):
			return
		}
	}
	t.found = nil // it has been closed, or is about to be
	if warning != "" {
		fmt.Fprintln(out, "warning:", warning)
	}
}

// changeProfile carries out /profile.
func changeProfile(ctx context.Context, out io.Writer, session *app.Session, name []string) {
	if len(name) == 1 {
		said, err := session.SetProfile(ctx, name[0])
		if err != nil {
			said = "error: " + err.Error()
		}
		fmt.Fprintln(out, said)
		return
	}
	choices := session.Profiles()
	if len(choices) == 0 {
		fmt.Fprintln(out, "There are no profiles in the config.")
	}
	for _, c := range choices {
		mark := " "
		if c.Name == session.Config().Profile {
			mark = "*"
		}
		fmt.Fprintf(out, "%s %s: %s at %s\n", mark, c.Name, oneLine(c.Model, 100), c.Server)
		if c.Description != "" {
			fmt.Fprintf(out, "    %s\n", oneLine(c.Description, 300))
		}
	}
}

// changeRole carries out /role.
func changeRole(ctx context.Context, out io.Writer, a *app.App, session *app.Session, name []string) {
	if len(name) == 1 {
		said, err := session.SetRole(ctx, name[0])
		if err != nil {
			said = "error: " + err.Error()
		}
		fmt.Fprintln(out, said)
		return
	}
	for _, r := range a.Roles() {
		mark := " "
		if r.Name == session.Role() {
			mark = "*"
		}
		fmt.Fprintf(out, "%s %s: %s\n", mark, r.Name, oneLine(r.Description, 300))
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
