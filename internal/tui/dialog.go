package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/mechanical-lich/igor/internal/app"
)

// dialog is a question that has to be answered before anything else.
type dialog struct {
	title, body string
	yes         func() tea.Cmd
	no          func() // may be nil

	// An approval lets something run unattended, so it takes the word "yes" and
	// Enter. A dialog that asks for one key could be answered by accident: it
	// opens by itself, perhaps while the user is typing.
	approval bool
	kind     app.QuestionKind
	restore  func()   // for an approval that has this third answer, else nil
	prompts  []string // what to ask for, the longest first
	typed    string
	ctx      context.Context // for an approval: whether the answer is still wanted

	top int
	// read is set once the end of the body has been on the screen.
	read bool
	hint string
}

// question is an approval on its way from the goroutine that needs it.
type question struct {
	ctx    context.Context
	title  string
	q      app.Question
	plain  bool // yes or no is all there is
	answer chan app.Decision
}

// approver carries questions to the user interface.
type approver struct{ questions chan question }

// Approve implements app.Approver.
func (a *approver) Approve(ctx context.Context, text string) (bool, error) {
	q := question{ctx: ctx, title: "Approve this schedule?", q: app.Question{Text: text}, plain: true}
	return a.put(q) == app.Approve, nil
}

// Ask implements app.Approver.
func (a *approver) Ask(ctx context.Context, q app.Question) (app.Decision, error) {
	title := "Approve the new version?"
	switch q.Kind {
	case app.AskBroken:
		title = "Put the approved version back?"
	case app.AskOverwrite:
		title = "Overwrite these files?"
	}
	return a.put(question{ctx: ctx, title: title, q: q}), nil
}

func (a *approver) put(q question) app.Decision {
	q.answer = make(chan app.Decision, 1)
	select {
	case a.questions <- q:
	case <-q.ctx.Done():
		return app.Refuse
	}
	select {
	case answer := <-q.answer:
		if q.ctx.Err() == nil {
			return answer
		}
	case <-q.ctx.Done():
	}
	return app.Refuse
}

func (a *approver) next() tea.Msg { return <-a.questions }

func (m *model) ask(q question) {
	if q.ctx.Err() != nil {
		return
	}
	d := &dialog{
		title: q.title, body: q.q.Text, approval: true, kind: q.q.Kind, ctx: q.ctx,
		yes:     func() tea.Cmd { q.answer <- app.Approve; return nil },
		no:      func() { q.answer <- app.Refuse },
		prompts: []string{"Type yes and press Enter to approve. Esc refuses: ", "yes + Enter approves, Esc refuses: ", "Approve? "},
	}
	restore := func() { q.answer <- app.Restore }
	switch {
	case q.plain:
	case d.kind == app.AskChanged:
		d.restore = restore
		d.prompts = []string{"yes approves, restore puts the old one back, Esc leaves it: ", "yes, restore or Esc: ", "Answer: "}
	case d.kind == app.AskBroken:
		d.yes, d.restore = nil, restore
		d.prompts = []string{"Type restore and press Enter to do so. Esc leaves it: ", "restore + Enter, or Esc: ", "Answer: "}
	case d.kind == app.AskOverwrite:
		d.prompts = []string{"Type yes and press Enter to overwrite. Esc changes nothing: ", "yes + Enter overwrites, Esc does not: ", "Overwrite? "}
	}
	// One at a time. The user may be in the middle of answering another.
	m.waiting = append(m.waiting, d)
	m.nextDialog()
}

// nextDialog drops approvals nobody is waiting for any more, and shows the next
// one if there is no dialog open.
func (m *model) nextDialog() {
	if d := m.dialog; d != nil && d.ctx != nil && d.ctx.Err() != nil {
		m.dialog = nil
	}
	for m.dialog == nil && len(m.waiting) > 0 {
		d := m.waiting[0]
		m.waiting = m.waiting[1:]
		if d.ctx.Err() == nil {
			m.dialog, m.help = d, false
		}
	}
}

