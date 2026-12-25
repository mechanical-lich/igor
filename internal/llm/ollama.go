package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Ollama is a Client for Ollama's own chat endpoint, /api/chat. It exists
// because Ollama's OpenAI-compatible endpoint silently ignores runtime options
// such as draft_num_predict.
type Ollama struct {
	BaseURL string // server root or its /v1 address; both work
	Model   string
	APIKey  string // optional
	// ReasoningEffort is sent as think when set; "none" turns thinking off.
	ReasoningEffort string
	// The settings below are sent when set; nil leaves the model's defaults.
	Temperature     *float64
	TopP            *float64
	DraftNumPredict *int
	NumBatch        *int
	// KeepAlive is a duration such as "30m", "0" or "-1"; empty leaves the
	// server's default.
	KeepAlive string
	HTTP      *http.Client
}

type ollamaRequest struct {
	Model    string          `json:"model"`
	Messages []ollamaMessage `json:"messages"`
	Tools    []ToolDef       `json:"tools,omitempty"`
	Stream   bool            `json:"stream"`
	Think    any             `json:"think,omitempty"` // false or an effort level
	Options  ollamaOptions   `json:"options"`
	// A number of seconds or a duration string.
	KeepAlive any `json:"keep_alive,omitempty"`
}

type ollamaOptions struct {
	Temperature     *float64 `json:"temperature,omitempty"`
	TopP            *float64 `json:"top_p,omitempty"`
	DraftNumPredict *int     `json:"draft_num_predict,omitempty"`
	NumBatch        *int     `json:"num_batch,omitempty"`
}

type ollamaMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	ToolCalls  []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	ToolName   string           `json:"tool_name,omitempty"`
}

// ollamaToolCall differs from ToolCall in that its arguments are a JSON
// object, not text containing one.
type ollamaToolCall struct {
	ID       string `json:"id,omitempty"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type ollamaResponse struct {
	Message         *ollamaMessage `json:"message"`
	PromptEvalCount int            `json:"prompt_eval_count"`
	EvalCount       int            `json:"eval_count"`
	Error           string         `json:"error"`
}

// Chat implements Client.
func (c *Ollama) Chat(ctx context.Context, messages []Message, tools []ToolDef) (Message, error) {
	request := ollamaRequest{
		Model:    c.Model,
		Messages: toOllama(messages),
		Tools:    tools,
		Options:  ollamaOptions{Temperature: c.Temperature, TopP: c.TopP, DraftNumPredict: c.DraftNumPredict, NumBatch: c.NumBatch},
	}
	// Ollama rejects "0" and "-1" as text; without a unit they must be numbers.
	if n, err := strconv.Atoi(c.KeepAlive); err == nil {
		request.KeepAlive = n
	} else if c.KeepAlive != "" {
		request.KeepAlive = c.KeepAlive
	}
	switch c.ReasoningEffort {
	case "":
	case "none":
		request.Think = false
	default:
		request.Think = c.ReasoningEffort
	}

	root := strings.TrimSuffix(strings.TrimRight(c.BaseURL, "/"), "/v1")
	data, status, err := post(ctx, c.HTTP, root+"/api/chat", c.APIKey, request)
	if err != nil {
		return Message{}, err
	}

	var parsed ollamaResponse
	jsonErr := json.Unmarshal(data, &parsed)
	if status < 200 || status > 299 {
		detail := parsed.Error
		if jsonErr != nil || detail == "" {
			detail = strings.TrimSpace(string(data))
		}
		return Message{}, statusError(status, detail)
	}
	if jsonErr != nil {
		return Message{}, fmt.Errorf("model response is not valid JSON: %w", jsonErr)
	}
	if parsed.Error != "" {
		return Message{}, fmt.Errorf("model returned an error: %s", parsed.Error)
	}
	if parsed.Message == nil {
		return Message{}, fmt.Errorf("model response has no message")
	}

	msg := Message{Role: RoleAssistant, Content: parsed.Message.Content}
	for i, call := range parsed.Message.ToolCalls {
		id := call.ID
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		args := string(call.Function.Arguments)
		if args == "" || args == "null" {
			args = "{}"
		}
		msg.ToolCalls = append(msg.ToolCalls, ToolCall{
			ID: id, Type: "function",
			Function: FunctionCall{Name: call.Function.Name, Arguments: args},
		})
	}
	if parsed.PromptEvalCount > 0 {
		msg.Usage = &Usage{PromptTokens: parsed.PromptEvalCount, CompletionTokens: parsed.EvalCount}
	}
	return msg, nil
}

// toOllama converts a conversation to Ollama's message format.
func toOllama(messages []Message) []ollamaMessage {
	out := make([]ollamaMessage, 0, len(messages))
	names := map[string]string{} // tool call id to tool name
	for _, m := range messages {
		om := ollamaMessage{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID, ToolName: names[m.ToolCallID]}
		for _, call := range m.ToolCalls {
			names[call.ID] = call.Function.Name
			oc := ollamaToolCall{ID: call.ID}
			oc.Function.Name = call.Function.Name
			// Ollama rejects the whole request if arguments is not an object.
			oc.Function.Arguments = json.RawMessage("{}")
			var object map[string]json.RawMessage
			if json.Unmarshal([]byte(call.Function.Arguments), &object) == nil && object != nil {
				oc.Function.Arguments = json.RawMessage(call.Function.Arguments)
			}
			om.ToolCalls = append(om.ToolCalls, oc)
		}
		out = append(out, om)
	}
	return out
}
