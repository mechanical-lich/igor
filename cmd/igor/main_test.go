package main

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/shelf"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// TestMain lets the tests run igor itself: they start this test program again
// with IGOR_TEST_MAIN set, and it then behaves as the igor command.
func TestMain(m *testing.M) {
	if os.Getenv("IGOR_TEST_MAIN") != "" {
		if file := os.Getenv("IGOR_TEST_CA"); file != "" { // of a test server
			pem, _ := os.ReadFile(file)
			shelf.Roots = x509.NewCertPool()
			shelf.Roots.AppendCertsFromPEM(pem)
		}
		if os.Getenv("IGOR_TEST_TERMINAL") != "" {
			hasTerminal = func() bool { return true }
		}
		main()
		return
	}
	os.Exit(m.Run())
}

func TestInboxAcrossTheWaysToRunIgor(t *testing.T) {
	var requests []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, string(body))
		io.WriteString(w, `{"choices": [{"message": {"role": "assistant", "content": "hello"}}]}`)
	}))
	defer model.Close()

	dir := t.TempDir()
	config, _ := json.Marshal(map[string]any{"home": "home", "model": map[string]any{"base_url": model.URL, "name": "test"}})
	if err := os.WriteFile(filepath.Join(dir, "igor.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	igor := func(input string, args ...string) (stdout, stderr string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "IGOR_TEST_MAIN=1")
		cmd.Stdin = strings.NewReader(input)
		var out, errs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errs
		if err := cmd.Run(); err != nil {
			t.Fatalf("igor %v: %v\n%s", args, err, errs.String())
		}
		return out.String(), errs.String()
	}

	if _, stderr := igor(""); strings.Contains(stderr, "away") {
		t.Errorf("nothing has happened, but the chat said:\n%s", stderr)
	}
	if stdout, _ := igor("", "-inbox"); !strings.Contains(stdout, "Nothing has happened yet") {
		t.Errorf("-inbox with nothing to show: %q", stdout)
	}

	const result, output = "Found 3 problems in the logs", "Hello world!"
	store := tasks.Open(filepath.Join(dir, "home", "tasks"))
	job, err := store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: "Check the logs", Prompt: "x"}, "")
	if err != nil {
		t.Fatal(err)
	}
	store.UpdateTask(job.ID, func(task *tasks.Task) error {
		task.Status, task.Finished, task.Result = tasks.Done, store.Now(), result
		return nil
	})

	sch, err := store.AddSchedule(tasks.Work{Kind: tasks.KindPrompt, Title: "Announce", Prompt: "x"}, tasks.Timing{Every: "1h"}, plugin.Version{}, 5)
	if err != nil {
		t.Fatal(err)
	}
	store.UpdateSchedule(sch.ID, func(sch *tasks.Schedule) error {
		sch.Runs, sch.LastRun, sch.LastTaskID = 1, store.Now(), "t-20261224-080000-0001" // its record is gone
		sch.KeepOutput(sch.LastTaskID, store.Now(), output+"\x1b[2J\x1b]0;title\a")
		return nil
	})

	// Neither of these counts as telling the user.
	stdout, stderr := igor("", "-p", "hi")
	if stdout != "hello\n" || strings.Contains(stderr, result) {
		t.Errorf("-p printed %q and %q", stdout, stderr)
	}
	for range 2 {
		if stdout, _ := igor("", "-inbox"); !strings.Contains(stdout, result) || !strings.Contains(stdout, output+"␛[2J") || strings.Contains(stdout, "\x1b") || !strings.Contains(stdout, "igor-server is NOT running") {
			t.Errorf("-inbox: %q", stdout)
		}
	}

	if stdout, _ := igor("", "-task", sch.ID); !strings.Contains(stdout, "␛[2J") || strings.Contains(stdout, "\x1b") {
		t.Errorf("-task: %q", stdout)
	}

	stdout, stderr = igor("hi\n")
	if !strings.Contains(stderr, output) || strings.Contains(stderr, "\x1b") {
		t.Errorf("the chat should show the schedule's output safely: %q", stderr)
	}
	if shown, prompt := strings.Index(stderr, result), strings.Index(stderr, "\n> "); shown < 0 || shown > prompt {
		t.Errorf("the chat should show the inbox before its first prompt:\n%s", stderr)
	}
	if stdout != "hello\n" {
		t.Errorf("the chat's output: %q", stdout)
	}
	if _, stderr = igor(""); strings.Contains(stderr, result) || strings.Contains(stderr, "away") {
		t.Errorf("shown a second time:\n%s", stderr)
	}
	if stdout, _ := igor("", "-inbox"); !strings.Contains(stdout, "Nothing new since") {
		t.Errorf("-inbox afterwards: %q", stdout)
	}

	if len(requests) != 2 {
		t.Fatalf("%d requests to the model, want 2", len(requests))
	}
	for _, request := range requests {
		if strings.Contains(request, result) || strings.Contains(request, output) {
			t.Error("a task's result was sent to the model without it asking")
		}
	}
}
