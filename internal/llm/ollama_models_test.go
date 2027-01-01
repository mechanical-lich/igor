package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

// fakeOllama imitates what Ollama answers about its models.
type fakeOllama struct {
	*httptest.Server
	mu       sync.Mutex
	loaded   []string
	stuck    []string // never unloaded
	refuses  string   // a model it answers with an error for
	show     string   // the answer to /api/show
	requests []string
	auth     []string
}

func newFakeOllama(t *testing.T, loaded ...string) *fakeOllama {
	f := &fakeOllama{loaded: loaded}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		switch r.Method + " " + r.URL.Path {
		case "GET /api/ps":
			models := []map[string]any{}
			for _, name := range f.loaded {
				models = append(models, map[string]any{"name": name, "model": name, "size": 1, "size_vram": 1, "expires_at": "2026-12-31T00:00:00Z"})
			}
			json.NewEncoder(w).Encode(map[string]any{"models": models})
		case "POST /api/generate":
			var req struct {
				Model     string `json:"model"`
				KeepAlive *int   `json:"keep_alive"`
			}
			if json.Unmarshal(body, &req) != nil || req.KeepAlive == nil || *req.KeepAlive != 0 {
				http.Error(w, "that would load the model", 400)
				return
			}
			if req.Model == f.refuses {
				http.Error(w, `{"error":"model not found"}`, 404)
				return
			}
			if !slices.Contains(f.stuck, req.Model) {
				f.loaded = slices.DeleteFunc(f.loaded, func(name string) bool { return name == req.Model })
			}
			fmt.Fprintf(w, `{"model":%q,"response":"","done":true,"done_reason":"unload"}`, req.Model)
		case "POST /api/show":
			io.WriteString(w, f.show)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// onBoth runs a test on Ollama's own API and on its OpenAI-compatible one.
func onBoth(t *testing.T, url string, test func(t *testing.T, m config.Model)) {
	for _, m := range []config.Model{
		{API: config.APIOllama, BaseURL: url, Name: "m:latest"},
		{API: config.APIOllama, BaseURL: url + "/v1", Name: "m:latest"},
		{API: config.APIOpenAI, BaseURL: url + "/v1/", Name: "m:latest"},
	} {
		t.Run(m.API+strings.TrimPrefix(m.BaseURL, url), func(t *testing.T) { test(t, m) })
	}
}

func TestUnload(t *testing.T) {
	f := newFakeOllama(t)
	onBoth(t, f.URL, func(t *testing.T, m config.Model) {
		f.loaded, f.requests, f.auth = nil, nil, nil
		gone, left, err := Unload(context.Background(), m, "", time.Second)
		if len(gone)+len(left) != 0 || err != nil || !reflect.DeepEqual(f.requests, []string{"GET /api/ps"}) {
			t.Errorf("nothing loaded: gone %v, left %v, %v; requests %q", gone, left, err, f.requests)
		}

		f.loaded = []string{"a:latest", "hf.co/x/b:Q4"}
		gone, left, err = Unload(context.Background(), m, "key", 5*time.Second)
		if !reflect.DeepEqual(gone, []string{"a:latest", "hf.co/x/b:Q4"}) || len(left) != 0 || err != nil {
			t.Errorf("two loaded: gone %v, left %v, %v", gone, left, err)
		}
		if f.auth[len(f.auth)-1] != "Bearer key" {
			t.Errorf("the key was not sent: %q", f.auth)
		}
	})
}

func TestUnloadThatDoesNotFinish(t *testing.T) {
	f := newFakeOllama(t, "a", "busy")
	f.stuck = []string{"busy"}
	m := config.Model{API: config.APIOllama, BaseURL: f.URL}
	began := time.Now()
	gone, left, err := Unload(context.Background(), m, "", 400*time.Millisecond)
	if !reflect.DeepEqual(gone, []string{"a"}) || !reflect.DeepEqual(left, []string{"busy"}) || err != nil {
		t.Errorf("gone %v, left %v, %v", gone, left, err)
	}
	if took := time.Since(began); took < 400*time.Millisecond || took > 3*time.Second {
		t.Errorf("waited %v", took)
	}

	// There is no point in waiting for a model the server will not unload.
	f.loaded, f.refuses = []string{"odd"}, "odd"
	began = time.Now()
	gone, left, err = Unload(context.Background(), m, "", time.Minute)
	if len(gone) != 0 || !reflect.DeepEqual(left, []string{"odd"}) || err == nil || !strings.Contains(err.Error(), "odd: ") || time.Since(began) > 10*time.Second {
		t.Errorf("refused: gone %v, left %v, %v after %v", gone, left, err, time.Since(began))
	}
}

func TestUnloadOnAnotherServer(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"not found":     http.NotFound,
		"error as 200":  func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"error":"Unexpected endpoint"}`) },
		"a web page":    func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html>") },
		"another shape": func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"models":"none"}`) },
	} {
		var posts int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				posts++
			}
			answer(w, r)
		}))
		gone, left, err := Unload(context.Background(), config.Model{API: config.APIOpenAI, BaseURL: srv.URL + "/v1"}, "", time.Minute)
		srv.Close()
		if len(gone)+len(left) != 0 || err == nil || posts != 0 {
			t.Errorf("%s: gone %v, left %v, %v, %d posts", name, gone, left, err, posts)
		}
	}
	// The address alone rules it out, so nothing is asked.
	f := newFakeOllama(t, "a")
	if _, _, err := Unload(context.Background(), config.Model{API: config.APIOpenAI, BaseURL: f.URL + "/api"}, "", time.Minute); err == nil || len(f.requests) != 0 {
		t.Errorf("no /v1: %v, requests %q", err, f.requests)
	}
}

