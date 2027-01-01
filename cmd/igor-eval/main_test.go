package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

// TestMain lets the tests run igor-eval itself: they start this test program
// again with IGOR_TEST_MAIN set.
func TestMain(m *testing.M) {
	if os.Getenv("IGOR_TEST_MAIN") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestUnloadAndThinkingWarning(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	loaded := true
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.URL.Path)
		switch r.URL.Path {
		case "/api/ps":
			if loaded {
				io.WriteString(w, `{"models":[{"name":"old:latest","model":"old:latest"}]}`)
			} else {
				io.WriteString(w, `{"models":[]}`)
			}
		case "/api/generate":
			loaded = false
			io.WriteString(w, `{"done":true,"done_reason":"unload"}`)
		case "/api/show":
			io.WriteString(w, `{"thinking":{"values":[false,true],"default":true}}`)
		case "/api/chat":
			io.WriteString(w, `{"message":{"role":"assistant","content":"42"},"done":true}`)
		}
	}))
	defer ollama.Close()

	dir := t.TempDir()
	write := func(name string, value any) {
		raw, _ := json.Marshal(value)
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("igor.json", map[string]any{"home": "home", "model": map[string]any{
		"api": "ollama", "base_url": ollama.URL + "/v1", "name": "m", "reasoning_effort": "low"}})
	write("tasks.json", []map[string]any{{"name": "t", "prompt": "?", "expect": []string{"42"}}})
	// eval runs igor-eval and returns what it printed and the paths it asked for.
	eval := func(args ...string) (out string, requested []string, ok bool) {
		mu.Lock()
		requests = nil
		mu.Unlock()
		cmd := exec.Command(os.Args[0], append([]string{"-tasks", "tasks.json", "-fixtures", "", "-runs", "1", "-out", "out"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "IGOR_TEST_MAIN=1")
		raw, err := cmd.CombinedOutput()
		mu.Lock()
		defer mu.Unlock()
		return string(raw), requests, err == nil
	}

	out, asked, ok := eval()
	if !ok || slices.Contains(asked, "/api/ps") || slices.Contains(asked, "/api/generate") || strings.Contains(out, "nloaded") {
		t.Errorf("without -unload: requests %q\n%s", asked, out)
	}
	report, _ := os.ReadFile(filepath.Join(dir, "out", "report.txt"))
	if strings.Count(out, "It has no levels") != 2 || !strings.Contains(string(report), "It has no levels") {
		t.Errorf("the warning should be at the start and in the report:\n%s", out)
	}

	// A mistake must not cost anyone their model.
	if out, asked, ok := eval("-unload", "-runs", "0"); ok || slices.Contains(asked, "/api/generate") {
		t.Errorf("unloaded for nothing: requests %q\n%s", asked, out)
	}

	out, asked, ok = eval("-unload")
	unloaded, chat := slices.Index(asked, "/api/generate"), slices.Index(asked, "/api/chat")
	if !ok || unloaded < 0 || unloaded > chat || !strings.Contains(out, "Unloaded from "+ollama.URL+"/v1: old:latest\n") {
		t.Errorf("with -unload: requests %q\n%s", asked, out)
	}
}

func TestUnloadMessages(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, answer) }))
	defer srv.Close()
	for body, want := range map[string]string{
		`{"models":[]}`:                    "Nothing to unload: " + srv.URL + "/v1 has no models loaded.\n",
		`{"error":"no"}`:                   "Warning: nothing was unloaded from " + srv.URL + "/v1: igor can only do this on Ollama",
		`{"models":[{"model":"b\u001b"}]}`: "Warning: still loaded: b␛. Something else may be using the server",
	} {
		answer = body
		var out bytes.Buffer
		unloadModels(t.Context(), &out, config.Model{API: config.APIOpenAI, BaseURL: srv.URL + "/v1"}, 50*time.Millisecond)
		if !strings.HasPrefix(out.String(), want) {
			t.Errorf("%s: %q, want %q", body, out.String(), want)
		}
	}
}

// With -n make prints the commands. It still runs the loop over the profiles,
// because that calls make again, but no eval.
func TestMakefileUnloadsBetweenProfiles(t *testing.T) {
	tool, err := exec.LookPath("make")
	if err != nil {
		t.Skip("there is no make here")
	}
	// Reading it here has the go command run this again when it changes.
	if _, err := os.ReadFile("../../Makefile"); err != nil {
		t.Fatal(err)
	}
	commands := func(args ...string) (unloading []bool, out string) {
		cmd := exec.Command(tool, append([]string{"-n", "-C", "../.."}, args...)...)
		// This may be running under make itself, with variables of its own.
		cmd.Env = slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "MAKE") || strings.HasPrefix(s, "MFLAGS") })
		raw, _ := cmd.CombinedOutput()
		for _, line := range regexp.MustCompile(`(?m)^go run ./cmd/igor-eval .*`).FindAllString(string(raw), -1) {
			unloading = append(unloading, slices.Contains(strings.Fields(line), "-unload"))
		}
		return unloading, string(raw)
	}
	for _, c := range []struct {
		args []string
		want []bool
	}{
		{[]string{"eval-profiles", "PROFILES=a b"}, []bool{true, true}},
		{[]string{"eval-profiles", "PROFILES=a b", "UNLOAD=no"}, []bool{false, false}},
		{[]string{"eval-profiles", "PROFILES=a", "SUITE=plugins"}, []bool{true, true}},
		{[]string{"eval"}, []bool{false}},
		{[]string{"eval-writing"}, []bool{false}},
		{[]string{"eval-plugins"}, []bool{false, false}},
		{[]string{"eval", "UNLOAD=yes"}, []bool{true}},
		{[]string{"eval-profiles", "PROFILES=a", "UNLOAD=maybe"}, nil},
	} {
		if got, out := commands(c.args...); !slices.Equal(got, c.want) {
			t.Errorf("make %v: -unload %v, want %v\n%s", c.args, got, c.want, out)
		}
	}
}
