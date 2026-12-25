// Package llm talks to a chat model. The types follow the OpenAI chat
// completions format, which Ollama, LM Studio, vLLM, llama.cpp and most
// hosted providers accept, so one client covers local Qwen models and
// hosted ones alike. Another provider only needs to implement Client.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
)

// Roles a message can have.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Message is one entry in the conversation.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`   // set on assistant messages
	ToolCallID string     `json:"tool_call_id,omitempty"` // set on tool messages

	// Usage is filled in on a reply when the server reports token counts.
	// It is never sent to the model.
	Usage *Usage `json:"-"`
}

// Usage is the server's own count of the tokens in one exchange.
type Usage struct {
	PromptTokens     int // everything the model read: system prompt, tools and conversation
	CompletionTokens int // everything it wrote, including any thinking
}

// ToolCall is the model asking for a tool to be run.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall names the tool and carries its arguments as JSON text.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolDef describes a tool the model may call.
type ToolDef struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

// FunctionDef is a tool's name, purpose and parameter schema.
type FunctionDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// Client sends a conversation to a model and returns its reply.
type Client interface {
	Chat(ctx context.Context, messages []Message, tools []ToolDef) (Message, error)
}

// OpenAI is a Client for any OpenAI-compatible chat completions endpoint.
type OpenAI struct {
	BaseURL string // for example http://localhost:11434/v1
	Model   string
	APIKey  string // optional
	// ReasoningEffort is sent as reasoning_effort when set; "none" turns a
	// thinking model's reasoning off. Empty leaves the model's default.
	ReasoningEffort string
	// Temperature and TopP are sent when set; nil leaves the server's defaults.
	Temperature *float64
	TopP        *float64
	HTTP        *http.Client
}

type chatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Tools    []ToolDef `json:"tools,omitempty"`
	Stream   bool      `json:"stream"`
	// StreamOptions is only allowed when streaming.
	StreamOptions *streamOptions `json:"stream_options,omitempty"`
	// Omitted when empty so servers that do not know the field are unaffected.
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	Temperature     *float64 `json:"temperature,omitempty"`
	TopP            *float64 `json:"top_p,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content   string     `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
			reasoning
		} `json:"message"`
	} `json:"choices"`
	Usage *tokenCounts `json:"usage"`
	Error *serverError `json:"error"`
}

// reasoning is where servers put a model's thinking. They do not agree on the
// name, and some send it under both.
type reasoning struct {
	Reasoning        string `json:"reasoning"`
	ReasoningContent string `json:"reasoning_content"`
}

func (r reasoning) text() string {
	if r.ReasoningContent != "" {
		return r.ReasoningContent
	}
	return r.Reasoning
}

type tokenCounts struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

func (t *tokenCounts) usage() *Usage {
	if t == nil || t.PromptTokens <= 0 {
		return nil
	}
	return &Usage{PromptTokens: t.PromptTokens, CompletionTokens: t.CompletionTokens}
}

// serverError is a failure as the server describes it: an object with a message
// and perhaps a status code, or only the message.
type serverError struct {
	Message string
	Code    int
}

func (e *serverError) UnmarshalJSON(data []byte) error {
	if json.Unmarshal(data, &e.Message) == nil {
		return nil
	}
	var object struct {
		Message string `json:"message"`
		Code    any    `json:"code"` // for some servers this is a word
	}
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	e.Message = object.Message
	if code, ok := object.Code.(float64); ok && code >= 400 && code <= 599 {
		e.Code = int(code)
	}
	return nil
}

// failure is the error to return when this came in place of a reply, or part of
// the way through one, under a status code that said all was well.
func (e *serverError) failure() error { return statusError(e.Code, e.Message) }

// FromConfig builds the client that m.API names, from the model settings and
// an API key.
func FromConfig(m config.Model, apiKey string) Client {
	if m.API == config.APIOllama {
		return &Ollama{
			BaseURL:         m.BaseURL,
			Model:           m.Name,
			APIKey:          apiKey,
			ReasoningEffort: m.ReasoningEffort,
			Temperature:     m.Temperature,
			TopP:            m.TopP,
			DraftNumPredict: m.DraftNumPredict,
			NumBatch:        m.NumBatch,
			KeepAlive:       m.KeepAlive,
		}
	}
	return &OpenAI{
		BaseURL:         m.BaseURL,
		Model:           m.Name,
		APIKey:          apiKey,
		ReasoningEffort: m.ReasoningEffort,
		Temperature:     m.Temperature,
		TopP:            m.TopP,
	}
}

