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

// An event source is a plugin that tells igor when something has happened, by calling
// emit(), and a rule that says what comes of that. The plugin runs without end or on a
// timer. In the config this is the section "sources"; the type is called EventSource
// because Sources are the places that plugins are installed from.
//
// Both halves are the user's. A model can write the plugin, so nothing that decides
// what an event may do is left to the plugin.

// EventSource is one of them.
type EventSource struct {
	Name        string
	Description string
	Plugin      string
	// Args are the arguments of the plugin, a JSON object, or empty.
	Args json.RawMessage
	Run  SourceRun
	Rule EventRule
	// MaxPerHour is how many events are accepted in any hour.
	MaxPerHour int
	// MaxRestarts is how many times in a row a continuous plugin is started again
	// after it has ended.
	MaxRestarts int
}

// SourceRun says when the plugin runs. Unless it is continuous, package tasks reads the
// rest, as it does for schedules; see tasks.SourceTiming.
type SourceRun struct {
	Continuous bool
	Text       string // such as "30m" or "08:00", if it was given as text
	// Every, At and Days are there if it was given as an object.
	Every string
	At    string
	Days  json.RawMessage
}

// EventRule says what igor does with an event.
type EventRule struct {
	Do EventAction
	// To is, for DoNotify, the destination or notification plugin.
	To string
	// Plugin and Args are, for DoRun, the plugin that gets the event and the arguments
	// it gets besides.
	Plugin string
	Args   json.RawMessage
}

// EventAction is a kind of rule. A new one needs a constant here, a case in check and
// one in handleEvents of package server.
type EventAction string

const (
	DoNotify EventAction = "notify" // send its text
	DoRun    EventAction = "run"    // call a plugin with it
)

// laterActions are planned. A config that uses one is refused with that reason.
var laterActions = []EventAction{"ask"}

// EventArg is the argument in which the plugin of a DoRun rule gets the event.
const EventArg = "event"

const (
	defaultEventsPerHour = 60
	maxEventsPerHour     = 3600
	defaultRestarts      = 10
	maxRestarts          = 1000
)

// EventSources are those that the config defines, in its order.
type EventSources []EventSource

// Find returns the source with a name.
func (all EventSources) Find(name string) (EventSource, bool) {
	i := slices.IndexFunc(all, func(one EventSource) bool { return one.Name == name })
	if i < 0 {
		return EventSource{}, false
	}
	return all[i], true
}

// Names lists them.
func (all EventSources) Names() []string {
	names := make([]string, len(all))
	for i, one := range all {
		names[i] = one.Name
	}
	return names
}

// ValidSourceName reports whether a source can have this name.
func ValidSourceName(name string) bool { return destinationNameRE.MatchString(name) }

const sourceExample = `{"plugin": "watch_lines", "run": "continuous", "events": {"do": "notify", "to": "ops"}}`

// UnmarshalJSON reads an object of names and sources, as that of Destinations does.
func (all *EventSources) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	members, err := membersOf(data)
	if err != nil {
		return errors.New(`sources has to be an object of names and sources, such as {"errors": ` + sourceExample + `}`)
	}
	*all = nil
	for _, m := range members {
		if _, twice := all.Find(m.name); twice {
			return fmt.Errorf("sources has %q twice", m.name)
		}
		one, err := readEventSource(m.name, data[m.value:m.end])
		if err != nil {
			return fmt.Errorf("sources: %q: %w", m.name, err)
		}
		*all = append(*all, one)
	}
	return nil
}

func readEventSource(name string, data []byte) (EventSource, error) {
	s := EventSource{Name: name}
	given := struct {
		Description string          `json:"description"`
		Plugin      string          `json:"plugin"`
		Args        json.RawMessage `json:"args"`
		Run         json.RawMessage `json:"run"`
		Events      json.RawMessage `json:"events"`
		MaxPerHour  int             `json:"max_per_hour"`
		MaxRestarts *int            `json:"max_restarts"`
	}{MaxPerHour: defaultEventsPerHour}
	if err := readStrictly(data, &given); err != nil {
		return s, fmt.Errorf("%w. It has to be an object such as %s", err, sourceExample)
	}
	s.Description, s.Plugin, s.MaxPerHour, s.MaxRestarts = given.Description, given.Plugin, given.MaxPerHour, defaultRestarts
	if given.MaxRestarts != nil {
		s.MaxRestarts = *given.MaxRestarts
	}
	var err error
	if s.Args, err = readArgs("args", given.Args); err != nil {
		return s, err
	}
	if s.Run, err = readSourceRun(given.Run); err != nil {
		return s, err
	}
	if given.Run != nil && !s.Run.Continuous && given.MaxRestarts != nil {
		return s, errors.New(`"max_restarts" is only for a source with "run": "continuous". One on a timer is paused after tasks.max_failures failed runs, as any schedule is`)
	}
	if len(given.Events) == 0 {
		return s, errors.New(`it needs "events", which says what comes of them, such as {"do": "notify", "to": "ops"}`)
	}
	rule := struct {
		Do     EventAction     `json:"do"`
		To     string          `json:"to"`
		Plugin string          `json:"plugin"`
		Args   json.RawMessage `json:"args"`
	}{}
	if err := readStrictly(given.Events, &rule); err != nil {
		// What a later version knows can have settings of its own. That it is not
		// there yet is the better thing to say.
		var only struct {
			Do EventAction `json:"do"`
		}
		if json.Unmarshal(given.Events, &only) == nil && slices.Contains(laterActions, only.Do) {
			return s, only.Do.unknown()
		}
		return s, fmt.Errorf(`"events": %w`, err)
	}
	s.Rule = EventRule{Do: rule.Do, To: rule.To, Plugin: rule.Plugin}
	s.Rule.Args, err = readArgs("args of events", rule.Args)
	return s, err
}

