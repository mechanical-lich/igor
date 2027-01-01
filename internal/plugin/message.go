package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mechanical-lich/igor/internal/safetext"
)

// A message is an event that somebody wrote, for the model to answer; see the rule "ask" in
// package config. The plugin of the thread says who wrote it, where, to which conversation
// it belongs, and what it takes to answer. It knows the service, and igor does not.
//
// igor compares and stores all of this and makes nothing of it. What is to reply to is for
// the reply plugin alone: it is given back to that as it came.

// Message is that part of an event.
type Message struct {
	// Sender, Place and Conversation are compared, so they are as the plugin gave them.
	Sender, Place, Conversation string
	// SenderName and PlaceName are what people call them, or empty. Anyone may have chosen
	// those, so they are only for reading.
	SenderName, PlaceName string
	Reply                 json.RawMessage // a map
	// StartOver has the message begin a new conversation.
	StartOver bool
	// Missing says what of it is not there or cannot be used, or is empty.
	Missing string
}

var messageKeys = []string{"sender", "sender_name", "place", "place_name", "conversation", "reply", "start_over"}

const (
	maxMessageKey  = 200     // characters of a sender, place or conversation
	maxMessageName = 60      // characters of a name
	maxReplyData   = 4 << 10 // bytes of JSON
)

// readMessage reads the part of an event that makes it a message. It is nil if there is
// none of it.
//
// An error is for a mistake in the plugin, such as a list for a sender, and ends it. What
// depends on the message goes in Missing: a stranger must not be able to end a thread by
// what they write, or by what they call themselves.
func (r *Registry) readMessage(given map[string]any) (*Message, error) {
	if !slices.ContainsFunc(messageKeys, func(key string) bool { return given[key] != nil }) {
		return nil, nil
	}
	m := &Message{}
	lacks := func(why string) {
		if m.Missing == "" {
			m.Missing = why
		}
	}
	for _, f := range []struct {
		name string
		to   *string
	}{{"sender", &m.Sender}, {"place", &m.Place}, {"conversation", &m.Conversation}} {
		switch v := given[f.name].(type) {
		case nil:
		case string:
			*f.to = v
		case int, int64:
			*f.to = fmt.Sprint(v)
		default:
			return nil, fmt.Errorf("%q has to be a text or a whole number", f.name)
		}
		switch {
		case *f.to == "":
			lacks("it has no " + f.name)
		case utf8.RuneCountInString(*f.to) > maxMessageKey:
			lacks(fmt.Sprintf("its %s is longer than %d characters", f.name, maxMessageKey))
		case *f.to != r.safe(*f.to) || strings.Contains(*f.to, "\n"):
			// Cleaning it could make it the same as another, which may be one that is allowed.
			lacks("its " + f.name + " has characters in it that cannot be shown, spaces around it, or a secret")
		default:
			continue
		}
		*f.to = ""
	}
	for _, f := range []struct {
		name string
		to   *string
	}{{"sender_name", &m.SenderName}, {"place_name", &m.PlaceName}} {
		text, ok := given[f.name].(string)
		if !ok && given[f.name] != nil {
			return nil, fmt.Errorf("%q has to be a text", f.name)
		}
		if runes := []rune(strings.Join(strings.Fields(r.safe(text)), " ")); len(runes) > maxMessageName {
			*f.to = string(runes[:maxMessageName]) + "..."
		} else {
			*f.to = string(runes)
		}
	}
	switch v := given["start_over"].(type) {
	case nil:
	case bool:
		m.StartOver = v
	default:
		return nil, errors.New(`"start_over" has to be true or false, without quotes`)
	}
	switch v := given["reply"].(type) {
	case nil:
		lacks(`it has no reply, a map with what it takes to answer`)
	case map[string]any:
		data, err := r.readData(v)
		if err != nil {
			return nil, fmt.Errorf(`"reply" %w`, err)
		}
		if m.Reply = data; len(data) > maxReplyData {
			m.Reply = nil
			lacks(fmt.Sprintf("its reply takes %d bytes as JSON, and the most is %d", len(data), maxReplyData))
		}
	default:
		return nil, errors.New(`"reply" has to be a map, with what it takes to answer`)
	}
	return m, nil
}

// -----------------------------------------------------------------------------
// Reply plugins
// -----------------------------------------------------------------------------

// A reply plugin sends the answers. igor-server alone calls it, with a Reply: no model can,
// and no schedule, or what is sent and where to would be for a model to say.

// ReplierKey marks a reply plugin in its manifest.
const ReplierKey = "replier"

// The stages of a message, of which the reply plugin is told.
const (
	StageAccepted = "accepted" // it will be answered. There is no text yet
	StageAnswer   = "answer"
	StageBusy     = "busy"    // it will not be, as there are too many
	StageFailed   = "failed"  // it was accepted, but there is no answer
	StageRefused  = "refused" // whoever wrote it may not ask
)

// Reply is what a reply plugin is given, and nothing else.
type Reply struct {
	Stage        string          `json:"stage"`
	Text         string          `json:"text"`
	Reply        json.RawMessage `json:"reply"`
	Thread       string          `json:"thread"`
	Conversation string          `json:"conversation"`
}

// ReplyArgs are the names of the arguments.
var ReplyArgs = []string{"stage", "text", "reply", "thread", "conversation"}

// makeReplier reads the marker from a manifest, and checks that igor can call the plugin.
func (t *Tool) makeReplier(manifest map[string]any) error {
	mark, given := manifest[ReplierKey]
	if !given {
		return nil
	}
	yes, ok := mark.(bool)
	if !ok {
		return fmt.Errorf("%q in manifest() must be true or false, without quotes", ReplierKey)
	}
	if !yes {
		return nil
	}
	if t.Notifier {
		return fmt.Errorf("a plugin cannot be both a %q and a %q. Make two, which can share a library", NotifierKey, ReplierKey)
	}
	for _, p := range t.Params {
		if p.Required && !slices.Contains(ReplyArgs, p.Name) {
			return fmt.Errorf("a reply plugin is called by igor with %s and nothing else, so it cannot require %q", strings.Join(ReplyArgs, ", "), p.Name)
		}
	}
	t.Params, t.Replier = nil, true
	return nil
}

// NoReplier is the error for a plugin that was to send answers and is not made for it.
func NoReplier(name string) error {
	return fmt.Errorf(`%s is not a reply plugin: its manifest has no "%s": true`, name, ReplierKey)
}

// OnlyForReplies is the error for a reply plugin that is called by anything else.
func OnlyForReplies(name string) error {
	return fmt.Errorf("%s is a reply plugin. Only igor-server calls it, to answer a message that came in through a thread", name)
}

// Answer calls a reply plugin.
func (r *Registry) Answer(ctx context.Context, name string, reply Reply) error {
	tool := r.find(name)
	if tool == nil {
		return fmt.Errorf("there is no plugin named %q", name)
	}
	if !tool.Replier {
		return NoReplier(name)
	}
	blank := r.sb.Secrets().Blank
	reply.Text = CutNotice(strings.TrimSpace(blank(safetext.Clean(blank(reply.Text)))), MaxNotice, "")
	args, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	_, _, _, err = r.callValue(ctx, name, string(args), asReply)
	return err
}

// Restrict has only the plugins loaded that may says yes to, from now on. Any other is as
// if it were not there.
func (r *Registry) Restrict(may func(Source) bool) { r.may = may }
