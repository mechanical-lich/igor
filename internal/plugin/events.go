package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/safetext"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

// A plugin that the user's config names as a source tells igor with emit(event) that
// something has happened. What comes of it is for the rule in the config. The plugin is
// only told whether the event was accepted.
//
// emit is there in every plugin, so that one can be tried out before it is a source. But
// igor-server alone sets OnEmit, for the run of a source. Anywhere else nothing accepts
// the event, so no plugin that a model runs can set off a rule.
//
// wait(seconds) is for a plugin that runs without end. It is known everywhere too, so
// that such a plugin loads, but fails in all others: they hold up the next one.

// Names of these functions. A script can have one of its own.
const (
	EmitFunc = "emit"
	WaitFunc = "wait"
)

const (
	maxEventID   = 200       // characters
	maxEventData = 32 << 10  // bytes of JSON
	maxDataDepth = 20        // of lists and maps in each other
	maxDataItems = 10_000    // in all
	maxWait      = 60 * 60   // seconds
	forever      = 1 << 62   // as long as a time limit can be
	maxUnheard   = maxUnsent // events listed in the result of a run that is no source's
	neverWaits   = 1<<63 - 1 // see Life
)

// Event is what a plugin reports. The text is safe to show, and there are no secrets in
// any of it.
type Event struct {
	Text string
	ID   string          // or empty; the same event has the same one each time
	Data json.RawMessage // or empty
}

// Verdict is what the script is told.
type Verdict struct {
	Accepted bool
	Reason   string // why not: "duplicate", "limit" or "not a source"
}

// Why an event is not accepted.
const (
	Duplicate = "duplicate"
	OverLimit = "limit"
	NoSource  = "not a source"
)

// OnEmit sets what takes the events. An error ends the script: the event may be lost, and
// the script has to know. Without it the plugins are no source.
func (r *Registry) OnEmit(take func(ctx context.Context, e Event) (Verdict, error)) { r.onEmit = take }

// EventSources are those in the config.
func (r *Registry) EventSources() config.EventSources { return r.sources }

// Life is how a plugin that runs without end is doing. It can be read while that runs.
type Life struct{ busySince atomic.Int64 }

// BusySince is when the plugin last came back from wait(), or began. It is zero while it
// waits.
func (l *Life) BusySince() time.Time {
	if at := l.busySince.Load(); at != neverWaits && at != 0 {
		return time.Unix(0, at)
	}
	return time.Time{}
}

func (l *Life) busy()  { l.busySince.Store(time.Now().UnixNano()) }
func (l *Life) waits() { l.busySince.Store(neverWaits) }

// Continue runs a plugin until it ends by itself or ctx is done, with no limit on its time
// or its loops. It returns what the plugin returned, as text.
//
// Nothing is collected while it runs: what it prints goes to its log.
func (r *Registry) Continue(ctx context.Context, name, argsJSON string, life *Life) (string, error) {
	r.life = life
	defer func() { r.life = nil }()
	life.busy()
	printed, value, _, err := r.callValue(ctx, name, argsJSON, asContinuous)
	if err != nil {
		return "", err
	}
	return r.asText(printed, value), nil
}

func (r *Registry) registerEvents(to sandbox.Registrar) {
	to.RegisterFunc(EmitFunc, func(args ...any) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("%s expects 1 argument, the event, got %d", EmitFunc, len(args))
		}
		c := r.running
		if c == nil {
			return nil, errors.New("emit can only be used while run is running, not in manifest() or outside the functions")
		}
		e, err := r.readEvent(args[0])
		if err != nil {
			return nil, err
		}
		v := Verdict{Reason: NoSource}
		if r.onEmit != nil {
			if v, err = r.onEmit(r.callCtx, e); err != nil {
				return nil, fmt.Errorf("the event could not be taken: %w", err)
			}
		} else if len(c.unheard) < maxUnheard {
			c.unheard = append(c.unheard, e)
		} else {
			c.moreUnheard++
		}
		return map[string]any{"accepted": v.Accepted, "reason": v.Reason}, nil
	})

	to.RegisterFunc(WaitFunc, func(args ...any) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("%s expects 1 argument, a number of seconds, got %d", WaitFunc, len(args))
		}
		seconds, ok := number(args[0])
		if !ok || seconds < 0 || seconds > maxWait || math.IsNaN(seconds) {
			return nil, fmt.Errorf("%s expects a number of seconds from 0 to %d, got %s", WaitFunc, maxWait, quoted(args[0]))
		}
		life := r.life
		if r.running == nil || life == nil {
			return nil, errors.New(`wait can only be used in a plugin that igor-server runs without end, which only the user can set up, as a source with "run": "continuous" in the config. Anywhere else a plugin has to finish. Up to here this one worked`)
		}
		life.waits()
		defer life.busy()
		timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil, nil
		case <-r.callCtx.Done():
			return nil, r.callCtx.Err() // which no script can catch
		}
	})
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

