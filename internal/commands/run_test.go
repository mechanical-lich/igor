//go:build unix

package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func exec1(t *testing.T, c *Command, params map[string]any) *Ran {
	t.Helper()
	args, err := c.Fill(params)
	if err != nil {
		t.Fatal(err)
	}
	ran, err := c.Exec(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	return ran
}

func TestNoShellIsInvolved(t *testing.T) {
	c := one(t, `"run": ["printf", "[%s]", "x{p}y", "$HOME", "*"], "params": {"p": {"description": "P.", "pattern": ".*"}}`)
	for _, value := range []string{"$(echo hi)", "a;b", "`id`", "a b | c > d", `"'\`, "{p}"} {
		if ran := exec1(t, c, map[string]any{"p": value}); ran.Failure != "" || string(ran.Out.Text) != "[x"+value+"y][$HOME][*]" {
			t.Errorf("%s arrived as %q %s", value, ran.Out.Text, ran.Failure)
		}
	}
}

func TestWhatAProgramGets(t *testing.T) {
	t.Setenv("IGOR_API_KEY", "not for others")
	t.Setenv("IGOR_TEST_EXTRA", "wanted")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent")
	t.Setenv("LANG", "en_US.UTF-8")
	got := strings.Split(strings.TrimSpace(string(exec1(t, one(t, `"run": ["env"], "env": ["IGOR_TEST_EXTRA"]`), nil).Out.Text)), "\n")
	var names []string
	for _, line := range got {
		name, _, _ := strings.Cut(line, "=")
		names = append(names, name)
	}
	for _, name := range names {
		if !slices.Contains([]string{"PATH", "HOME", "USER", "LANG", "SSH_AUTH_SOCK", "IGOR_TEST_EXTRA"}, name) {
			t.Errorf("it got %s", name)
		}
	}
	for _, name := range []string{"PATH", "HOME", "LANG", "SSH_AUTH_SOCK", "IGOR_TEST_EXTRA"} {
		if !slices.Contains(names, name) {
			t.Errorf("it lacks %s", name)
		}
	}
	os.Unsetenv("SSH_AUTH_SOCK")
	if out := string(exec1(t, one(t, `"run": ["env"]`), nil).Out.Text); strings.Contains(out, "SSH_AUTH_SOCK") || strings.Contains(out, "EXTRA") {
		t.Errorf("got %s", out)
	}

	// An empty folder that is gone afterwards, and nothing to read.
	ran := exec1(t, one(t, `"run": ["sh", "-c", "pwd; ls -A | wc -l; cat; touch left"]`), nil)
	lines := strings.Fields(string(ran.Out.Text))
	if ran.Failure != "" || len(lines) != 2 || !strings.Contains(lines[0], "igor-command-") || lines[1] != "0" {
		t.Fatalf("got %q %s", ran.Out.Text, ran.Failure)
	}
	if _, err := os.Stat(lines[0]); err == nil {
		t.Error("the folder is still there")
	}
}

// gone waits for a process to end.
func gone(t *testing.T, pid int) {
	t.Helper()
	for range 200 {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("process %d is still running", pid)
	syscall.Kill(pid, syscall.SIGKILL)
}

func TestEverythingIsStoppedAtTheTimeLimit(t *testing.T) {
	c := one(t, `"run": ["sh", "-c", "sleep 60 & echo $!; echo working >&2; wait"]`)
	c.Timeout = 300 * time.Millisecond
	start := time.Now()
	ran := exec1(t, c, nil)
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("it took %s", took)
	}
	if !strings.Contains(ran.Failure, "was stopped after 300ms, the limit set by its timeout_seconds") || string(ran.Err.Text) != "working\n" {
		t.Errorf("got %q, %q", ran.Failure, ran.Err.Text)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(ran.Out.Text)))
	if err != nil {
		t.Fatal(err)
	}
	gone(t, pid)
}

func TestACancelledCallStopsEverything(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pid")
	c := one(t, `"run": ["sh", "-c", "sleep 60 & echo $! > `+file+`.new; mv `+file+`.new `+file+`; wait"]`)
	ctx, cancel := context.WithCancel(context.Background())
	var pid int
	go func() {
		defer cancel()
		for range 500 {
			if data, err := os.ReadFile(file); err == nil {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if _, err := c.Exec(ctx, []string{c.run[1], c.run[2]}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	if pid == 0 {
		t.Fatal("it never started")
	}
	gone(t, pid)
	if _, err := c.Exec(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("already cancelled: %v", err)
	}
}

func TestWhatIsLeftRunningIsStoppedToo(t *testing.T) {
	ran := exec1(t, one(t, `"run": ["sh", "-c", "sleep 60 & echo $!"]`), nil)
	if ran.Failure != "" {
		t.Errorf("the program itself did well: %s", ran.Failure)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(ran.Out.Text)))
	gone(t, pid)
}

func TestOutputAndFailure(t *testing.T) {
	ran := exec1(t, one(t, `"run": ["sh", "-c", "printf 0123456789; printf abcdef"], "max_output_bytes": 12`), nil)
	if string(ran.Out.Text) != "0123456789ab" || ran.Out.Total != 16 || !ran.Out.Cut() || ran.Failure != "" {
		t.Errorf("got %q of %d %s", ran.Out.Text, ran.Out.Total, ran.Failure)
	}
	ran = exec1(t, one(t, `"run": ["sh", "-c", "echo out; echo bad >&2; exit 3"]`), nil)
	if ran.Failure != "failed with exit status 3" || string(ran.Err.Text) != "bad\n" || string(ran.Out.Text) != "out\n" || ran.Out.Cut() {
		t.Errorf("got %+v", ran)
	}
	if ran = exec1(t, one(t, `"run": ["false"]`), nil); ran.Failure != "failed with exit status 1" {
		t.Errorf("got %q", ran.Failure)
	}
	if ran = exec1(t, one(t, `"run": ["sh", "-c", "head -c 9000 /dev/zero >&2; exit 1"]`), nil); len(ran.Err.Text) != maxErrorOutput || !ran.Err.Cut() {
		t.Errorf("standard error: %d of %d", len(ran.Err.Text), ran.Err.Total)
	}
}
