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
	// ContextTokens is the size of context window to run the model with; 0
	// leaves the server's default.
	ContextTokens int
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
	NumCtx          int      `json:"num_ctx,omitempty"`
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
	Message *struct {
		ollamaMessage
		Thinking string `json:"thinking"`
	} `json:"message"`
	Done            *bool  `json:"done"` // false in every piece of a stream but the last
	PromptEvalCount int    `json:"prompt_eval_count"`
	EvalCount       int    `json:"eval_count"`
	Error           string `json:"error"`
}

// ollamaRoot is the address of an Ollama server without the /v1 that its
// OpenAI-compatible endpoint is under.
func ollamaRoot(baseURL string) string {
	return strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/v1")
}

func (c *Ollama) endpoint() string {
	return ollamaRoot(c.BaseURL) + "/api/chat"
}

func (c *Ollama) request(messages []Message, tools []ToolDef) ollamaRequest {
	request := ollamaRequest{
		Model:    c.Model,
		Messages: toOllama(messages),
		Tools:    tools,
		Options:  ollamaOptions{Temperature: c.Temperature, TopP: c.TopP, DraftNumPredict: c.DraftNumPredict, NumBatch: c.NumBatch, NumCtx: c.ContextTokens},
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
	return request
}

// Chat implements Client.
func (c *Ollama) Chat(ctx context.Context, messages []Message, tools []ToolDef) (Message, error) {
	data, resp, err := post(ctx, c.HTTP, c.endpoint(), c.APIKey, c.request(messages, tools))
	if err != nil {
		return Message{}, err
	}
	msg, err := parseOllama(data, resp.StatusCode)
	return msg, advised(err, resp.Header)
}

// parseOllama reads a whole reply.
func parseOllama(data []byte, status int) (Message, error) {
	var parsed ollamaResponse
	jsonErr := json.Unmarshal(data, &parsed)
	if !succeeded(status) {
		detail := parsed.Error
		if jsonErr != nil || detail == "" {
			detail = strings.TrimSpace(string(data))
		}
		return Message{}, statusError(status, detail)
	}
	if jsonErr != nil {
		return Message{}, notJSON(jsonErr)
	}
	return parsed.toMessage()
}

func (r *ollamaResponse) toMessage() (Message, error) {
	if r.Error != "" {
		return Message{}, statusError(0, r.Error)
	}
	if r.Message == nil {
		return Message{}, fmt.Errorf("model response has no message")
	}

	msg := Message{Role: RoleAssistant, Content: r.Message.Content}
	for _, call := range r.Message.ToolCalls {
		args := string(call.Function.Arguments)
		if args == "" || args == "null" {
			args = "{}"
		}
		msg.ToolCalls = append(msg.ToolCalls, ToolCall{
			ID:       call.ID,
			Function: FunctionCall{Name: call.Function.Name, Arguments: args},
		})
	}
	msg.ToolCalls = fillIn(msg.ToolCalls)
	if r.PromptEvalCount > 0 {
		msg.Usage = &Usage{PromptTokens: r.PromptEvalCount, CompletionTokens: r.EvalCount}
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
