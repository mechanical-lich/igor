package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

// What OpenRouter does differently from a local server, as its documentation
// has it.

func TestExtraBodyIsAddedToEveryRequest(t *testing.T) {
	values := map[string]string{
		"provider":  `{"zdr":true,"order":["b","a"],"data_collection":"deny","max_price":{"prompt":0.10}}`,
		"reasoning": `{"effort":"low"}`,
		"seed":      `12345678901234567890`, // more than a float64 can hold
		"penalty":   `1.50`,
		"nothing":   `null`,
		"a \"b\"":   `false`,
	}
	extra := map[string]json.RawMessage{}
	for name, value := range values {
		extra[name] = json.RawMessage(value)
	}
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		io.WriteString(w, `{"choices":[{"message":{"content":"hi"}}]}`)
	}))
	defer srv.Close()
	client := FromConfig(config.Model{API: config.APIOpenAI, BaseURL: srv.URL, Name: "m", ReasoningEffort: "high", ExtraBody: extra}, "")

	for name, onDelta := range map[string]func(Delta){"whole": nil, "streamed": func(Delta) {}} {
		if _, err := Chat(context.Background(), client, []Message{{Role: RoleUser, Content: "hi"}}, nil, onDelta); err != nil {
			t.Fatal(name, err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatalf("%s: %v in %s", name, err, body)
		}
		for field, want := range values {
			if string(got[field]) != want {
				t.Errorf("%s: %s is %s, want %s", name, field, got[field], want)
			}
		}
		if string(got["model"]) != `"m"` || string(got["reasoning_effort"]) != `"high"` || !strings.Contains(string(got["messages"]), "hi") || (string(got["stream"]) == "true") != (onDelta != nil) {
			t.Errorf("%s: igor's own fields are not right: %s", name, body)
		}
	}
}

func TestWhatHeadersSayAboutRetrying(t *testing.T) {
	const refusal = `{"error":{"message":"slow down","code":429}}`
	type header = map[string]string
	for name, c := range map[string]struct {
		status int
		header header
		body   string
		retry  bool
		after  time.Duration
	}{
		"rate limited":                 {429, nil, refusal, true, 0},
		"rate limited, with a wait":    {429, header{"Retry-After": "7"}, refusal, true, 7 * time.Second},
		"not to be retried":            {429, header{"X-Should-Retry": "false", "Retry-After": "7"}, refusal, false, 7 * time.Second},
		"failed, not to be retried":    {503, header{"X-Should-Retry": "false"}, "{}", false, 0},
		"to be retried":                {429, header{"X-Should-Retry": "true"}, refusal, true, 0},
		"overloaded, with a wait":      {503, header{"Retry-After": "2"}, "{}", true, 2 * time.Second},
		"timed out":                    {408, nil, "{}", true, 0},
		"out of credit":                {402, header{"Retry-After": "7"}, "{}", false, 7 * time.Second},
		"a wait that makes no sense":   {429, header{"Retry-After": "soon"}, refusal, true, 0},
		"a wait in the past":           {429, header{"Retry-After": "-5"}, refusal, true, 0},
		"rate limited under a success": {200, header{"Retry-After": "7"}, refusal, true, 7 * time.Second},
		"in a stream":                  {200, nil, events(`{"choices":[{"delta":{"content":"Hel"}}]}`, `{"error":{"message":"slow down","code":429},"choices":[{"delta":{"content":""},"finish_reason":"error"}]}`), true, 0},
		"out of credit in a stream":    {200, nil, events(`{"choices":[{"delta":{"content":"Hel"}}]}`, `{"error":{"message":"no credit","code":402}}`), false, 0},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for field, value := range c.header {
				w.Header().Set(field, value)
			}
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		}))
		clients := map[string]Client{"openai": &OpenAI{BaseURL: srv.URL}, "ollama": &Ollama{BaseURL: srv.URL}}
		if c.status == 200 {
			delete(clients, "ollama") // which reports errors in another form
		}
		for api, client := range clients {
			for _, onDelta := range []func(Delta){nil, func(Delta) {}} {
				if onDelta == nil && strings.HasPrefix(c.body, "data:") {
					continue
				}
				_, err := Chat(context.Background(), client, nil, nil, onDelta)
				var status *StatusError
				if !errors.As(err, &status) || status.Retryable() != c.retry || status.RetryAfter != c.after {
					t.Errorf("%s, %s, streamed %v: got %#v", name, api, onDelta != nil, err)
				}
			}
		}
		srv.Close()
	}

	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Duration{
		"Thu, 24 Dec 2026 10:00:30 GMT": 30 * time.Second, "Thu, 24 Dec 2026 09:00:00 GMT": 0, "9000000000000000": 365 * 24 * time.Hour, "": 0,
	} {
		if got := retryAfter(value, now); got != want {
			t.Errorf("Retry-After %q: got %v, want %v", value, got, want)
		}
	}
}

func TestThinkingFromReasoningDetails(t *testing.T) {
	const details = `"reasoning_details":[{"type":"reasoning.text","text":"hm","signature":"s"},{"type":"reasoning.encrypted","data":"SECRET"},{"type":"reasoning.summary","summary":"m"}]`
	for name, c := range map[string]struct {
		body string
		want string
	}{
		"streamed": {events(`{"choices":[{"delta":{`+details+`}}]}`,
			`{"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":"!"}]}}]}`, `{"choices":[{"delta":{"content":"hi"}}]}`, `[DONE]`), "hmm!"},
		"streamed under both names": {events(`{"choices":[{"delta":{"reasoning":"hmm",`+details+`}}]}`, `{"choices":[{"delta":{"content":"hi"}}]}`, `[DONE]`), "hmm"},
		"streamed under one name and then the other": {events(`{"choices":[{"delta":{"reasoning":"hmm"}}]}`, `{"choices":[{"delta":{`+details+`}}]}`,
			`{"choices":[{"delta":{"content":"hi"}}]}`, `[DONE]`), "hmm"},
		"streamed the other way round": {events(`{"choices":[{"delta":{`+details+`}}]}`, `{"choices":[{"delta":{"reasoning":"hmm"}}]}`,
			`{"choices":[{"delta":{"content":"hi"}}]}`, `[DONE]`), "hmm"},
		"whole":                  {`{"choices":[{"message":{"content":"hi",` + details + `}}]}`, "hm\nm"},
		"whole under both names": {`{"choices":[{"message":{"content":"hi","reasoning":"hmm",` + details + `}}]}`, "hmm"},
		"only encrypted":         {`{"choices":[{"message":{"content":"hi","reasoning_details":[{"type":"reasoning.encrypted","data":"SECRET"}]}}]}`, ""},
		"null":                   {`{"choices":[{"message":{"content":"hi","reasoning_details":null}}]}`, ""},
		"in an unknown form":     {`{"choices":[{"message":{"content":"hi","reasoning_details":{"text":5}}}]}`, ""},
	} {
		reply, deltas, _, err := streamed(t, "openai", 200, c.body)
		if err != nil || !reflect.DeepEqual(reply, Message{Role: RoleAssistant, Content: "hi"}) {
			t.Errorf("%s: %+v, %v", name, reply, err)
		}
		thoughts := ""
		for _, d := range deltas {
			if text, ok := strings.CutPrefix(d, "thinks "); ok {
				thoughts += text
			}
		}
		if thoughts != c.want {
			t.Errorf("%s: thinking %q, want %q", name, thoughts, c.want)
		}
	}
}
