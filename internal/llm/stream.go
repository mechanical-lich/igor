package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// DeltaKind says what a Delta is a piece of.
type DeltaKind int

const (
	DeltaThinking DeltaKind = iota // the model's reasoning, which is never part of the Message
	DeltaContent                   // the text of the reply
	DeltaToolCall                  // a tool call being written
)

// Delta is a piece of a reply that is still being written. It is only good for
// showing progress: the Message returned at the end is complete by itself, and
// if the request fails, the deltas it gave are worth nothing.
type Delta struct {
	Kind DeltaKind
	Text string // what was added; for a tool call, to its arguments
	// For DeltaToolCall: which of the reply's calls this is, and the name of
	// the tool as far as it is known.
	Index int
	Name  string
}

// Streamer is a Client that can also report a reply while it is being written.
// Stream returns what Chat would have returned.
type Streamer interface {
	Stream(ctx context.Context, messages []Message, tools []ToolDef, onDelta func(Delta)) (Message, error)
}

// Chat asks client for a reply, passing on what it writes as it is written. With
// a nil onDelta, or a client that cannot stream, it is an ordinary request.
func Chat(ctx context.Context, client Client, messages []Message, tools []ToolDef, onDelta func(Delta)) (Message, error) {
	if s, ok := client.(Streamer); ok && onDelta != nil {
		return s.Stream(ctx, messages, tools, onDelta)
	}
	return client.Chat(ctx, messages, tools)
}

// maxReply is the most that is read of a reply, or of one piece of a stream.
const maxReply = 32 << 20

// cutShort is the error for a stream that ended before the server said that the
// reply was complete. Some servers end it like that when they fail, so another
// attempt may help.
func cutShort() error {
	return &StatusError{Detail: "the reply broke off before it was complete"}
}

// broken turns an error from reading a stream into the one to return. An end
// that the server did not announce is not a full reply, however it came about.
func broken(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("reading model response: %w", ctx.Err())
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return cutShort()
	}
	return fmt.Errorf("reading model response: %w", err)
}

