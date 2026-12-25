package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// events writes server-sent events, one for each piece of JSON.
func events(pieces ...string) string {
	return "data: " + strings.Join(pieces, "\n\ndata: ") + "\n\n"
}

// streamed asks one kind of client for a reply that the
// server sends as body, and describes the deltas in short form.
func streamed(t *testing.T, api string, status int, body string) (reply Message, deltas []string, request map[string]any, err error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&request)
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	var client Client = &OpenAI{BaseURL: srv.URL, Model: "m"}
	if api == "ollama" {
		client = &Ollama{BaseURL: srv.URL, Model: "m"}
	}
	reply, err = Chat(context.Background(), client, []Message{{Role: RoleUser, Content: "hi"}}, nil, func(d Delta) {
		switch d.Kind {
		case DeltaThinking:
			deltas = append(deltas, "thinks "+d.Text)
		case DeltaContent:
			deltas = append(deltas, "says "+d.Text)
		case DeltaToolCall:
			deltas = append(deltas, fmt.Sprintf("calls %d %s %s", d.Index, d.Name, d.Text))
		}
	})
	return reply, deltas, request, err
}

func function(id, name, args string) ToolCall {
	return ToolCall{ID: id, Type: "function", Function: FunctionCall{Name: name, Arguments: args}}
}

func TestStreamingAReply(t *testing.T) {
	long := strings.Repeat("long ", 50_000) // more than any buffer holds
	want := Message{Role: RoleAssistant, Content: "Hello" + long, Usage: &Usage{PromptTokens: 120, CompletionTokens: 7}}
	for name, c := range map[string]struct{ api, body string }{
		"openai": {"openai", ": keep-alive\n\n" + events(
			`{"choices":[{"delta":{"role":"assistant","content":""}}]}`,
			`{"choices":[{"delta":{"reasoning":"hmm"}}]}`,
			`{"choices":[{"delta":{"content":"Hello"},"finish_reason":null}]}`,
			`{"choices":[{"delta":{"content":"`+long+`"},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":7}}`,
			`[DONE]`)},
		"openai, with the other name for thinking, CRLF and no space": {"openai", strings.ReplaceAll(strings.ReplaceAll(events(
			`{"choices":[{"delta":{"reasoning_content":"hmm","reasoning":"hmm"}}],"usage":null}`,
			`{"choices":[{"delta":{"content":"Hello"}}]}`,
			`{"choices":[{"delta":{"content":"`+long+`"}}],"usage":{"prompt_tokens":120,"completion_tokens":7}}`,
			`[DONE]`), "data: ", "data:"), "\n", "\r\n")},
		"ollama": {"ollama", `{"message":{"role":"assistant","content":"","thinking":"hmm"},"done":false}
{"message":{"role":"assistant","content":"Hello"},"done":false}
{"message":{"role":"assistant","content":"` + long + `"},"done":false}
{"message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":120,"eval_count":7}
`},
	} {
		reply, deltas, request, err := streamed(t, c.api, 200, c.body)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(reply, want) {
			t.Errorf("%s: reply %.200v, usage %+v", name, reply, reply.Usage)
		}
		if want := []string{"thinks hmm", "says Hello", "says " + long}; !reflect.DeepEqual(deltas, want) {
			t.Errorf("%s: deltas %.200q", name, deltas)
		}
		if request["stream"] != true {
			t.Errorf("%s: the request did not ask for a stream", name)
		}
		if options, _ := request["stream_options"].(map[string]any); c.api == "openai" && options["include_usage"] != true {
			t.Errorf("%s: the request did not ask for the token counts", name)
		}
	}
}

