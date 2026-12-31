package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestThinkingWarnings(t *testing.T) {
	var mu sync.Mutex
	shows, hang, broken := 0, false, false
	release := make(chan struct{})
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/show" {
			io.WriteString(w, `{"message":{"role":"assistant","content":"hello"},"done":true}`)
			return
		}
		mu.Lock()
		shows++
		wait, fail := hang, broken
		mu.Unlock()
		if wait {
			<-release
		}
		if fail {
			http.Error(w, "out of order", 500)
			return
		}
		io.WriteString(w, `{"thinking":{"values":[false,true],"default":true}}`)
	}))
	defer ollama.Close()
	defer close(release)

	c := newCommand(t)
	config, _ := json.Marshal(map[string]any{"home": "home", "profile": "bad",
		"model": map[string]any{"api": "ollama", "base_url": ollama.URL},
		"profiles": map[string]any{
			"bad":   map[string]any{"model": map[string]any{"name": "m", "reasoning_effort": "low"}},
			"good":  map[string]any{"model": map[string]any{"name": "m", "reasoning_effort": "none"}},
			"worse": map[string]any{"model": map[string]any{"name": "m", "reasoning_effort": "high"}},
		}})
	c.write("igor.json", string(config))
	asked := func() int { // since the last time
		mu.Lock()
		defer mu.Unlock()
		n := shows
		shows = 0
		return n
	}

	stdout, _, _ := c.run("", "-profiles")
	if n := asked(); n != 3 || strings.Count(stdout, `    warning: reasoning_effort "`) != 2 {
		t.Errorf("-profiles made %d requests:\n%s", n, stdout)
	}

	// Not knowing is not the same as all being well.
	mu.Lock()
	broken = true
	mu.Unlock()
	stdout, _, _ = c.run("", "-profiles")
	if asked(); strings.Count(stdout, "    could not check reasoning_effort: ") != 3 || !strings.Contains(stdout, "out of order") {
		t.Errorf("-profiles with a server that fails:\n%s", stdout)
	}
	mu.Lock()
	broken = false
	mu.Unlock()

	// Going back to a profile does not ask or warn again.
	_, stderr, _ := c.run("hi\n/profile worse\n/profile bad\nhi\n", "-plain")
	bad, worse := strings.Index(stderr, "warning: profile bad: "), strings.Index(stderr, "warning: profile worse: ")
	if n := asked(); n != 2 || bad < 0 || bad > worse || strings.Count(stderr, "warning: ") != 2 {
		t.Errorf("-plain made %d requests:\n%s", n, stderr)
	}

	stdout, _, code := c.run("", "-p", "hi", "-profile", "good")
	if n := asked(); stdout != "hello\n" || code != 0 || n > 1 {
		t.Errorf("-p: %q, exit %d, %d requests", stdout, code, n)
	}

	mu.Lock()
	hang = true
	mu.Unlock()
	for _, args := range [][]string{{"-plain"}, {"-p", "hi"}} {
		began := time.Now()
		stdout, stderr, code := c.run("hi\n", args...)
		if took := time.Since(began); stdout != "hello\n" || code != 0 || took > 2500*time.Millisecond || strings.Contains(stderr, "warning") {
			t.Errorf("%v, with a server that does not say: %q, exit %d after %v\n%s", args, stdout, code, took, stderr)
		}
	}
}
