package config

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// A thread can have several rules, for one connection to a service that is to do different
// things in different places. They are tried in order, and the first whose "allow" has both
// the sender and the place of an event decides what becomes of it. An event that none
// allows is refused.
//
// A rule without "allow" is for every event. So it can only be the last, and it cannot be
// one to ask the model: that somebody may do that has to be written down.

// Allow is who a rule is for, and where, as the thread's plugin names them. Empty means
// nobody and nowhere, and Everything alone means all.
type Allow struct {
	Senders []string `json:"senders"`
	Places  []string `json:"places"`
}

const (
	maxAllowed     = 1000
	maxAllowedText = 200 // the same as for what the plugin gives
	maxRules       = 20
)

// Allows reports whether both are in the lists. An event that does not say who sent it, or
// where, is not allowed by any.
func (a *Allow) Allows(sender, place string) bool {
	return sender != "" && place != "" && lists(a.Senders, sender) && lists(a.Places, place)
}

// Who says in words who that is, and where.
func (a *Allow) Who() string {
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

func (a *Allow) check() error {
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
	return nil
}

// Match returns the rule for an event, or nil if there is none. Both are empty for an event
// that says nothing of them.
func (t *Thread) Match(sender, place string) *EventRule {
	for i := range t.Rules {
		if r := &t.Rules[i]; r.Allow == nil || r.Allow.Allows(sender, place) {
			return r
		}
	}
	return nil
}

// RuleCalled returns the rule with this Key, or nil.
func (t *Thread) RuleCalled(key string) *EventRule {
	i := slices.IndexFunc(t.Rules, func(r EventRule) bool { return r.Key == key })
	if i < 0 {
		return nil
	}
	return &t.Rules[i]
}

// Asks reports whether the model answers any of its events.
func (t *Thread) Asks() bool {
	return slices.ContainsFunc(t.Rules, func(r EventRule) bool { return r.Do == DoAsk })
}

// Plain reports whether it has a single rule, for every event.
func (t *Thread) Plain() bool { return len(t.Rules) == 1 && t.Rules[0].Allow == nil }

// Position names a rule for the user, with a space after it, or is empty if there is no other.
func (t *Thread) Position(r *EventRule) string {
	if len(t.Rules) > 1 {
		for i := range t.Rules {
			if t.Rules[i].Key == r.Key {
				return fmt.Sprintf("rule %d ", i+1)
			}
		}
	}
	return ""
}

// Hidden returns the positions of rules that no event can come to, as those before them
// allow all that they do.
func (t *Thread) Hidden() []int {
	var out []int
	for i, r := range t.Rules {
		if r.Allow == nil || len(r.Allow.Senders) == 0 || len(r.Allow.Places) == 0 {
			continue
		}
		taken := func(sender, place string) bool {
			// Everything is in a list only if that stands for all.
			return slices.ContainsFunc(t.Rules[:i], func(before EventRule) bool { return before.Allow.Allows(sender, place) })
		}
		if !slices.ContainsFunc(r.Allow.Senders, func(sender string) bool {
			return slices.ContainsFunc(r.Allow.Places, func(place string) bool { return !taken(sender, place) })
		}) {
			out = append(out, i+1)
		}
	}
	return out
}

// setKeys gives each rule a name that stays the same if others are added or moved. What is
// remembered of a rule goes by it.
func (t *Thread) setKeys() {
	count := map[string]int{}
	for i := range t.Rules {
		r := &t.Rules[i]
		switch r.Do {
		case DoAsk:
			r.Key = r.Ask.InRole
		case DoRun:
			r.Key = "run " + r.Plugin
		default:
			r.Key = string(r.Do) + " " + r.To
		}
		if count[r.Key]++; count[r.Key] > 1 {
			r.Key += fmt.Sprintf(" #%d", count[r.Key])
		}
	}
}