func TestStreamingToolCalls(t *testing.T) {
	first := function("a", "write_file", `{"content":"x","path":"y"}`)
	second := function("call_1", "list_files", "{}")
	for name, c := range map[string]struct {
		api, body string
		want      []ToolCall
		deltas    []string
	}{
		"in fragments, interleaved": {"openai", events(
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"write_file","arguments":""}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"content\":\"x\","}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"name":"list_files","arguments":"{"}},{"index":0,"function":{"arguments":"\"path\":\"y\"}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}`,
			`[DONE]`), []ToolCall{first, second},
			[]string{`calls 0 write_file `, `calls 0 write_file {"content":"x",`, `calls 1 list_files {`, `calls 0 write_file "path":"y"}`, `calls 1 list_files }`}},
		"whole, all with the same index": {"openai", events(
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"write_file","arguments":"{\"content\":\"x\",\"path\":\"y\"}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"b","type":"function","function":{"name":"write_file","arguments":"{}"}}]}}]}`,
			`[DONE]`), []ToolCall{first, function("b", "write_file", "{}")}, nil},
		"without an index, repeating the name": {"openai", events(
			`{"choices":[{"delta":{"tool_calls":[{"id":"a","function":{"name":"write_file","arguments":"{\"content\":\"x\","}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"a","function":{"name":"write_file","arguments":"\"path\":\"y\"}"}}]}}]}`,
			`[DONE]`), []ToolCall{first}, nil},
		"ollama": {"ollama", `{"message":{"content":"","tool_calls":[{"id":"a","function":{"name":"write_file","arguments":{"content":"x","path":"y"}}}]},"done":false}
{"message":{"content":"","tool_calls":[{"function":{"name":"list_files"}}]},"done":false}
{"message":{"content":""},"done":true}`, []ToolCall{first, second},
			[]string{`calls 0 write_file {"content":"x","path":"y"}`, `calls 1 list_files `}},
	} {
		reply, deltas, _, err := streamed(t, c.api, 200, c.body)
		if err != nil || !reflect.DeepEqual(reply.ToolCalls, c.want) || reply.Usage != nil {
			t.Errorf("%s: %+v, %v", name, reply, err)
		}
		if c.deltas != nil && !reflect.DeepEqual(deltas, c.deltas) {
			t.Errorf("%s: deltas %q", name, deltas)
		}
	}
}

// A reply that is not complete is a failure that the agent tries again.
func TestStreamsThatFail(t *testing.T) {
	const hello = `{"choices":[{"delta":{"content":"Hel"}}]}`
	const ollamaHello = `{"message":{"content":"Hel"},"done":false}` + "\n"
	for name, c := range map[string]struct {
		api, body string
		says      string
		retry     bool
	}{
		"openai error":                   {"openai", events(hello, `{"error":{"message":"bad tool call","type":"x","code":null}}`), "bad tool call", true},
		"openai error with a code":       {"openai", events(hello, `{"error":{"message":"overloaded","code":503}}`), "status 503: overloaded", true},
		"openai error as text":           {"openai", events(hello, `{"error":"bad tool call"}`), "bad tool call", true},
		"openai error that is no event":  {"openai", events(hello) + `{"error":{"message":"bad tool call"}}` + "\n", "bad tool call", true},
		"openai error only":              {"openai", `{"error":{"message":"bad tool call"}}`, "bad tool call", true},
		"openai error the client caused": {"openai", events(hello, `{"error":{"message":"too long","code":400}}`), "too long", false},
		"openai cut short":               {"openai", events(hello), "broke off", true},
		"openai cut short in a line":     {"openai", events(hello) + `data: {"choices":[{"del`, "broke off", true},
		"openai with nothing":            {"openai", "", "broke off", true},
		"openai nonsense":                {"openai", events(hello, "{nonsense}"), "not valid JSON", false},
		"openai web page":                {"openai", "<html>\nhello\n</html>", "neither JSON nor", false},
		"ollama error":                   {"ollama", ollamaHello + `{"error":"bad tool call"}` + "\n", "bad tool call", true},
		"ollama error only":              {"ollama", `{"error":"bad tool call"}`, "bad tool call", true},
		"ollama cut short":               {"ollama", ollamaHello + ollamaHello, "broke off", true},
		"ollama cut short after one":     {"ollama", ollamaHello, "broke off", true},
		"ollama cut short in a line":     {"ollama", ollamaHello + `{"message":{"con`, "broke off", true},
		"ollama with nothing":            {"ollama", "", "broke off", true},
		"ollama nonsense":                {"ollama", ollamaHello + "nonsense", "not valid JSON", false},
	} {
		reply, _, _, err := streamed(t, c.api, 200, c.body)
		if err == nil || !strings.Contains(err.Error(), c.says) || reply.Content != "" {
			t.Errorf("%s: %+v, %v", name, reply, err)
			continue
		}
		var status *StatusError
		if retry := errors.As(err, &status) && status.Retryable(); retry != c.retry {
			t.Errorf("%s: worth another try: %v", name, retry)
		}
	}
	for _, api := range []string{"openai", "ollama"} {
		_, _, _, err := streamed(t, api, 500, `{"error":"bad tool call"}`)
		var status *StatusError
		if !errors.As(err, &status) || status.Code != 500 || !strings.Contains(status.Detail, "bad tool call") {
			t.Errorf("%s, status 500: %v", api, err)
		}
	}
}

