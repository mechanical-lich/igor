package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAIChat(t *testing.T) {
	var got chatRequest
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,
			"tool_calls":[{"function":{"name":"read_file","arguments":"{\"path\":\"a\"}"}}]}}]}`))
	}))
	defer srv.Close()

	client := &OpenAI{BaseURL: srv.URL + "/v1/", Model: "qwen", APIKey: "k"}
	tools := []ToolDef{{Type: "function", Function: FunctionDef{Name: "read_file", Parameters: map[string]any{"type": "object"}}}}
	reply, err := client.Chat(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, tools)
	if err != nil {
		t.Fatal(err)
	}

	if got.ReasoningEffort != "" {
		t.Errorf("reasoning_effort should be left out by default, got %q", got.ReasoningEffort)
	}
	if got.Model != "qwen" || len(got.Messages) != 1 || len(got.Tools) != 1 || auth != "Bearer k" {
		t.Errorf("request was not as expected: %+v, auth %q", got, auth)
	}
	if reply.Role != RoleAssistant || reply.Content != "" || len(reply.ToolCalls) != 1 {
		t.Fatalf("unexpected reply %+v", reply)
	}
	tc := reply.ToolCalls[0]
	if tc.ID == "" || tc.Type != "function" || tc.Function.Name != "read_file" {
		t.Errorf("tool call not normalised: %+v", tc)
	}
}

func TestOpenAIErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"message":"model not found"}}`))
	}))
	defer srv.Close()

	_, err := (&OpenAI{BaseURL: srv.URL, Model: "x"}).Chat(context.Background(), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "model not found") {
		t.Errorf("expected the server's message, got %v", err)
	}
	var status *StatusError
	if !errors.As(err, &status) || status.Code != 404 || status.Retryable() {
		t.Errorf("expected a non-retryable StatusError with code 404, got %#v", err)
	}
	if !(&StatusError{Code: 500}).Retryable() || !(&StatusError{Code: 503}).Retryable() {
		t.Error("server failures should be retryable")
	}
}

func TestOpenAISendsReasoningEffortWhenSet(t *testing.T) {
	var raw map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&raw)
		w.Write([]byte(`{"choices":[{"message":{"content":"hi"}}]}`))
	}))
	defer srv.Close()

	for effort, wantPresent := range map[string]bool{"none": true, "": false} {
		raw = nil
		client := &OpenAI{BaseURL: srv.URL, Model: "m", ReasoningEffort: effort}
		if _, err := client.Chat(context.Background(), nil, nil); err != nil {
			t.Fatal(err)
		}
		got, present := raw["reasoning_effort"]
		if present != wantPresent || (present && got != effort) {
			t.Errorf("effort %q: request had reasoning_effort=%v (present %v)", effort, got, present)
		}
	}
}

func TestOpenAISamplingSettingsAndUsage(t *testing.T) {
	var raw map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&raw)
		w.Write([]byte(`{"choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":120,"completion_tokens":7}}`))
	}))
	defer srv.Close()

	// Unset settings are left out so the server's defaults apply.
	plain := &OpenAI{BaseURL: srv.URL, Model: "m"}
	reply, err := plain.Chat(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["temperature"]; ok {
		t.Error("temperature should be omitted when unset")
	}
	if _, ok := raw["top_p"]; ok {
		t.Error("top_p should be omitted when unset")
	}
	if reply.Usage == nil || reply.Usage.PromptTokens != 120 || reply.Usage.CompletionTokens != 7 {
		t.Errorf("usage not read from the reply: %+v", reply.Usage)
	}

	// A temperature of zero is a real setting and must be sent.
	zero, topP := 0.0, 0.9
	tuned := &OpenAI{BaseURL: srv.URL, Model: "m", Temperature: &zero, TopP: &topP}
	if _, err := tuned.Chat(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got, ok := raw["temperature"]; !ok || got != 0.0 {
		t.Errorf("temperature 0 should be sent, got %v (present %v)", got, ok)
	}
	if raw["top_p"] != 0.9 {
		t.Errorf("top_p = %v, want 0.9", raw["top_p"])
	}

	// The usage block must never be sent back to the model.
	out, _ := json.Marshal(reply)
	if strings.Contains(string(out), "Usage") || strings.Contains(string(out), "120") {
		t.Errorf("usage leaked into the serialised message: %s", out)
	}
}
