package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestConfirmTakesOnlyAClearYes(t *testing.T) {
	for answer, want := range map[string]bool{
		"yes\n": true, " Y \n": true, "YES": true,
		"no\n": false, "\n": false, "": false, "yes please\n": false, "sure\n": false, "yep\n": false,
	} {
		var out strings.Builder
		if got := readLines(strings.NewReader(answer)).confirm(context.Background(), &out, "Run it?"); got != want {
			t.Errorf("answer %q gave %v, want %v", answer, got, want)
		}
		if !strings.Contains(out.String(), "Run it?") {
			t.Errorf("the question was not shown: %q", out.String())
		}
	}
}

func TestChatAndConfirmShareTheInput(t *testing.T) {
	ctx := context.Background()
	in := readLines(strings.NewReader("schedule it\nyes\nthanks\n"))
	if line, _ := in.next(ctx); line != "schedule it" {
		t.Errorf("first message: %q", line)
	}
	if !in.confirm(ctx, io.Discard, "Run it?") {
		t.Error("the second line was a yes")
	}
	if line, _ := in.next(ctx); line != "thanks" {
		t.Errorf("next message: %q", line)
	}
	if _, ok := in.next(ctx); ok || in.err != nil {
		t.Errorf("the input should have ended cleanly: %v", in.err)
	}
}

func TestCtrlCDuringConfirmIsANo(t *testing.T) {
	typing, _ := io.Pipe() // a user who never answers
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if readLines(typing).confirm(ctx, io.Discard, "Run it?") {
		t.Error("an interrupted question must not count as approval")
	}
}