const (
	both   = "both"
	native = config.APIOllama
	compat = config.APIOpenAI
)

func TestThinkingWarning(t *testing.T) {
	const (
		levels   = `{"thinking":{"values":[false,"low","medium","xhigh"],"default":"medium"}}`
		onOff    = `{"thinking":{"values":[false,true],"default":true}}`
		noOff    = `{"thinking":{"values":["low","medium","high"],"default":"medium"},"details":{"family":"gptoss"}}`
		alwaysOn = `{"thinking":{"values":[true],"default":true}}`
		never    = `{"thinking":{"values":[false],"default":false}}`
		old      = `{"capabilities":["completion","tools"],"modified_at":"2026-01-01T00:00:00Z"}`
		oldThink = `{"capabilities":["completion","thinking"],"modified_at":"2026-01-01T00:00:00Z"}`
		imitator = `{"capabilities":["completion"],"details":{"family":""}}`
	)
	f := newFakeOllama(t)
	for _, c := range []struct {
		show, effort string
		// What has to be in the warning on each API; nil for no warning.
		native, compat []string
		unclear        string // the API on which igor should say that it cannot tell
	}{
		{levels, "", nil, nil, ""},
		{levels, "low", nil, nil, ""},
		{levels, "none", nil, nil, ""},
		{levels, "high",
			[]string{`accepts "low", "medium", "xhigh", and "none" for no thinking`, `igor sends think: "high"`, `default instead: "medium"`},
			[]string{`igor sends reasoning_effort "high"`, `default instead: "medium"`}, ""},
		{onOff, "none", nil, nil, ""},
		{onOff, "low",
			[]string{"has no levels", `"none" turns its thinking off`, `sends think: "low"`, "default instead: thinking on"},
			[]string{"has no levels", `sends reasoning_effort "low"`, "takes that as thinking on"}, ""},
		{noOff, "high", nil, nil, ""},
		{noOff, "none",
			[]string{`accepts "low", "medium", "high", and its thinking cannot be turned off`, "sends think: false", `takes that as "low"`},
			[]string{`sends reasoning_effort "none"`, `takes that as "low"`}, ""},
		{noOff, "max", []string{`takes that as "high"`}, []string{`takes that as "high"`}, ""},
		{noOff, "minimal", []string{"refuses the request"}, []string{`takes that as "low"`}, ""},
		{alwaysOn, "none", []string{"always on", "takes that as thinking on"}, []string{"always on", "takes that as thinking on"}, ""},
		{never, "none", nil, nil, ""},
		{never, "low", []string{"does not think", "Leave reasoning_effort out"}, []string{"does not think"}, ""},
		{old, "none", nil, nil, ""},
		{old, "low", []string{"does not think"}, []string{"does not think"}, ""},
		{oldThink, "low", nil, nil, both},
		{imitator, "low", nil, nil, native},
		{`{"thinking":{"values":[1,2],"default":1}}`, "low", nil, nil, both},
		{`{"thinking":{"values":["high"],"default":"gone"}}`, "low", nil, nil, both},
		{`{"error":"Unexpected endpoint"}`, "low", nil, nil, native},
		{`<html>`, "low", nil, nil, native},
		{`{"thinking":["low"]}`, "low", nil, nil, both}, // a form igor does not know
	} {
		f.show = c.show
		onBoth(t, f.URL, func(t *testing.T, m config.Model) {
			f.requests = nil
			m.ReasoningEffort = c.effort
			got, err := ThinkingWarning(context.Background(), config.Config{Profile: "p", Model: m})
			// On the other API these answers show that it is not Ollama.
			if unclear := c.unclear == both || c.unclear == m.API; (err != nil) != unclear {
				t.Errorf("%s with %q: error %v", c.show, c.effort, err)
			}
			want := c.native
			if m.API == compat {
				want = c.compat
			}
			if (got == "") != (want == nil) || got != "" && !strings.HasPrefix(got, fmt.Sprintf(`profile p: reasoning_effort %q does not suit the model "m:latest". `, c.effort)) {
				t.Errorf("%s with %q: %q", c.show, c.effort, got)
			}
			for _, part := range want {
				if !strings.Contains(got, part) {
					t.Errorf("%s with %q: %q does not say %q", c.show, c.effort, got, part)
				}
			}
			asked := []string{`POST /api/show {"model":"m:latest"}`}
			if c.effort == "" {
				asked = nil
			}
			if !reflect.DeepEqual(f.requests, asked) {
				t.Errorf("requests %q", f.requests)
			}
		})
	}
}

