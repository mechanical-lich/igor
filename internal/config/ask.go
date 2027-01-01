package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// This file is about the rule "ask" of a thread: the model answers a message that came in
// through the thread, and the answer goes back with a reply plugin.
//
// The message is text by somebody else, and the plugins can be written by a model. So who
// may ask, what comes of it and who sends the answer are all decided here, by the user.

// AskRule is what there is to say about that.
type AskRule struct {
	// InRole is the role in which the model answers. It has to be named.
	InRole string
	// Reply is the plugin that sends the answers, and says how far a message is.
	Reply string
	// Memory is whether a message is answered with what was said before in its
	// conversation. After QuietHours without a message a new one begins.
	Memory     bool
	QuietHours int
	// MaxPerSender is how many messages that go by this rule one sender may send in any
	// hour. What counts for all rules together is in Thread.
	MaxPerSender int
	// TellRefused is whether those who may not ask are told so.
	TellRefused bool
	// TimeoutSeconds is how long the model may take for one answer, once it has begun.
	TimeoutSeconds int
	Texts          AskTexts
}

// AskTexts are what igor says itself, without the model.
type AskTexts struct {
	Busy    string `json:"busy"`    // too many are waiting
	Limit   string `json:"limit"`   // there were too many in the last hour
	Failed  string `json:"failed"`  // no answer came of it
	Refused string `json:"refused"` // this sender or place is not allowed
	New     string `json:"new"`     // to a message that only asks to start over
}

const (
	maxAskText        = 1000
	maxQuietHours     = 30 * 24
	maxAskWaiting     = 50
	defaultAskWaiting = 5
	maxAskTimeout     = 60 * 60
	defaultQuietHours = 12
)

// AskSteps is how often the model may be asked for one answer, each time with what its
// tools returned. limits.max_steps can only make it less.
const AskSteps = 10

func defaultAskTexts() AskTexts {
	return AskTexts{
		Busy:    "I am busy with other messages at the moment. Please try again in a few minutes.",
		Limit:   "I have had as many messages as I can take in an hour. Please try again later.",
		Failed:  "Sorry, I could not answer that. Please try again later.",
		Refused: "Sorry, I cannot answer messages from you here.",
		New:     "This is a new conversation. What would you like to know?",
	}
}

const askExample = `{"do": "ask", "role": "support", "reply": "chat_reply", "allow": {"senders": ["ada"], "places": ["help"]}}`

func readAskRule(data []byte) (*AskRule, error) {
	given := struct {
		Do             EventAction     `json:"do"`
		Role           string          `json:"role"`
		Reply          string          `json:"reply"`
		Allow          json.RawMessage `json:"allow"` // which readRule has read
		Memory         bool            `json:"memory"`
		QuietHours     int             `json:"quiet_hours"`
		MaxPerSender   int             `json:"max_per_sender"`
		TellRefused    bool            `json:"tell_refused"`
		TimeoutSeconds int             `json:"timeout_seconds"`
		Texts          AskTexts        `json:"texts"`
	}{Memory: true, QuietHours: defaultQuietHours, MaxPerSender: 10, TimeoutSeconds: 300, Texts: defaultAskTexts()}
	if err := readStrictly(data, &given); err != nil {
		if strings.Contains(err.Error(), `"max_waiting"`) {
			return nil, errors.New(`"max_waiting" counts for the thread as a whole, so it goes beside "events" and not in it`)
		}
		return nil, fmt.Errorf("%w. It has to be an object such as %s", err, askExample)
	}
	return &AskRule{
		InRole: given.Role, Reply: given.Reply,
		Memory: given.Memory, QuietHours: given.QuietHours, MaxPerSender: given.MaxPerSender,
		TellRefused: given.TellRefused, TimeoutSeconds: given.TimeoutSeconds, Texts: given.Texts,
	}, nil
}

func (c *Config) checkAsk(s Thread, a *AskRule) error {
	if a.InRole == "" {
		return fmt.Errorf(`"do": "ask" needs a "role", which says how the model answers and what it may use. There are: %s`, strings.Join(c.RoleNames(), ", "))
	}
	if _, err := c.FindRole(a.InRole); err != nil {
		return err
	}
	if err := c.pluginOfThread("reply", a.Reply, "the plugin that sends the answers"); err != nil {
		return err
	}
	if a.Reply == s.Plugin {
		return fmt.Errorf(`"reply" is %q, which is the plugin of the thread itself. The answers need one of their own`, a.Reply)
	}
	for _, n := range []struct {
		name             string
		value, min, most int
	}{
		{"quiet_hours", a.QuietHours, 1, maxQuietHours},
		{"max_per_sender", a.MaxPerSender, 1, maxEventsPerHour},
		{"timeout_seconds", a.TimeoutSeconds, 10, maxAskTimeout},
	} {
		if n.value < n.min || n.value > n.most {
			return fmt.Errorf("%q must be from %d to %d, got %d", n.name, n.min, n.most, n.value)
		}
	}
	for name, text := range map[string]string{"busy": a.Texts.Busy, "limit": a.Texts.Limit, "failed": a.Texts.Failed, "refused": a.Texts.Refused, "new": a.Texts.New} {
		if strings.TrimSpace(text) == "" {
			return fmt.Errorf(`"texts" has an empty %q. Leave it out for the usual one`, name)
		}
		if utf8.RuneCountInString(text) > maxAskText {
			return fmt.Errorf(`%q in "texts" is longer than %d characters`, name, maxAskText)
		}
	}
	return nil
}

// withheld are the tools that no task has which a message from outside has started. They
// have an effect beyond the answer: on what igor does later, and on what it is told.
//
// Every tool that is not a plugin is in here or in allowedForMessages, which a test checks.
// So a new one has to be thought about.
var withheld = []string{
	"remember", "forget",
	"schedule_plugin", "schedule_prompt", "start_background_task", "list_tasks", "task_status", "cancel_task", "resume_schedule", "whats_new",
	"search_plugins", "install_plugin", "describe_library",
}

var allowedForMessages = []string{RunCommandTool, "run_plugin", "describe_plugin", "previous_runs"}

// ForMessages returns the role without what a message from outside may never do, and the
// names of that, as far as the role had it.
func (r Role) ForMessages() (limited Role, without []string) {
	limited = r
	tools := r.Tools
	if slices.Contains(tools, Everything) {
		tools = RoleTools()
	}
	limited.Tools = nil
	for _, name := range tools {
		if slices.Contains(withheld, name) {
			without = append(without, name)
		} else {
			limited.Tools = append(limited.Tools, name)
		}
	}
	if r.WritePlugins {
		without = append(without, WritePlugins)
	}
	limited.WritePlugins = false
	return limited, without
}

// UseRoleForMessages is UseRole for a task that a message from outside has started.
func (c *Config) UseRoleForMessages(name string) (Config, error) {
	r, err := c.FindRole(name)
	if err != nil {
		return Config{}, err
	}
	limited, _ := r.ForMessages()
	out := *c
	out.Roles = maps.Clone(c.Roles)
	if out.Roles == nil {
		out.Roles = map[string]Role{}
	}
	out.Roles[r.Name] = limited
	return out.UseRole(r.Name)
}