func TestServersThatDoNotStream(t *testing.T) {
	for api, body := range map[string]string{
		"openai": `
{
  "choices": [{"message": {"content": "hi", "reasoning": "hmm", "tool_calls": [{"function": {"name": "list_files", "arguments": "{}"}}]}}],
  "usage": {"prompt_tokens": 120, "completion_tokens": 7}
}`,
		"ollama": `
{
  "message": {"content": "hi", "thinking": "hmm", "tool_calls": [{"function": {"name": "list_files", "arguments": {}}}]},
  "prompt_eval_count": 120, "eval_count": 7
}`,
	} {
		want := Message{Role: RoleAssistant, Content: "hi", ToolCalls: []ToolCall{function("call_0", "list_files", "{}")}, Usage: &Usage{120, 7}}
		reply, deltas, _, err := streamed(t, api, 200, body)
		if err != nil || !reflect.DeepEqual(reply, want) {
			t.Errorf("%s: %+v, %v", api, reply, err)
		}
		if len(deltas) < 2 || deltas[0] != "thinks hmm" || deltas[1] != "says hi" {
			t.Errorf("%s: deltas %q", api, deltas)
		}
	}
	// Some never send [DONE], but do say why the reply ended.
	reply, _, _, err := streamed(t, "openai", 200, events(`{"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`))
	if err != nil || reply.Content != "hi" {
		t.Errorf("without [DONE]: %+v, %v", reply, err)
	}
}

// Nobody is listening, so the request is the one it always was.
func TestNoStreamWithoutAListener(t *testing.T) {
	for _, api := range []string{"openai", "ollama"} {
		var request map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewDecoder(r.Body).Decode(&request)
			io.WriteString(w, `{"choices":[{"message":{"content":"hi"}}],"message":{"content":"hi"}}`)
		}))
		var client Client = &OpenAI{BaseURL: srv.URL}
		if api == "ollama" {
			client = &Ollama{BaseURL: srv.URL}
		}
		reply, err := Chat(context.Background(), client, nil, nil, nil)
		srv.Close()
		if _, has := request["stream_options"]; err != nil || reply.Content != "hi" || request["stream"] != false || has {
			t.Errorf("%s: %v, request %v", api, err, request)
		}
	}
}

func TestCancellingAStream(t *testing.T) {
	for api, first := range map[string]string{
		"openai": events(`{"choices":[{"delta":{"content":"Hel"}}]}`),
		"ollama": `{"message":{"content":"Hel"},"done":false}` + "\n",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, first)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))
		var client Client = &OpenAI{BaseURL: srv.URL}
		if api == "ollama" {
			client = &Ollama{BaseURL: srv.URL}
		}
		ctx, cancel := context.WithCancel(context.Background())
		var cancelled time.Time
		_, err := Chat(ctx, client, nil, nil, func(Delta) { cancelled = time.Now(); cancel() })
		if took := time.Since(cancelled); !errors.Is(err, context.Canceled) || took > 2*time.Second {
			t.Errorf("%s: %v after %v", api, err, took)
		}
		srv.Close()
	}
}