// The warnings say what igor sends, so they have to change if that does.
func TestThinkingWarningSaysWhatIsSent(t *testing.T) {
	f := newFakeOllama(t)
	f.show = `{"thinking":{"values":["deep"],"default":"deep"}}`
	for _, effort := range []string{"none", "low"} {
		m := config.Model{Name: "m", BaseURL: f.URL + "/v1", ReasoningEffort: effort}
		m.API = native
		think, _ := json.Marshal(FromConfig(m, "").(*Ollama).request(nil, nil).Think)
		if got, _ := ThinkingWarning(context.Background(), config.Config{Model: m}); !strings.Contains(got, "igor sends think: "+string(think)+",") {
			t.Errorf("sent think %s, but: %s", think, got)
		}
		m.API = compat
		sent := FromConfig(m, "").(*OpenAI).request(nil, nil).ReasoningEffort
		if got, _ := ThinkingWarning(context.Background(), config.Config{Model: m}); !strings.Contains(got, fmt.Sprintf("igor sends reasoning_effort %q,", sent)) {
			t.Errorf("sent reasoning_effort %q, but: %s", sent, got)
		}
	}
}

func TestThinkingWarningWithoutAnAnswer(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	for _, url := range []string{down.URL, slow.URL} {
		onBoth(t, url, func(t *testing.T, m config.Model) {
			m.ReasoningEffort = "low"
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			began := time.Now()
			if got, err := ThinkingWarning(ctx, config.Config{Model: m}); got != "" || err == nil || time.Since(began) > 2*time.Second {
				t.Errorf("%q after %v", got, time.Since(began))
			}
		})
	}

	// Addresses and settings that rule the question out: nothing is sent.
	f := newFakeOllama(t)
	f.show = `{"thinking":{"values":[false],"default":false}}`
	for _, m := range []config.Model{
		{API: compat, BaseURL: f.URL + "/other"},
		{API: compat, BaseURL: f.URL + "/v1", ExtraBody: map[string]json.RawMessage{"reasoning": json.RawMessage(`{"effort":"high"}`)}},
	} {
		m.ReasoningEffort = "low"
		if got, err := ThinkingWarning(context.Background(), config.Config{Model: m}); got != "" || err != nil || len(f.requests) != 0 {
			t.Errorf("%+v: %q, requests %q", m, got, f.requests)
		}
	}
}

// The answers of a real server, Ollama 0.40.26, about its models.
func TestThinkingWarningWithRealAnswers(t *testing.T) {
	const (
		gemma4    = `{"capabilities": ["completion", "vision", "audio", "tools", "thinking"], "thinking": {"values": [false, true], "default": true}}`
		gemma4big = `{"capabilities": ["completion", "vision", "tools", "thinking"], "thinking": {"values": [false, true], "default": true}}`
		qwen4     = `{"capabilities": ["completion", "vision", "tools", "thinking"], "thinking": {"values": [false, "off", "low", "high", "xhigh"], "default": "high"}}`
		muse      = `{"capabilities": ["completion", "vision", "tools", "thinking"], "thinking": {"values": ["low", "medium", "high", "xhigh"], "default": "xhigh"}}`
	)
	f := newFakeOllama(t)
	for _, c := range []struct{ show, effort, want string }{
		{gemma4, "low", "has no levels"},
		{gemma4, "none", ""},
		{gemma4big, "none", ""},
		{gemma4big, "low", "has no levels"},
		{qwen4, "low", ""},
		{qwen4, "off", ""},
		{qwen4, "none", ""},
		{qwen4, "medium", `default instead: "high"`},
		{muse, "low", ""},
		{muse, "none", `takes that as "low"`},
	} {
		f.show = c.show
		onBoth(t, f.URL, func(t *testing.T, m config.Model) {
			m.ReasoningEffort = c.effort
			got, err := ThinkingWarning(context.Background(), config.Config{Model: m})
			if err != nil || (got == "") != (c.want == "") || !strings.Contains(got, c.want) && !(m.API == compat && strings.Contains(got, "thinking on")) {
				t.Errorf("%s with %q: %q, %v", c.show, c.effort, got, err)
			}
		})
	}
}
