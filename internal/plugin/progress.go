package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/mechanical-lich/igor/internal/safetext"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

// A plugin can call notify(text) while it runs, to tell the user how a long job is
// going. It says nothing about where that goes: whoever runs plugins decides, and
// sends it with a notification plugin that is loaded apart from this registry.
//
// It is sent there and then, while the script waits. So notify can say whether it
// worked, nothing has to be queued behind the job itself, and the two scripts do not
// run at the same moment.

// NotifyFunc is the function with which a script sends a message.
const NotifyFunc = "notify"

// Progress is a message that a plugin sends while it runs. The text is safe to show
// and has no secrets in it.
type Progress struct {
	Plugin, Text string
	Run          int // tells one call of a plugin from another
	// Pause stops the clock of the plugin's time limit until what it returns is
	// called. It is for while the message is being sent, and no longer.
	Pause func() (resume func())
}

// OnNotify sets what sends the messages. It returns why one was not sent, which the
// script is only told as false.
func (r *Registry) OnNotify(send func(ctx context.Context, p Progress) error) { r.onNotify = send }

// running is the call in progress.
type running struct {
	number int
	tool   *Tool
	pause  func() (resume func())
	unsent []unsent
	more   int // messages not sent beyond those in unsent

	unheard     []Event // that nothing took
	moreUnheard int
}

type unsent struct{ text, why string }

const (
	maxUnsent     = 10 // that are listed
	maxUnsentText = 200
)

func (r *Registry) registerNotify(to sandbox.Registrar) {
	to.RegisterFunc(NotifyFunc, func(args ...any) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("%s expects 1 argument, the text to send, got %d", NotifyFunc, len(args))
		}
		c := r.running
		if c == nil {
			return nil, errors.New("notify can only be used while run is running, not in manifest() or outside the functions")
		}
		blank := r.sb.Secrets().Blank
		text := strings.TrimSpace(blank(safetext.Clean(blank(toText(args[0])))))
		err := r.progress(c, text)
		if err == nil {
			return true, nil
		}
		if len(c.unsent) == maxUnsent {
			c.more++
			return false, nil
		}
		c.unsent = append(c.unsent, unsent{text, blank(err.Error())})
		return false, nil
	})
}

func (r *Registry) progress(c *running, text string) error {
	switch {
	case c.tool.Notifier:
		// It would be sent through this very plugin.
		return errors.New("a notification plugin cannot use notify itself")
	case text == "":
		return errors.New("the text was empty")
	case r.onNotify == nil:
		return errors.New("nothing is sent from here")
	}
	return r.onNotify(r.callCtx, Progress{Plugin: c.tool.Name, Text: text, Run: c.number, Pause: c.pause})
}

// unsentNote tells the reader of a tool's result which messages were not sent, and
// is empty if there are none.
func unsentNote(c *running) string {
	if len(c.unsent) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Messages of this plugin to the user that were NOT sent:\n")
	for _, u := range c.unsent {
		text := strings.Join(strings.Fields(u.text), " ")
		fmt.Fprintf(&b, "- %q: %s\n", CutNotice(text, maxUnsentText, ""), u.why)
	}
	if c.more > 0 {
		fmt.Fprintf(&b, "- and %d more\n", c.more)
	}
	return b.String() + "\n"
}

// MaxNotice is how much of a text is sent in one notification, in characters.
const MaxNotice = 8000

// CutNotice shortens a text to so many characters, and says so in it. full is how to
// see all of it, or empty.
func CutNotice(text string, most int, full string) string {
	size := utf8.RuneCountInString(text)
	if size <= most {
		return text
	}
	if full != "" {
		full = " To see all of it: " + full
	}
	return strings.TrimSpace(string([]rune(text)[:most])) + fmt.Sprintf("\n... (cut off here, after %d of %d characters.%s)", most, size, full)
}
