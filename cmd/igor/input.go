package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/mechanical-lich/igor/internal/app"
)

// lineReader hands out what the user types, one line at a time, to whichever
// part of igor is waiting: the chat for its next message, or a question that
// needs an answer in the middle of a turn. Lines are read in the background
// so that Ctrl-C can end the wait for an answer.
type lineReader struct {
	lines chan string
	err   error // why reading ended; look at it only once next returns false
}

func readLines(from io.Reader) *lineReader {
	r := &lineReader{lines: make(chan string)}
	go func() {
		defer close(r.lines)
		scanner := bufio.NewScanner(from)
		scanner.Buffer(make([]byte, 64*1024), 1<<20)
		for scanner.Scan() {
			r.lines <- scanner.Text()
		}
		r.err = scanner.Err()
	}()
	return r
}

// next waits for a line. It returns false when there is no more input or ctx
// is cancelled.
func (r *lineReader) next(ctx context.Context) (string, bool) {
	select {
	case line, ok := <-r.lines:
		return line, ok
	case <-ctx.Done():
		return "", false
	}
}

// confirm asks a yes-or-no question. Only a clear yes counts; anything else,
// including the end of the input or Ctrl-C, is a no.
func (r *lineReader) confirm(ctx context.Context, out io.Writer, question string) bool {
	return r.answer(ctx, out, question, "Approve? Type yes to approve, anything else to refuse: ") == app.Approve
}

// ask puts a question that may have a third answer. One that the question does not
// offer is a no.
func (r *lineReader) ask(ctx context.Context, out io.Writer, q app.Question) app.Decision {
	prompt := "Overwrite? Type yes to overwrite, anything else to change nothing: "
	switch q.Kind {
	case app.AskServer:
		prompt = "Type yes to send it there, anything else to change nothing: "
	case app.AskCommand:
		prompt = "Type yes to run it this once, anything else to refuse: "
	case app.AskChanged:
		prompt = "Type yes to approve the new version, restore to put back the one you approved before, anything else to leave it as it is: "
	case app.AskSecret:
		prompt = "Type yes to approve, show to see the code first, anything else to refuse: "
	case app.AskSecretCode, app.AskThread, app.AskRole:
		prompt = "Type yes to approve, anything else to refuse: "
	case app.AskInstall:
		prompt = "Type yes to go ahead, show to read the README and all of the code first, anything else to change nothing: "
	case app.AskInstallCode:
		prompt = "Type yes to go ahead, anything else to change nothing: "
	case app.AskBroken:
		prompt = "Type restore to put back the version you approved before, anything else to leave it as it is: "
	}
	answer := r.answer(ctx, out, q.Text, prompt)
	if answer == app.Approve && q.Kind == app.AskBroken || answer == app.Restore && q.Kind != app.AskChanged && q.Kind != app.AskBroken {
		return app.Refuse
	}
	if answer == app.Show && q.Kind != app.AskSecret && q.Kind != app.AskInstall {
		return app.Refuse
	}
	return answer
}

func (r *lineReader) answer(ctx context.Context, out io.Writer, question, prompt string) app.Decision {
	fmt.Fprintf(out, "\n%s\n%s", question, prompt)
	answer, ok := r.next(ctx)
	if !ok {
		fmt.Fprintln(out)
		return app.Refuse
	}
	if ctx.Err() != nil {
		return app.Refuse
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return app.Approve
	case "restore":
		return app.Restore
	case "show":
		return app.Show
	}
	return app.Refuse
}
