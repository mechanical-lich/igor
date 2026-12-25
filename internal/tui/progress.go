package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/mechanical-lich/igor/internal/app"
)

// What igor is doing during a turn, and the reply that is being written.

const (
	// quietAfter is how long the model may pause in the middle of a reply before
	// the screen stops saying that it is thinking or answering. Ollama and others
	// send nothing while the model writes a tool call.
	quietAfter = 1500 * time.Millisecond
	// longWait is how long a request may go without any reply before the screen
	// says that the model may be writing code. It may as well be reading the
	// conversation; until something arrives there is no telling which.
	longWait = 5 * time.Second
	// gatherFor is how long pieces of a reply are left to collect before the next
	// are fetched, so that the screen is not drawn again for each word.
	gatherFor = 50 * time.Millisecond
)

type doing int

const (
	waiting doing = iota // for the first sign of a reply
	thinking
	answering
	preparing // a tool call that the server sends as it is written
	running   // a tool
)

// progress is how far the turn has come.
type progress struct {
	step   int
	doing  doing
	action string    // for preparing and running, what the tool call does
	heard  time.Time // when the last piece of the reply came or, before the first, when the wait for it began

	// The entries in the transcript that this reply is being added to. They are
	// nil until there is something to show.
	thought, draft *item
}

// describe says what is going on, at length and in few words.
func (p *progress) describe(now time.Time) (long, short string) {
	switch p.doing {
	case thinking, answering:
		if now.Sub(p.heard) >= quietAfter {
			return "preparing the next action (probably writing code)", "probably writing code"
		}
		if p.doing == thinking {
			return "thinking", "thinking"
		}
		return "answering", "answering"
	case preparing:
		return "preparing the next action: " + p.action, "preparing: " + p.action
	case running:
		return p.action, p.action
	}
	if now.Sub(p.heard) >= longWait {
		return "waiting for the model (it may be writing code)", "waiting (may be writing code)"
	}
	return "waiting for the model", "waiting for the model"
}

// uncapitalised makes the name of a step fit inside a sentence.
func uncapitalised(s string) string {
	first, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToLower(first)) + s[size:]
}

// capitalised makes a phrase into a line of its own.
func capitalised(s string) string {
	first, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(first)) + s[size:]
}

// turnRule is the text on the line above the input box during a turn, at most w
// cells wide. below, about lines further down, is kept whatever else has to go.
func (m *model) turnRule(w int, now time.Time, below string) string {
	if m.stopping {
		return strings.TrimSpace("Stopping… " + below)
	}
	passed := now.Sub(m.turnBegan)
	before := string(`|/-\`[int(passed/(250*time.Millisecond))%4]) + " "
	if m.progress.step > 0 {
		before += fmt.Sprintf("step %d, ", m.progress.step)
	}
	after := ", " + passed.Truncate(time.Second).String() + "."
	if below != "" {
		below = " " + below
	}
	const stop = " Esc stops it."
	long, short := m.progress.describe(now)
	for _, rule := range []string{
		before + long + after + stop + below,
		before + short + after + stop + below,
		before + short + after + below,
	} {
		if ansi.StringWidth(rule) <= w {
			return rule
		}
	}
	room := max(1, w-ansi.StringWidth(before+after+below))
	return before + ansi.Truncate(short, room, "…") + after + below
}

// addThinking and addDraft put what the model wrote on the screen. White space
// alone is not worth an entry; models often start with some.
func (m *model) addThinking(text string) {
	m.progress.doing, m.progress.heard = thinking, time.Now()
	m.grow(&m.progress.thought, itemThinking, text)
}

func (m *model) addDraft(text string) {
	if m.grow(&m.progress.draft, itemAnswer, text) {
		m.progress.doing = answering
	}
	m.progress.heard = time.Now()
}

func (m *model) grow(to **item, kind itemKind, text string) bool {
	if *to == nil {
		if strings.TrimSpace(text) == "" {
			return false
		}
		*to = &item{kind: kind}
		m.items = append(m.items, *to)
	}
	(*to).set(kind, (*to).text+text)
	return true
}

// settle replaces the draft with the text as it turned out, which may be all
// there ever was of it.
func (m *model) settle(kind itemKind, text string) {
	if m.progress.draft == nil {
		m.say(kind, text)
	} else {
		m.progress.draft.set(kind, text)
	}
	m.progress.draft = nil
}

// discardReply takes a reply that came to nothing off the screen.
func (m *model) discardReply() {
	thought, draft := m.progress.thought, m.progress.draft
	m.items = slices.DeleteFunc(m.items, func(it *item) bool { return it == thought || it == draft })
	m.progress.thought, m.progress.draft = nil, nil
}

// followSlowly is follow after a pause in which more can collect.
func followSlowly(turn *app.Turn) tea.Cmd {
	next := follow(turn)
	return tea.Tick(gatherFor, func(time.Time) tea.Msg { return next() })
}

func (m *model) toggleThinking() {
	m.showThinking = !m.showThinking
	if m.showThinking {
		m.tell("Showing the model's thinking, where there is any. Ctrl-R hides it.")
	} else {
		m.tell("The model's thinking is hidden.")
	}
	m.showStep()
}