func (m *model) closeDialog(yes bool) tea.Cmd {
	d := m.dialog
	m.dialog = nil
	var cmd tea.Cmd
	if yes {
		cmd = d.yes()
	} else if d.no != nil {
		d.no()
	}
	m.nextDialog()
	return cmd
}

func (m *model) dialogKey(msg tea.KeyPressMsg) tea.Cmd {
	d := m.dialog
	key := msg.String()
	switch key {
	case "ctrl+c":
		if d.approval && m.turn != nil {
			m.stopTurn()
		}
		return m.closeDialog(false)
	case "esc":
		return m.closeDialog(false)
	}
	if m.tooSmall() {
		return nil // the question cannot be seen
	}
	lines, visible := m.dialogBody()
	last := max(0, len(lines)-visible)
	d.top = min(d.top, last)
	d.read = d.read || d.top == last
	d.hint = ""
	switch key {
	case "up":
		d.top = max(0, d.top-1)
	case "down":
		d.top = min(last, d.top+1)
	case "pgup":
		d.top = max(0, d.top-visible)
	case "pgdown":
		d.top = min(last, d.top+visible)
	default:
		if !d.approval {
			switch key {
			case "y", "Y":
				return m.closeDialog(true)
			case "n", "N":
				return m.closeDialog(false)
			}
			return nil
		}
		switch {
		case key == "backspace":
			if r := []rune(d.typed); len(r) > 0 {
				d.typed = string(r[:len(r)-1])
			}
		case key == "enter":
			switch strings.ToLower(strings.TrimSpace(d.typed)) {
			case "restore":
				// Need not be read first: it is for somebody who does not want
				// the change, whatever it is, and there is a question to follow.
				if d.restore == nil {
					break
				}
				m.dialog = nil
				d.restore()
				m.nextDialog()
				return nil
			case "y", "yes":
				if d.yes == nil {
					d.hint, d.typed = "This version cannot be approved.", ""
					return nil
				}
				if !d.read {
					d.hint = "There is more to read first. Page Down shows it."
					return nil
				}
				return m.closeDialog(true)
			}
			return m.closeDialog(false)
		case len(d.typed) < 20:
			d.typed += oneLineKeepingSpace(msg.Text)
		}
	}
	d.read = d.read || d.top == last
	return nil
}

func oneLineKeepingSpace(s string) string { return strings.ReplaceAll(clean(s), "\n", " ") }

func (m *model) dialogWidth() int { return min(76, m.mainWidth()-4) }

// dialogBody returns the lines of the question and how many fit.
func (m *model) dialogBody() (lines []string, visible int) {
	return wrapIndented(clean(m.dialog.body), m.dialogWidth()-4), max(1, m.bodyHeight()-7)
}

// drawDialog returns the box and where the cursor goes in it.
func (m *model) drawDialog() (box []string, x, y int) {
	d := m.dialog
	w := m.dialogWidth()
	lines, visible := m.dialogBody()
	top := min(d.top, max(0, len(lines)-visible))
	end := min(len(lines), top+visible)

	row := func(s string) string { return "│ " + fit(s, w-4) + " │" }
	rule := strings.Repeat("─", w-2)
	box = append(box, "┌"+rule+"┐", row(bold.Render(d.title)), row(""))
	for _, line := range lines[top:end] {
		box = append(box, row(line))
	}
	more := ""
	if end < len(lines) {
		more = warning.Render(plural(len(lines)-end, "more line", "more lines") + " below. Page Down shows them.")
	} else if top > 0 {
		more = faint.Render("Page Up goes back.")
	}
	if d.hint != "" {
		more = warning.Render(d.hint)
	}
	box = append(box, row(more))
	x = -1
	if d.approval {
		prompt := d.prompts[0]
		for _, shorter := range d.prompts[1:] {
			if w-4 < len(prompt)+8 { // room for the longest answer
				prompt = shorter
			}
		}
		box = append(box, row(prompt+d.typed))
		x, y = 2+len(prompt)+len([]rune(d.typed)), len(box)-1
	} else {
		box = append(box, row("y = yes    n or Esc = no"))
	}
	return append(box, "└"+rule+"┘"), x, y
}
