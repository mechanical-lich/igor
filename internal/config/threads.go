package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// A thread is a plugin that igor-server keeps running, and that tells igor when something
// has happened, by calling emit(), with a rule that says what comes of that. It has nothing
// to do with threads of the operating system, or with those of a conversation in a chat
// service.
//
// Both halves are the user's. A model can write the plugin, so nothing that decides
// what an event may do is left to the plugin.

// Thread is one of them.
type Thread struct {
	Name        string
	Description string
	Plugin      string
	// Args are the arguments of the plugin, a JSON object, or empty.
	Args json.RawMessage
	// Rules say what comes of its events. The first that matches decides; see allow.go.
	Rules []EventRule
	// MaxPerHour is how many events are accepted in any hour, by all rules together, and
	// MaxWaiting how many messages may wait for the model.
	MaxPerHour, MaxWaiting int
	// MaxRestarts is how many times in a row the plugin is started again after it
	// has ended.
	MaxRestarts int
}

// EventRule says what igor does with an event.
type EventRule struct {
	// Key tells it from the other rules of the thread.
	Key string
	Do  EventAction
	// Allow is which events it is for, or nil for all.
	Allow *Allow
	// To is, for DoNotify, the destination or notification plugin.
	To string
	// Plugin and Args are, for DoRun, the plugin that gets the event and the arguments
	// it gets besides.
	Plugin string
	Args   json.RawMessage
	// Ask is there for DoAsk.
	Ask *AskRule
}

// EventAction is a kind of rule. A new one needs a constant here, a case in check and
// one in handleEvents of package server.
type EventAction string

const (
	DoNotify EventAction = "notify" // send its text
	DoRun    EventAction = "run"    // call a plugin with it
	DoAsk    EventAction = "ask"    // have the model answer it; see ask.go
)

// EventArg is the argument in which the plugin of a DoRun rule gets the event.
const EventArg = "event"

const (
	defaultEventsPerHour = 60
	maxEventsPerHour     = 3600
	defaultRestarts      = 10
	maxRestarts          = 1000
)

// Threads are those that the config defines, in its order.
type Threads []Thread

// checkOldSections says what to write in place of a section that has another name now. Any
// other mistake is left for the decoder to find.
func checkOldSections(data []byte) error {
	members, _ := membersOf(data)
	for _, m := range members {
		if strings.EqualFold(m.name, "sources") {
			return errors.New(`there is no "sources" section. For plugins that report events it is called "threads", and has no "run". For places to install plugins from it is "plugin_sources"`)
		}
	}
	return nil
}

// Find returns the thread with a name.
func (all Threads) Find(name string) (Thread, bool) {
	i := slices.IndexFunc(all, func(one Thread) bool { return one.Name == name })
	if i < 0 {
		return Thread{}, false
	}
	return all[i], true
}

// Names lists them.
func (all Threads) Names() []string {
	names := make([]string, len(all))
	for i, one := range all {
		names[i] = one.Name
	}
	return names
}

// ValidThreadName reports whether a thread can have this name.
func ValidThreadName(name string) bool { return destinationNameRE.MatchString(name) }

const threadExample = `{"plugin": "watch_lines", "events": {"do": "notify", "to": "ops"}}`

// UnmarshalJSON reads an object of names and threads, as that of Destinations does.
func (all *Threads) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	members, err := membersOf(data)
	if err != nil {
		return errors.New(`threads has to be an object of names and threads, such as {"errors": ` + threadExample + `}`)
	}
	*all = nil
	for _, m := range members {
		if _, twice := all.Find(m.name); twice {
			return fmt.Errorf("threads has %q twice", m.name)
		}
		one, err := readThread(m.name, data[m.value:m.end])
		if err != nil {
			return fmt.Errorf("threads: %q: %w", m.name, err)
		}
		*all = append(*all, one)
	}
	return nil
}

