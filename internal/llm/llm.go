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
	HTTP            *http.Client
}

type chatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Tools    []ToolDef `json:"tools,omitempty"`
	Stream   bool      `json:"stream"`
	// Omitted when empty so servers that do not know the field are unaffected.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content   *string    `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Chat implements Client.
func (c *OpenAI) Chat(ctx context.Context, messages []Message, tools []ToolDef) (Message, error) {
	body, err := json.Marshal(chatRequest{Model: c.Model, Messages: messages, Tools: tools, ReasoningEffort: c.ReasoningEffort})
	if err != nil {
		return Message{}, err
	}

	endpoint := strings.TrimRight(c.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Message{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return Message{}, fmt.Errorf("model request failed: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return Message{}, fmt.Errorf("reading model response: %w", err)
	}

	var parsed chatResponse
	jsonErr := json.Unmarshal(data, &parsed)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		detail := strings.TrimSpace(string(data))
		if jsonErr == nil && parsed.Error != nil {
			detail = parsed.Error.Message
		}
		if len(detail) > 500 {
			detail = detail[:500] + "..."
		}
		return Message{}, fmt.Errorf("model returned status %d: %s", resp.StatusCode, detail)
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
