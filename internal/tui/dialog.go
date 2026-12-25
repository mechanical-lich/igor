package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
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
	text   string
	answer chan bool
}

// approver carries questions to the user interface.
type approver struct{ questions chan question }

// Approve implements app.Approver.
func (a *approver) Approve(ctx context.Context, text string) (bool, error) {
	q := question{ctx, text, make(chan bool, 1)}
	select {
	case a.questions <- q:
	case <-ctx.Done():
		return false, nil
	}
	select {
	case yes := <-q.answer:
		return yes && ctx.Err() == nil, nil
	case <-ctx.Done():
		return false, nil
	}
}

func (a *approver) next() tea.Msg { return <-a.questions }

func (m *model) ask(q question) {
	if q.ctx.Err() != nil {
		return
	}
	d := &dialog{
		title: "Approve this schedule?", body: q.text, approval: true, ctx: q.ctx,
		yes: func() tea.Cmd { q.answer <- true; return nil },
		no:  func() { q.answer <- false },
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
			case "y", "yes":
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
		prompt := "Type yes and press Enter to approve. Esc refuses: "
		if w-4 < len(prompt)+6 {
			prompt = "yes + Enter approves, Esc refuses: "
		}
		if w-4 < len(prompt)+6 {
			prompt = "Approve? "
		}
		box = append(box, row(prompt+d.typed))
		x, y = 2+len(prompt)+len([]rune(d.typed)), len(box)-1
	} else {
		box = append(box, row("y = yes    n or Esc = no"))
	}
	return append(box, "└"+rule+"┘"), x, y
}