func (c *OpenAI) endpoint() string {
	return strings.TrimRight(c.BaseURL, "/") + "/chat/completions"
}

func (c *OpenAI) request(messages []Message, tools []ToolDef) chatRequest {
	return chatRequest{
		Model:           c.Model,
		Messages:        messages,
		Tools:           tools,
		ReasoningEffort: c.ReasoningEffort,
		Temperature:     c.Temperature,
		TopP:            c.TopP,
	}
}

// Chat implements Client.
func (c *OpenAI) Chat(ctx context.Context, messages []Message, tools []ToolDef) (Message, error) {
	data, status, err := post(ctx, c.HTTP, c.endpoint(), c.APIKey, c.request(messages, tools))
	if err != nil {
		return Message{}, err
	}
	msg, _, err := parseChat(data, status)
	return msg, err
}

var errNoChoices = errors.New("model response has no choices")

func notJSON(err error) error { return fmt.Errorf("model response is not valid JSON: %w", err) }

// parseChat reads a whole reply. The thinking is returned separately because it
// is not part of the conversation.
func parseChat(data []byte, status int) (msg Message, thinking string, err error) {
	var parsed chatResponse
	jsonErr := json.Unmarshal(data, &parsed)
	if !succeeded(status) {
		detail := strings.TrimSpace(string(data))
		if jsonErr == nil && parsed.Error != nil && parsed.Error.Message != "" {
			detail = parsed.Error.Message
		}
		return Message{}, "", statusError(status, detail)
	}
	if jsonErr != nil {
		return Message{}, "", notJSON(jsonErr)
	}
	if parsed.Error != nil {
		return Message{}, "", parsed.Error.failure()
	}
	if len(parsed.Choices) == 0 {
		return Message{}, "", errNoChoices
	}
	reply := parsed.Choices[0].Message
	return Message{
		Role:      RoleAssistant,
		Content:   reply.Content,
		ToolCalls: fillIn(reply.ToolCalls),
		Usage:     parsed.Usage.usage(),
	}, reply.text(), nil
}

// fillIn adds what some servers leave out of a tool call.
func fillIn(calls []ToolCall) []ToolCall {
	for i := range calls {
		if calls[i].Type == "" {
			calls[i].Type = "function"
		}
		if calls[i].ID == "" {
			// Some local servers omit ids; the reply still needs one to refer to.
			calls[i].ID = fmt.Sprintf("call_%d", i)
		}
	}
	return calls
}

// send makes the request, with its body as JSON. The caller closes the body of
// the response.
func send(ctx context.Context, client *http.Client, endpoint, apiKey string, request any) (*http.Response, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("model request failed: %w", err)
	}
	return resp, nil
}

// post sends request as JSON and returns the response body and status code.
func post(ctx context.Context, client *http.Client, endpoint, apiKey string, request any) ([]byte, int, error) {
	resp, err := send(ctx, client, endpoint, apiKey, request)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := readAll(resp.Body)
	return data, resp.StatusCode, err
}

// StatusError is a failure reported by the model server.
type StatusError struct {
	// Code is the status code. It is 0 if the server had already answered with
	// a success and then failed, without giving a code, while replying.
	Code   int
	Detail string
}

func (e *StatusError) Error() string {
	if e.Code == 0 {
		return "model reply failed: " + e.Detail
	}
	return fmt.Sprintf("model returned status %d: %s", e.Code, e.Detail)
}

// Retryable reports whether sending the same request again could succeed.
// A 5xx status means the server failed, not that the request was wrong. A
// common cause with local models is the model writing a tool call the server
// cannot parse; since output varies from one attempt to the next, a second
// try usually produces a valid one.
func (e *StatusError) Retryable() bool { return e.Code == 0 || e.Code >= 500 }

// statusError reports a failed request, keeping only the start of a long body.
func statusError(status int, detail string) error {
	if len(detail) > 500 {
		detail = detail[:500] + "..."
	}
	return &StatusError{Code: status, Detail: detail}
}