func readThread(name string, data []byte) (Thread, error) {
	s := Thread{Name: name}
	given := struct {
		Description string          `json:"description"`
		Plugin      string          `json:"plugin"`
		Args        json.RawMessage `json:"args"`
		Events      json.RawMessage `json:"events"`
		MaxPerHour  int             `json:"max_per_hour"`
		MaxWaiting  *int            `json:"max_waiting"`
		MaxRestarts *int            `json:"max_restarts"`
	}{MaxPerHour: defaultEventsPerHour}
	members, _ := membersOf(data)
	for _, m := range members {
		if strings.EqualFold(m.name, "run") {
			return s, errors.New(`there is no "run" in a thread: take it out, as every thread runs without end. For a plugin that is to look now and then, have it do so in a loop with wait(), such as wait(300) for every five minutes. For one that runs at set times, use a schedule`)
		}
	}
	if err := readStrictly(data, &given); err != nil {
		return s, fmt.Errorf("%w. It has to be an object such as %s", err, threadExample)
	}
	s.Description, s.Plugin, s.MaxPerHour, s.MaxRestarts = given.Description, given.Plugin, given.MaxPerHour, defaultRestarts
	if given.MaxRestarts != nil {
		s.MaxRestarts = *given.MaxRestarts
	}
	var err error
	if s.Args, err = readArgs("args", given.Args); err != nil {
		return s, err
	}
	if len(given.Events) == 0 {
		return s, errors.New(`it needs "events", which says what comes of them, such as {"do": "notify", "to": "ops"}`)
	}
	if s.Rules, err = readRules(given.Events); err != nil {
		return s, err
	}
	s.setKeys()
	s.MaxWaiting = defaultAskWaiting
	if given.MaxWaiting != nil {
		if s.MaxWaiting = *given.MaxWaiting; !s.Asks() {
			return s, errors.New(`"max_waiting" is about messages for the model, and no rule of this thread has "do": "ask"`)
		}
	}
	return s, nil
}

// readRules reads one rule, or a list of them.
func readRules(data []byte) ([]EventRule, error) {
	if data = bytes.TrimSpace(data); data[0] != '[' {
		r, err := readRule(data)
		return []EventRule{r}, inEvents(1, 1, err)
	}
	var given []json.RawMessage
	if err := json.Unmarshal(data, &given); err != nil {
		return nil, inEvents(1, 1, err)
	}
	if len(given) == 0 || len(given) > maxRules {
		return nil, fmt.Errorf(`"events" has to be a rule or a list of 1 to %d rules, got a list of %d`, maxRules, len(given))
	}
	var out []EventRule
	for i, one := range given {
		r, err := readRule(one)
		if err != nil {
			return nil, inEvents(i+1, len(given), err)
		}
		out = append(out, r)
	}
	return out, nil
}

// inEvents says where a mistake is.
func inEvents(rule, of int, err error) error {
	switch {
	case err == nil:
		return nil
	case of > 1:
		return fmt.Errorf(`"events": rule %d: %w`, rule, err)
	}
	return fmt.Errorf(`"events": %w`, err)
}

func readRule(data []byte) (r EventRule, err error) {
	var first struct {
		Do    EventAction     `json:"do"`
		Allow json.RawMessage `json:"allow"`
	}
	if json.Unmarshal(data, &first) == nil && len(first.Allow) > 0 && string(first.Allow) != "null" {
		r.Allow = &Allow{}
		if err := readStrictly(first.Allow, r.Allow); err != nil {
			return r, fmt.Errorf(`"allow": %w. It has two lists of texts, each in quotes, such as {"senders": ["1234"], "places": ["5678"]}`, err)
		}
	}
	if first.Do == DoAsk {
		r.Do = DoAsk
		r.Ask, err = readAskRule(data)
		return r, err
	}
	rule := struct {
		Do     EventAction     `json:"do"`
		Allow  json.RawMessage `json:"allow"`
		To     string          `json:"to"`
		Plugin string          `json:"plugin"`
		Args   json.RawMessage `json:"args"`
	}{}
	if err := readStrictly(data, &rule); err != nil {
		return r, err
	}
	r.Do, r.To, r.Plugin = rule.Do, rule.To, rule.Plugin
	r.Args, err = readArgs("args of events", rule.Args)
	return r, err
}