// -----------------------------------------------------------------------------
// OpenAI-compatible servers
// -----------------------------------------------------------------------------

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// chatChunk is one event of a stream.
type chatChunk struct {
	Choices []struct {
		Delta struct {
			Content   string         `json:"content"`
			ToolCalls []callFragment `json:"tool_calls"`
			reasoning
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *tokenCounts `json:"usage"`
	Error *serverError `json:"error"`
}

// callFragment is a piece of a tool call. The first piece of each has the name,
// and the arguments are spread over all of them.
type callFragment struct {
	Index *int `json:"index"`
	ToolCall
}

// Stream implements Streamer.
func (c *OpenAI) Stream(ctx context.Context, messages []Message, tools []ToolDef, onDelta func(Delta)) (Message, error) {
	request := c.request(messages, tools)
	request.Stream = true
	request.StreamOptions = &streamOptions{IncludeUsage: true}
	resp, err := send(ctx, c.HTTP, c.endpoint(), c.APIKey, request)
	if err != nil {
		return Message{}, err
	}
	defer resp.Body.Close()

	body := bufio.NewReader(resp.Body)
	plain := !succeeded(resp.StatusCode)
	if !plain {
		if plain, err = startsWithObject(body); err != nil {
			return Message{}, broken(ctx, err)
		}
	}
	if !plain {
		msg, err := readEvents(ctx, body, onDelta)
		return msg, advised(err, resp.Header)
	}

	// A failure, or a server that ignores the stream setting.
	data, err := readAll(body)
	if err != nil {
		return Message{}, err
	}
	msg, thinking, err := parseChat(data, resp.StatusCode)
	if err != nil {
		return Message{}, advised(err, resp.Header)
	}
	report(onDelta, Delta{Kind: DeltaThinking, Text: thinking})
	report(onDelta, Delta{Kind: DeltaContent, Text: msg.Content})
	return msg, nil
}

func report(onDelta func(Delta), d Delta) {
	if d.Text != "" || d.Kind == DeltaToolCall {
		onDelta(d)
	}
}

// startsWithObject reports whether the body is a JSON object and not a stream of
// events, whose lines start with a word such as "data:".
func startsWithObject(body *bufio.Reader) (bool, error) {
	for {
		b, err := body.ReadByte()
		if err != nil {
			return false, err
		}
		if !strings.ContainsRune(" \t\r\n", rune(b)) {
			return b == '{', body.UnreadByte()
		}
	}
}

// readEvents puts a reply together from server-sent events.
func readEvents(ctx context.Context, body *bufio.Reader, onDelta func(Delta)) (Message, error) {
	var content strings.Builder
	var calls callAssembler
	var thoughts thoughtReader
	var usage *Usage
	started, finished := false, false
	other := false // something that is not part of a stream of events

	for {
		line, readErr := readLine(body)
		if err := ctx.Err(); err != nil {
			return Message{}, broken(ctx, err)
		}
		data, isData := strings.CutPrefix(line, "data:")
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			finished = true
			break
		}
		// Some servers report a failure as a bare object among the events.
		switch {
		case data == "":
		case !isData && data[0] != '{':
			other = other || !eventField(data)
		default:
			var chunk chatChunk
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				if readErr != nil { // the line itself was cut off
					return Message{}, broken(ctx, readErr)
				}
				return Message{}, notJSON(err)
			}
			if chunk.Error != nil {
				return Message{}, chunk.Error.failure()
			}
			if u := chunk.Usage.usage(); u != nil {
				usage = u
			}
			if len(chunk.Choices) > 0 {
				started = true
				choice := chunk.Choices[0]
				finished = finished || choice.FinishReason != ""
				content.WriteString(choice.Delta.Content)
				report(onDelta, Delta{Kind: DeltaThinking, Text: thoughts.next(choice.Delta.reasoning)})
				report(onDelta, Delta{Kind: DeltaContent, Text: choice.Delta.Content})
				for _, fragment := range choice.Delta.ToolCalls {
					report(onDelta, calls.add(fragment))
				}
			}
		}
		if errors.Is(readErr, io.EOF) && finished {
			break // said to be finished, though without the usual [DONE]
		}
		if other && !started && readErr != nil {
			return Message{}, errors.New("model response is neither JSON nor a stream of events; check the address of the server")
		}
		if readErr != nil {
			return Message{}, broken(ctx, readErr)
		}
	}
	if !started {
		return Message{}, errNoChoices
	}
	return Message{Role: RoleAssistant, Content: content.String(), ToolCalls: fillIn(calls.calls), Usage: usage}, nil
}

// thoughtReader takes the thinking out of a stream. A server may send the same
// text both plainly and as details, and not always in the same event, so
// whichever comes first is the one that is read to the end.
type thoughtReader struct{ plain, details bool }

func (t *thoughtReader) next(r reasoning) string {
	if plain := r.plain(); plain != "" && !t.details {
		t.plain = true
		return plain
	}
	// Pieces of one text, so nothing goes between them.
	details := strings.Join(r.ReasoningDetails, "")
	if details == "" || t.plain {
		return ""
	}
	t.details = true
	return details
}

// eventField reports whether a line other than data belongs in a stream of
// events: a comment, or one of the fields igor has no use for.
func eventField(line string) bool {
	name, _, _ := strings.Cut(line, ":")
	return name == "" || name == "event" || name == "id" || name == "retry"
}

// readLine reads one line of any length up to maxReply. The last line of the
// body comes with the error that ended it.
func readLine(body *bufio.Reader) (string, error) {
	var line []byte
	for {
		part, err := body.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxReply {
			return "", errors.New("a line of the reply is too long")
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return string(line), err
		}
	}
}

// callAssembler puts tool calls together from their fragments.
type callAssembler struct {
	calls   []ToolCall
	indexes []int // what the server calls each of them
}

// add takes the next fragment and returns it as a Delta.
func (a *callAssembler) add(f callFragment) Delta {
	at := a.find(f)
	if at < 0 {
		at = len(a.calls)
		index := at
		if f.Index != nil {
			index = *f.Index
		}
		a.calls, a.indexes = append(a.calls, ToolCall{}), append(a.indexes, index)
	}
	call := &a.calls[at]
	if call.ID == "" {
		call.ID = f.ID
	}
	if call.Type == "" {
		call.Type = f.Type
	}
	// Most servers send the name once, some with every fragment, and it could
	// also be in pieces like the arguments.
	if f.Function.Name != call.Function.Name {
		call.Function.Name += f.Function.Name
	}
	call.Function.Arguments += f.Function.Arguments
	return Delta{Kind: DeltaToolCall, Index: at, Name: call.Function.Name, Text: f.Function.Arguments}
}