func readSourceRun(raw json.RawMessage) (SourceRun, error) {
	wrong := errors.New(`it needs "run": "continuous" for a plugin that runs without end, or when to run it, such as "5m", "08:00" or {"at": "08:00", "days": ["mon", "thu"]}`)
	if len(raw) == 0 {
		return SourceRun{}, wrong
	}
	var run SourceRun
	if json.Unmarshal(raw, &run.Text) == nil {
		if run.Text = strings.TrimSpace(run.Text); run.Text == "" {
			return run, wrong
		}
		if run.Text == "continuous" {
			return SourceRun{Continuous: true}, nil
		}
		return run, nil
	}
	timing := struct {
		Every string          `json:"every"`
		At    string          `json:"at"`
		Days  json.RawMessage `json:"days"`
	}{}
	if err := readStrictly(raw, &timing); err != nil {
		return run, fmt.Errorf(`"run": %w; %w`, err, wrong)
	}
	return SourceRun{Every: timing.Every, At: timing.At, Days: timing.Days}, nil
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
	knows := fmt.Sprintf("This version of igor knows %q, which sends the text of an event, and %q, which gives it to a plugin", DoNotify, DoRun)
	switch {
	case a == "":
		return errors.New(`"events" needs a "do". ` + knows)
	case slices.Contains(laterActions, a):
		return fmt.Errorf(`"do": %q is planned, but not available yet. %s`, a, knows)
	}
	return fmt.Errorf(`"do": %q is not something that can be done with an event. %s`, a, knows)
}

var eventArgRE = regexp.MustCompile(`(?i)^` + EventArg + `$`)

func (c *Config) checkEventSources() error {
	for _, s := range c.EventSources {
		if err := c.checkEventSource(s); err != nil {
			return fmt.Errorf("sources: %q: %w", s.Name, err)
		}
	}
	return nil
}

func (c *Config) checkEventSource(s EventSource) error {
	if !ValidSourceName(s.Name) {
		return errors.New("this cannot be the name of a source: use small letters, digits, - and _, 40 at most, beginning with a letter or a digit")
	}
	if n := len([]rune(s.Description)); n > maxDestinationText {
		return fmt.Errorf("the description is longer than %d characters", maxDestinationText)
	}
	if err := c.pluginOfSource("plugin", s.Plugin, "the plugin that produces the events"); err != nil {
		return err
	}
	if s.MaxPerHour < 1 || s.MaxPerHour > maxEventsPerHour {
		return fmt.Errorf(`"max_per_hour" must be from 1 to %d, got %d`, maxEventsPerHour, s.MaxPerHour)
	}
	if s.MaxRestarts < 0 || s.MaxRestarts > maxRestarts {
		return fmt.Errorf(`"max_restarts" must be from 0 to %d, got %d`, maxRestarts, s.MaxRestarts)
	}
	switch rule := s.Rule; rule.Do {
	case DoNotify:
		switch {
		case rule.Plugin != "" || rule.Args != nil:
			return fmt.Errorf(`"events": "plugin" and "args" go with "do": %q. With %q, say where to send it with "to"`, DoRun, DoNotify)
		case rule.To == "":
			return errors.New(`"events": "do": "notify" needs "to", the name of a destination or a notification plugin`)
		case rule.To == NoNotify || rule.To == DefaultNotify || !toolNameRE.MatchString(rule.To):
			return fmt.Errorf(`"events": "to" must be the name of a destination or a notification plugin, got %q`, rule.To)
		}
	case DoRun:
		if rule.To != "" {
			return fmt.Errorf(`"events": "to" goes with "do": %q. With %q, say which plugin gets the event with "plugin"`, DoNotify, DoRun)
		}
		if err := c.pluginOfSource("plugin", rule.Plugin, "the plugin that gets each event"); err != nil {
			return fmt.Errorf(`"events": %w`, err)
		}
		members, _ := membersOf(rule.Args)
		for _, m := range members {
			if eventArgRE.MatchString(m.name) {
				return fmt.Errorf(`"events": "args" cannot have %q, in which igor gives the plugin the event`, m.name)
			}
		}
	default:
		return rule.Do.unknown()
	}
	return nil
}

func (c *Config) pluginOfSource(setting, name, what string) error {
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