func readStrictly(data []byte, into any) error {
	members, err := membersOf(data)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, m := range members {
		if name := strings.ToLower(m.name); seen[name] {
			return fmt.Errorf("it has %q twice", m.name)
		} else {
			seen[name] = true
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return errors.New(strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// readArgs returns the arguments as they are written, which keeps a long number exact.
func readArgs(what string, raw json.RawMessage) (json.RawMessage, error) {
	if text := string(bytes.TrimSpace(raw)); text == "" || text == "null" {
		return nil, nil
	}
	if _, err := membersOf(raw); err != nil {
		return nil, fmt.Errorf(`the %s have to be an object, such as {"path": "log.txt"}`, what)
	}
	var short bytes.Buffer
	if err := json.Compact(&short, raw); err != nil {
		return nil, err
	}
	return short.Bytes(), nil
}

func (a EventAction) unknown() error {
	knows := fmt.Sprintf("This version of igor knows %q, which sends the text of an event, %q, which gives it to a plugin, and %q, which has the model answer it", DoNotify, DoRun, DoAsk)
	if a == "" {
		return errors.New(`it needs a "do". ` + knows)
	}
	return fmt.Errorf(`"do": %q is not something that can be done with an event. %s`, a, knows)
}

var eventArgRE = regexp.MustCompile(`(?i)^` + EventArg + `$`)

func (c *Config) checkThreads() error {
	for _, s := range c.Threads {
		if err := c.checkThread(s); err != nil {
			return fmt.Errorf("threads: %q: %w", s.Name, err)
		}
	}
	return nil
}

func (c *Config) checkThread(s Thread) error {
	if !ValidThreadName(s.Name) {
		return errors.New("this cannot be the name of a thread: use small letters, digits, - and _, 40 at most, beginning with a letter or a digit")
	}
	if n := len([]rune(s.Description)); n > maxDestinationText {
		return fmt.Errorf("the description is longer than %d characters", maxDestinationText)
	}
	if err := c.pluginOfThread("plugin", s.Plugin, "the plugin that produces the events"); err != nil {
		return err
	}
	if s.MaxPerHour < 1 || s.MaxPerHour > maxEventsPerHour {
		return fmt.Errorf(`"max_per_hour" must be from 1 to %d, got %d`, maxEventsPerHour, s.MaxPerHour)
	}
	if s.MaxRestarts < 0 || s.MaxRestarts > maxRestarts {
		return fmt.Errorf(`"max_restarts" must be from 0 to %d, got %d`, maxRestarts, s.MaxRestarts)
	}
	if s.MaxWaiting < 1 || s.MaxWaiting > maxAskWaiting {
		return fmt.Errorf(`"max_waiting" must be from 1 to %d, got %d`, maxAskWaiting, s.MaxWaiting)
	}
	for i, rule := range s.Rules {
		err := c.checkRule(s, rule)
		if err == nil && rule.Allow == nil && i < len(s.Rules)-1 {
			err = errors.New(`it has no "allow", so it is for every event and none would come to the rules after it. Only the last rule can do without`)
		}
		if err != nil {
			return inEvents(i+1, len(s.Rules), err)
		}
	}
	return nil
}

func (c *Config) checkRule(s Thread, rule EventRule) error {
	if rule.Allow != nil {
		if err := rule.Allow.check(); err != nil {
			return fmt.Errorf(`"allow": %w`, err)
		}
	}
	switch rule.Do {
	case DoNotify:
		switch {
		case rule.Plugin != "" || rule.Args != nil:
			return fmt.Errorf(`"plugin" and "args" go with "do": %q. With %q, say where to send it with "to"`, DoRun, DoNotify)
		case rule.To == "":
			return errors.New(`"do": "notify" needs "to", the name of a destination or a notification plugin`)
		case rule.To == NoNotify || rule.To == DefaultNotify || !toolNameRE.MatchString(rule.To):
			return fmt.Errorf(`"to" must be the name of a destination or a notification plugin, got %q`, rule.To)
		}
	case DoRun:
		if rule.To != "" {
			return fmt.Errorf(`"to" goes with "do": %q. With %q, say which plugin gets the event with "plugin"`, DoNotify, DoRun)
		}
		if err := c.pluginOfThread("plugin", rule.Plugin, "the plugin that gets each event"); err != nil {
			return err
		}
		members, _ := membersOf(rule.Args)
		for _, m := range members {
			if eventArgRE.MatchString(m.name) {
				return fmt.Errorf(`"args" cannot have %q, in which igor gives the plugin the event`, m.name)
			}
		}
	case DoAsk:
		if rule.Allow == nil {
			return fmt.Errorf(`"do": "ask" needs "allow", which says who may ask and where, such as %s. With empty lists nobody may yet`, `{"senders": ["1234"], "places": ["5678"]}`)
		}
		return c.checkAsk(s, rule.Ask)
	default:
		return rule.Do.unknown()
	}
	return nil
}

func (c *Config) pluginOfThread(setting, name, what string) error {
	_, builtin := builtinTools[name]
	_, destination := c.Destinations.Find(name)
	switch {
	case name == "":
		return fmt.Errorf("it needs a %q, %s", setting, what)
	case !toolNameRE.MatchString(name):
		return fmt.Errorf("%q must be the name of a plugin, got %q", setting, name)
	case builtin || slices.Contains(hostTools, name):
		return fmt.Errorf("%q is %q, which is a tool of igor's own and does not work with events", setting, name)
	case destination:
		return fmt.Errorf("%q is %q, which is a destination and not a plugin", setting, name)
	}
	return nil
}