// find returns the place of the call that a fragment belongs to, or -1 if it
// starts a new one.
func (a *callAssembler) find(f callFragment) int {
	last := len(a.calls) - 1
	if last < 0 {
		return -1
	}
	at := last
	if f.Index != nil {
		for at >= 0 && a.indexes[at] != *f.Index {
			at--
		}
		if at < 0 {
			return -1
		}
	}
	// Some servers give no index, or the same one to every call. There, a new
	// id and name after a complete call is what starts another.
	call := a.calls[at]
	if f.ID != "" && f.ID != call.ID && f.Function.Name != "" && json.Valid([]byte(call.Function.Arguments)) {
		return -1
	}
	return at
}

// -----------------------------------------------------------------------------
// Ollama's own API
// -----------------------------------------------------------------------------

// Stream implements Streamer. The reply is one JSON object after another, the
// last of them marked as done. Ollama sends each tool call whole, and nothing at
// all while the model is writing one.
func (c *Ollama) Stream(ctx context.Context, messages []Message, tools []ToolDef, onDelta func(Delta)) (Message, error) {
	request := c.request(messages, tools)
	request.Stream = true
	resp, err := send(ctx, c.HTTP, c.endpoint(), c.APIKey, request)
	if err != nil {
		return Message{}, err
	}
	defer resp.Body.Close()
	if !succeeded(resp.StatusCode) {
		data, err := readAll(resp.Body)
		if err != nil {
			return Message{}, err
		}
		msg, err := parseOllama(data, resp.StatusCode)
		return msg, advised(err, resp.Header)
	}

	var content strings.Builder
	var calls []ollamaToolCall
	var whole ollamaResponse
	limited := &io.LimitedReader{R: resp.Body}
	pieces := json.NewDecoder(limited)
	for n := 0; ; n++ {
		limited.N = maxReply
		var piece ollamaResponse
		err := pieces.Decode(&piece)
		if ctx.Err() != nil {
			return Message{}, broken(ctx, ctx.Err())
		}
		if n == 1 && whole.Done == nil && errors.Is(err, io.EOF) {
			break // one object that does not speak of being done is an ordinary reply
		}
		if err != nil {
			if isJSONError(err) {
				return Message{}, notJSON(err)
			}
			return Message{}, broken(ctx, err)
		}
		if piece.Error != "" {
			return Message{}, advised(statusError(0, piece.Error), resp.Header)
		}
		if whole.Message == nil {
			whole.Message = piece.Message
		}
		whole.Done, whole.PromptEvalCount, whole.EvalCount = piece.Done, piece.PromptEvalCount, piece.EvalCount
		if m := piece.Message; m != nil {
			content.WriteString(m.Content)
			report(onDelta, Delta{Kind: DeltaThinking, Text: m.Thinking})
			report(onDelta, Delta{Kind: DeltaContent, Text: m.Content})
			for _, call := range m.ToolCalls {
				report(onDelta, Delta{Kind: DeltaToolCall, Index: len(calls), Name: call.Function.Name, Text: string(call.Function.Arguments)})
				calls = append(calls, call)
			}
		}
		if piece.Done != nil && *piece.Done {
			break
		}
	}
	if whole.Message != nil {
		whole.Message.Content, whole.Message.ToolCalls = content.String(), calls
	}
	return whole.toMessage()
}

func isJSONError(err error) bool {
	var syntax *json.SyntaxError
	var mismatch *json.UnmarshalTypeError
	return errors.As(err, &syntax) || errors.As(err, &mismatch)
}

func succeeded(status int) bool { return status >= 200 && status <= 299 }

func readAll(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxReply))
	if err != nil {
		return nil, fmt.Errorf("reading model response: %w", err)
	}
	return data, nil
}

var _ = []Streamer{(*OpenAI)(nil), (*Ollama)(nil)}
