package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
)

func TestFromConfigPicksClientByAPI(t *testing.T) {
	if _, ok := FromConfig(config.Model{API: config.APIOpenAI}, "").(*OpenAI); !ok {
		t.Error("api openai should give the OpenAI client")
	}
	zero := 0
	c, ok := FromConfig(config.Model{API: config.APIOllama, DraftNumPredict: &zero}, "").(*Ollama)
	if !ok || c.DraftNumPredict == nil || *c.DraftNumPredict != 0 {
		t.Errorf("api ollama should give the Ollama client and keep draft_num_predict 0: %+v", c)
	}
}

func TestOllamaChat(t *testing.T) {
	var raw map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/api/chat" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		raw = nil
		json.NewDecoder(r.Body).Decode(&raw)
		w.Write([]byte(`{"message":{"role":"assistant","content":"","tool_calls":[
			{"id":"c2","function":{"name":"read_file","arguments":{"path":"b"}}},
			{"function":{"name":"list_files"}}]},"prompt_eval_count":120,"eval_count":7}`))
	}))
	defer srv.Close()

	draft, temp := 0, 0.0
	client := &Ollama{BaseURL: srv.URL + "/v1/", Model: "m", APIKey: "k", ReasoningEffort: "none", DraftNumPredict: &draft, Temperature: &temp}
	reply, err := client.Chat(context.Background(), []Message{
		{Role: RoleUser, Content: "hi"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{
			{ID: "c1", Type: "function", Function: FunctionCall{Name: "read_file", Arguments: `{"path":"a"}`}},
			{ID: "bad", Type: "function", Function: FunctionCall{Name: "read_file", Arguments: `{"path":`}},
		}},
		{Role: RoleTool, ToolCallID: "c1", Content: "41"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	options := raw["options"].(map[string]any)
	if options["draft_num_predict"] != 0.0 || options["temperature"] != 0.0 {
		t.Errorf("zero options must be sent: %v", options)
	}
	if _, ok := options["top_p"]; ok {
		t.Error("top_p should be omitted when unset")
	}
	if raw["think"] != false || raw["stream"] != false || auth != "Bearer k" {
		t.Errorf("think=%v stream=%v auth=%q", raw["think"], raw["stream"], auth)
	}
	msgs := raw["messages"].([]any)
	calls := msgs[1].(map[string]any)["tool_calls"].([]any)
	args := func(i int) map[string]any {
		return calls[i].(map[string]any)["function"].(map[string]any)["arguments"].(map[string]any)
	}
	if args(0)["path"] != "a" || len(args(1)) != 0 {
		t.Errorf("arguments should be objects, empty when malformed: %v", calls)
	}
	result := msgs[2].(map[string]any)
	if result["tool_name"] != "read_file" || result["tool_call_id"] != "c1" {
		t.Errorf("tool result not linked to its call: %v", result)
	}

	if len(reply.ToolCalls) != 2 || reply.ToolCalls[0].ID != "c2" || reply.ToolCalls[0].Type != "function" ||
		reply.ToolCalls[0].Function.Arguments != `{"path":"b"}` {
		t.Fatalf("unexpected tool calls: %+v", reply.ToolCalls)
	}
	if reply.ToolCalls[1].ID == "" || reply.ToolCalls[1].Function.Arguments != "{}" {
		t.Errorf("missing id and arguments not filled in: %+v", reply.ToolCalls[1])
	}
	if reply.Usage == nil || reply.Usage.PromptTokens != 120 || reply.Usage.CompletionTokens != 7 {
		t.Errorf("usage not read: %+v", reply.Usage)
	}

	for effort, want := range map[string]any{"": nil, "low": "low"} {
		client.ReasoningEffort = effort
		if _, err := client.Chat(context.Background(), nil, nil); err != nil {
			t.Fatal(err)
		}
		if raw["think"] != want {
			t.Errorf("effort %q sent think=%v", effort, raw["think"])
		}
	}
}

func TestOllamaErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"model 'x' not found"}`))
	}))
	defer srv.Close()

	_, err := (&Ollama{BaseURL: srv.URL, Model: "x"}).Chat(context.Background(), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "404: model 'x' not found") {
		t.Errorf("expected the server's message, got %v", err)
	}
}

func TestOllamaSendsBatchAndKeepAlive(t *testing.T) {
	var raw map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw = nil
		json.NewDecoder(r.Body).Decode(&raw)
		w.Write([]byte(`{"message":{"role":"assistant","content":"hi"}}`))
	}))
	defer srv.Close()

	batch := 2048
	for keep, want := range map[string]any{"30m": "30m", "0": 0.0, "-1": -1.0} {
		client := FromConfig(config.Model{API: config.APIOllama, BaseURL: srv.URL, NumBatch: &batch, KeepAlive: keep}, "")
		if _, err := client.Chat(context.Background(), nil, nil); err != nil {
			t.Fatal(err)
		}
		if got, ok := raw["keep_alive"]; !ok || got != want {
			t.Errorf("keep_alive %q sent as %v (present %v), want %v", keep, got, ok, want)
		}
		if got := raw["options"].(map[string]any)["num_batch"]; got != 2048.0 {
			t.Errorf("num_batch sent as %v", got)
		}
	}

	if _, err := (&Ollama{BaseURL: srv.URL}).Chat(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["keep_alive"]; ok {
		t.Error("keep_alive should be omitted when unset")
	}
	if _, ok := raw["options"].(map[string]any)["num_batch"]; ok {
		t.Error("num_batch should be omitted when unset")
	}
}

func TestOllamaIsToldTheContextSize(t *testing.T) {
	for size, want := range map[int]any{16384: 16384.0, 0: nil} {
		var raw map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewDecoder(r.Body).Decode(&raw)
			w.Write([]byte(`{"message":{"role":"assistant","content":"hi"},"done":true}`))
		}))
		client := FromConfig(config.Model{API: config.APIOllama, BaseURL: srv.URL, ContextTokens: size}, "")
		if _, err := Chat(context.Background(), client, nil, nil, func(Delta) {}); err != nil {
			t.Error(err)
		}
		srv.Close()
		if got := raw["options"].(map[string]any)["num_ctx"]; got != want {
			t.Errorf("context_tokens %d was sent as %v", size, got)
		}
	}
	// The other API has no field for it.
	body, _ := json.Marshal(FromConfig(config.Model{API: config.APIOpenAI, ContextTokens: 16384}, "").(*OpenAI).request(nil, nil))
	if strings.Contains(string(body), "16384") {
		t.Errorf("sent %s", body)
	}
}
