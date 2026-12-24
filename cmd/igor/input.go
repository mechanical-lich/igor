package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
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
	fmt.Fprintf(out, "\n%s\nApprove? Type yes to approve, anything else to refuse: ", question)
	answer, ok := r.next(ctx)
	if !ok {
		fmt.Fprintln(out)
		return false
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return ctx.Err() == nil
	}
	return false
}