const eventShape = `it has to be a text, or a map with "text" and, if you like, "id" and "data"`

// readEvent checks what a script gave to emit, and makes it safe.
func (r *Registry) readEvent(given any) (e Event, err error) {
	wrong := func(format string, args ...any) (Event, error) {
		return Event{}, fmt.Errorf("this is not an event: "+format, args...)
	}
	text, isText := given.(string)
	if !isText {
		m, ok := given.(map[string]any)
		if !ok {
			return wrong(eventShape)
		}
		for key := range m {
			if key != "text" && key != "id" && key != "data" {
				return wrong("%s cannot be in it: %s. Put anything else in \"data\"", quoted(key), eventShape)
			}
		}
		if text, ok = m["text"].(string); !ok {
			return wrong(`"text" has to be a text: %s`, eventShape)
		}
		switch id := m["id"].(type) {
		case nil:
		case string:
			e.ID = id
		case int, int64:
			e.ID = fmt.Sprint(id)
		default:
			return wrong(`"id" has to be a text or a whole number`)
		}
		if e.Data, err = r.readData(m["data"]); err != nil {
			return wrong(`"data" %w`, err)
		}
	}
	safe := func(s string) string {
		blank := r.sb.Secrets().Blank
		return strings.TrimSpace(blank(safetext.Clean(blank(s))))
	}
	if e.Text = CutNotice(safe(text), MaxNotice, ""); e.Text == "" {
		return wrong("its text is empty")
	}
	// Not cut, as two events could then have the same.
	if e.ID = strings.ReplaceAll(safe(e.ID), "\n", " "); utf8.RuneCountInString(e.ID) > maxEventID {
		return wrong(`"id" is longer than %d characters`, maxEventID)
	}
	return e, nil
}

func (r *Registry) readData(given any) (json.RawMessage, error) {
	if given == nil {
		return nil, nil
	}
	items := 0
	if err := measure(given, maxDataDepth, &items); err != nil {
		return nil, err
	}
	data, err := json.Marshal(r.sb.Secrets().BlankAll(given))
	if err != nil {
		return nil, fmt.Errorf("cannot be written as JSON: %w", err)
	}
	if len(data) > maxEventData {
		return nil, fmt.Errorf("takes %d bytes as JSON, and the most is %d", len(data), maxEventData)
	}
	return data, nil
}

// measure refuses a value that goes too deep, as one that contains itself does.
func measure(v any, depth int, items *int) error {
	if *items++; *items > maxDataItems || depth < 0 {
		return errors.New("is too large, or contains itself")
	}
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			if err := measure(item, depth-1, items); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, item := range v {
			if err := measure(item, depth-1, items); err != nil {
				return err
			}
		}
	}
	return nil
}

// unheardNote tells the reader of a tool's result which events nobody took, and is empty
// if there are none.
func unheardNote(c *running) string {
	if len(c.unheard) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Events of this plugin. Nothing came of them, as only igor-server, running it as a source in the user's config, acts on events:\n")
	for _, e := range c.unheard {
		id := ""
		if e.ID != "" {
			id = " (id " + e.ID + ")"
		}
		fmt.Fprintf(&b, "- %q%s\n", CutNotice(strings.Join(strings.Fields(e.Text), " "), maxUnsentText, ""), id)
	}
	if c.moreUnheard > 0 {
		fmt.Fprintf(&b, "- and %d more\n", c.moreUnheard)
	}
	return b.String() + "\n"
}
