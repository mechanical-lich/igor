package config

import (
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
	// Senders and Places are who may ask and from where, as the thread's plugin names
	// them. Empty means nobody and nowhere, and Everything alone means all.
	Senders, Places []string
	// Memory is whether a message is answered with what was said before in its
	// conversation. After QuietHours without a message a new one begins.
	Memory     bool
	QuietHours int
	// MaxPerSender is how many messages one sender may send in any hour, and MaxWaiting how
	// many of the thread may wait for the model.
	MaxPerSender, MaxWaiting int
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
	maxAllowed        = 1000
	maxAllowedText    = 200 // the same as for what the plugin gives
	maxAskText        = 1000
	maxQuietHours     = 30 * 24
	maxAskWaiting     = 50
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
		Do    EventAction `json:"do"`
		Role  string      `json:"role"`
		Reply string      `json:"reply"`
		Allow struct {
			Senders []string `json:"senders"`
			Places  []string `json:"places"`
		} `json:"allow"`
		Memory         bool     `json:"memory"`
		QuietHours     int      `json:"quiet_hours"`
		MaxPerSender   int      `json:"max_per_sender"`
		MaxWaiting     int      `json:"max_waiting"`
		TellRefused    bool     `json:"tell_refused"`
		TimeoutSeconds int      `json:"timeout_seconds"`
		Texts          AskTexts `json:"texts"`
	}{Memory: true, QuietHours: defaultQuietHours, MaxPerSender: 10, MaxWaiting: 5, TimeoutSeconds: 300, Texts: defaultAskTexts()}
	if err := readStrictly(data, &given); err != nil {
		if strings.Contains(err.Error(), ".allow") {
			return nil, fmt.Errorf(`%w. "senders" and "places" are lists of texts, each in quotes, such as {"senders": ["1234"], "places": ["5678"]}`, err)
		}
		return nil, fmt.Errorf("%w. It has to be an object such as %s", err, askExample)
	}
	return &AskRule{
		InRole: given.Role, Reply: given.Reply, Senders: given.Allow.Senders, Places: given.Allow.Places,
		Memory: given.Memory, QuietHours: given.QuietHours, MaxPerSender: given.MaxPerSender, MaxWaiting: given.MaxWaiting,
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
	for _, l := range []struct {
		name string
		list []string
	}{{"senders", a.Senders}, {"places", a.Places}} {
		if len(l.list) > maxAllowed {
			return fmt.Errorf("%q has more than %d entries", l.name, maxAllowed)
		}
		for _, one := range l.list {
			switch {
			case one == Everything && len(l.list) > 1:
				return fmt.Errorf("%q in %q already stands for all of them, so it has to be alone", Everything, l.name)
			case strings.TrimSpace(one) != one || one == "":
				return fmt.Errorf("%q has %q in it, which is empty or has spaces around it", l.name, one)
			case utf8.RuneCountInString(one) > maxAllowedText:
				return fmt.Errorf("%q has an entry that is longer than %d characters", l.name, maxAllowedText)
			}
		}
	}
	for _, n := range []struct {
		name             string
		value, min, most int
	}{
		{"quiet_hours", a.QuietHours, 1, maxQuietHours},
		{"max_per_sender", a.MaxPerSender, 1, maxEventsPerHour},
		{"max_waiting", a.MaxWaiting, 1, maxAskWaiting},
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

// Allows reports whether a sender may ask from a place.
func (a *AskRule) Allows(sender, place string) bool {
	return lists(a.Senders, sender) && lists(a.Places, place)
}

// Who says in words who may ask, and from where.
func (a *AskRule) Who() string {
	list := func(all []string, none, any, one, more string) string {
		switch {
		case len(all) == 0:
			return none
		case all[0] == Everything:
			return any
		case len(all) == 1:
			return one + all[0]
		}
		return more + strings.Join(all, ", ")
	}
	return list(a.Senders, "nobody", "ANYONE", "the sender ", "the senders ") + ", " +
		list(a.Places, "nowhere", "in ANY place", "in the place ", "in the places ")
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
