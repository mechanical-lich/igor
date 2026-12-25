// Package llm talks to a chat model. The types follow the OpenAI chat
// completions format, which Ollama, LM Studio, vLLM, llama.cpp and most
// hosted providers accept, so one client covers local Qwen models and
// hosted ones alike. Another provider only needs to implement Client.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	// Omitted when empty so servers that do not know the field are unaffected.
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	Temperature     *float64 `json:"temperature,omitempty"`
	TopP            *float64 `json:"top_p,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content   *string    `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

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

// Chat implements Client.
func (c *OpenAI) Chat(ctx context.Context, messages []Message, tools []ToolDef) (Message, error) {
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/chat/completions"
	data, status, err := post(ctx, c.HTTP, endpoint, c.APIKey, chatRequest{
		Model:           c.Model,
		Messages:        messages,
		Tools:           tools,
		ReasoningEffort: c.ReasoningEffort,
		Temperature:     c.Temperature,
		TopP:            c.TopP,
	})
	if err != nil {
		return Message{}, err
	}

	var parsed chatResponse
	jsonErr := json.Unmarshal(data, &parsed)
	if status < 200 || status > 299 {
		detail := strings.TrimSpace(string(data))
		if jsonErr == nil && parsed.Error != nil {
			detail = parsed.Error.Message
		}
		return Message{}, statusError(status, detail)
	}
	if jsonErr != nil {
		return Message{}, fmt.Errorf("model response is not valid JSON: %w", jsonErr)
	}
	if len(parsed.Choices) == 0 {
		return Message{}, fmt.Errorf("model response has no choices")
	}

	msg := Message{Role: RoleAssistant, ToolCalls: parsed.Choices[0].Message.ToolCalls}
	if parsed.Choices[0].Message.Content != nil {
		msg.Content = *parsed.Choices[0].Message.Content
	}
	if parsed.Usage != nil && parsed.Usage.PromptTokens > 0 {
		msg.Usage = &Usage{PromptTokens: parsed.Usage.PromptTokens, CompletionTokens: parsed.Usage.CompletionTokens}
	}
	for i := range msg.ToolCalls {
		if msg.ToolCalls[i].Type == "" {
			msg.ToolCalls[i].Type = "function"
		}
		if msg.ToolCalls[i].ID == "" {
			// Some local servers omit ids; the reply still needs one to refer to.
			msg.ToolCalls[i].ID = fmt.Sprintf("call_%d", i)
		}
	}
	return msg, nil
}

// post sends request as JSON and returns the response body and status code.
func post(ctx context.Context, client *http.Client, endpoint, apiKey string, request any) ([]byte, int, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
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
		return nil, 0, fmt.Errorf("model request failed: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("reading model response: %w", err)
	}
	return data, resp.StatusCode, nil
}

// StatusError is a reply from the model server with a failure status code.
type StatusError struct {
	Code   int
	Detail string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("model returned status %d: %s", e.Code, e.Detail)
}

// Retryable reports whether sending the same request again could succeed.
// A 5xx status means the server failed, not that the request was wrong. A
// common cause with local models is the model writing a tool call the server
// cannot parse; since output varies from one attempt to the next, a second
// try usually produces a valid one.
func (e *StatusError) Retryable() bool { return e.Code >= 500 }

// statusError reports a failed request, keeping only the start of a long body.
func statusError(status int, detail string) error {
	if len(detail) > 500 {
		detail = detail[:500] + "..."
	}
	return &StatusError{Code: status, Detail: detail}
}
