package agent

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/tasks"
)

// timingArgs is how a call to a schedule tool says when to run.
type timingArgs struct {
	tasks.Timing
	Once     string `json:"once"`
	StartNow flag   `json:"start_now"`
}

// flag is a boolean that may also arrive as text, which some models send.
type flag bool

func (f *flag) UnmarshalJSON(data []byte) error {
	switch strings.ToLower(strings.Trim(string(data), `" `)) {
	case "true":
		*f = true
	case "false", "null", "":
		*f = false
	default:
		return errors.New(`"start_now" must be true or false`)
	}
	return nil
}

// plan is when something is to run: once at a moment, or repeatedly.
type plan struct {
	once     time.Time // zero if it repeats
	timing   tasks.Timing
	startNow bool
}

const onceExample = `"once" for a single run, as in {"once": "in 10 minutes"} or {"once": "tomorrow at 09:00"}`

// plan checks the timing from a call. least is the shortest interval allowed,
// in seconds, and what says what that is for.
func (t *taskTools) plan(args timingArgs, least int, what string) (plan, error) {
	now := t.Store.Now()
	repeats := args.Every != "" || args.At != "" || len(args.Days) > 0
	if args.Once != "" {
		once, err := tasks.ParseMoment(args.Once, now)
		// The same moment given again in "at" or "every" changes nothing.
		again, _, isMoment := args.Timing.Moment(now)
		restated := err == nil && isMoment && again.Equal(once) && len(args.Days) == 0
		if (repeats && !restated) || bool(args.StartNow) {
			return plan{}, errors.New(`"once" is for a single run and cannot be combined with "at", "every", "days" or "start_now": to run once keep only "once"; to repeat, remove it`)
		}
		return plan{once: once}, err
	}
	timing, err := args.Timing.Tidy().Normal()
	if err != nil {
		// A single moment in the wrong place is better pointed out than
		// explained as a bad time of day. It is not taken as "once" without
		// asking, because the field it is in says that it repeats.
		if _, text, ok := args.Timing.Moment(now); ok {
			return plan{}, fmt.Errorf(`%w. For a single run use "once" instead, as in {"once": %q}`, err, text)
		}
		if !repeats {
			return plan{}, fmt.Errorf("%w, or %s", err, onceExample)
		}
		return plan{}, err
	}
	if timing.Every == "" {
		if args.StartNow {
			return plan{}, errors.New(`"start_now" only works with "every": a schedule with "at" first runs the next time that comes round. Remove "start_now", or give "every" instead of "at"`)
		}
		// A time of day comes round once a day at most, so never too often.
		return plan{timing: timing}, nil
	}
	gap, err := tasks.ParseInterval(timing.Every)
	if err != nil {
		return plan{}, err
	}
	if shortest := time.Duration(least) * time.Second; gap < shortest {
		return plan{}, fmt.Errorf("every %s is too often%s; the shortest interval allowed is %s", timing.Every, what, shortest)
	}
	return plan{timing: timing, startNow: bool(args.StartNow)}, nil
}

// lines is the part of a question that says when it will run.
func (p plan) lines(store *tasks.Store) (string, error) {
	if !p.once.IsZero() {
		return "  When:       once, on " + store.Show(p.once), nil
	}
	if p.startNow {
		return whenLines(p.timing, "First run", "as soon as you approve"), nil
	}
	now := store.Now()
	first, err := p.timing.Next(now, now)
	if err != nil {
		return "", err
	}
	return whenLines(p.timing, "First run", store.Show(first)), nil
}

func whenLines(timing tasks.Timing, label, run string) string {
	return fmt.Sprintf("  How often:  %s\n  %-10s  %s", timing.InWords(), label+":", run)
}

// afterwards is the end of a question: how long this goes on.
func (p plan) afterwards() string {
	if !p.once.IsZero() {
		return onceOnly
	}
	return keepsRunning
}

const (
	keepsRunning = "It will keep running after this chat ends, whenever igor-server is running, until it is cancelled."
	onceOnly     = "It will run once, even if this chat has ended by then, and not again. If igor-server is not running at that time, it runs when the server next starts."
)

// scheduleParams adds the parameters that say when to run to those that say
// what. Both schedule tools take them, so that a single run and a repeating one
// are the same call with another word in it, and the model has no more tools to
// read about.
func scheduleParams(what map[string]any, required string) map[string]any {
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	what["once"] = text(`Run one time only: "in 10 minutes", "tomorrow at 09:00" or "2026-12-25 09:00"`)
	what["at"] = text(`Repeat at this local time of day, such as "08:00"`)
	what["days"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"},
		"description": `Only with at: which days, such as ["mon", "thu"] or ["weekdays"]. Leave out for every day`}
	what["every"] = text(`Repeat with this gap, such as "30m" or "12h"`)
	what["start_now"] = map[string]any{"type": "boolean", "description": "Only with every: do the first run at once, not one gap from now"}
	what["title"] = text("A few words saying what this is for")
	return map[string]any{"type": "object", "properties": what, "required": []string{required, "title"}}
}

// scheduled says what was set up, for the result of the call.
func (t *taskTools) scheduled(what, id, runs, first string) string {
	return t.withServerState(fmt.Sprintf("Scheduled %s to run %s, as %s. %s", what, runs, id, first))
}
