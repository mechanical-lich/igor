package tui

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/mechanical-lich/igor/internal/app"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// list remembers a place in a view that is a list. The entry is remembered by
// id, because the list is read again every second and entries come and go.
type list struct {
	id    string
	index int // where it was, for when it has gone
	top   int // first row on the screen
}

// row is one entry in a list.
type row struct {
	id    string
	lines []string // plain clean text; the first is the main one
	above []string // headings that come before it
}

// newChatRow is the id of the entry in the Chats view that starts a new one. No
// saved chat can have it.
const newChatRow = "new"

// rows returns the entries of the view on the screen, laid out for width w.
func (m *model) rows(w int) []row {
	var rows []row
	o := &m.overview
	switch m.view {
	case viewChats:
		words := strings.Fields(strings.ToLower(m.filter.Value()))
		if len(words) == 0 { // looking for a chat, Enter should open what was found
			rows = append(rows, row{id: newChatRow, lines: []string{"+ New chat"}})
		}
	chats:
		for _, c := range o.Chats {
			title := oneLine(c.Title)
			for _, word := range words {
				if !strings.Contains(strings.ToLower(title)+" "+c.ID, word) {
					continue chats
				}
			}
			if c.ID == m.session.ID() {
				title = "(open) " + title
			}
			facts := fmt.Sprintf("  %s  %s", rjust(plural(c.Turns, "turn", "turns"), 9), c.Updated.Local().Format("2006-01-02 15:04"))
			rows = append(rows, row{id: c.ID, lines: []string{fit(title, max(8, w-len(facts))) + facts}})
		}
	case viewTasks:
		for i, th := range o.Threads {
			r := row{id: th.Main.ID, lines: []string{fmt.Sprintf("%-9s  %s", "thread", oneLine(th.Main.Name()))}}
			r.lines = append(r.lines, indent(wrap(th.How+threadConnected(th)+" · "+th.Counts+threadRestarts(th), w-11), strings.Repeat(" ", 11), strings.Repeat(" ", 11))...)
			if i == len(o.Threads)-1 && len(o.Tasks) > 0 {
				r.lines = append(r.lines, "")
			}
			rows = append(rows, r)
		}
		for _, t := range o.Tasks {
			status := string(t.Status)
			if t.CancelRequested && t.Status == tasks.Running {
				status = "stopping"
			}
			if t.AtSummary() && t.Status == tasks.Queued {
				status = "to sum up"
			} else if t.HeldBack() {
				status = "held back"
			} else if t.Waiting() {
				rows = append(rows, row{id: t.ID, lines: []string{fmt.Sprintf("%-9s  %s  %s", "waits for", m.app.ShowTime(t.NotBefore), oneLine(t.Name()))}})
				continue
			}
			rows = append(rows, row{id: t.ID, lines: []string{fmt.Sprintf("%-9s  %s  %s", status, m.app.ShowTime(t.Created), oneLine(t.Name()))}})
		}
	case viewSchedules:
		for _, s := range o.Schedules {
			runs := plural(s.Runs, "run", "runs") + ", " + strconv.Itoa(s.FailedRuns) + " failed"
			if s.LastStatus != "" {
				runs += ", last " + string(s.LastStatus)
			}
			next := "next " + s.Next
			if s.Paused {
				next = "PAUSED"
			}
			does := ""
			if s.UsesModel() {
				does = " · " + asks(&s.Work)
			}
			lines := []string{oneLine(s.Name())}
			lines = append(lines, wrap(s.InWords()+does+" · "+next+" · "+runs, w-2)...)
			if s.Paused {
				reason := oneLine(s.PausedReason)
				if reason == "" {
					reason = "no reason was recorded"
				}
				lines = append(lines, wrap("Paused: "+reason, w-2)...)
				if len(s.Changes) > 0 {
					lines = append(lines, wrap("Enter shows what is different. r lets you approve it, or put the old version back.", w-2)...)
				}
			}
			for _, a := range s.AllAccepted() {
				if a.Was != nil {
					lines = append(lines, wrap("Its model profile was changed, and that was accepted automatically on "+m.app.ShowTime(a.At)+". Enter shows how. r lets you approve it yourself, and p choose another.", w-2)...)
				} else {
					lines = append(lines, wrap("Its plugin was changed, and accepted automatically on "+m.app.ShowTime(a.At)+". Enter shows what is different. r lets you approve it yourself, or put the old version back.", w-2)...)
				}
			}
			rows = append(rows, row{id: s.ID, lines: append(lines, "")})
		}
		// One-offs too: somebody who asked for something at nine will look here.
		for _, t := range m.oneOffs() {
			lines := []string{oneLine(t.Name())}
			does := ""
			if t.UsesModel() {
				does = " · " + asks(&t.Work)
			}
			lines = append(lines, wrap(m.app.DueText(t)+does, w-2)...)
			rows = append(rows, row{id: t.ID, lines: append(lines, "")})
		}
	case viewInbox:
		if o.Inbox == nil {
			break
		}
		for i, e := range o.Inbox.Entries {
			r := row{id: e.ID, lines: wrapIndented(clean(e.Text), w)}
			if i == 0 || e.Heading != o.Inbox.Entries[i-1].Heading {
				if i > 0 {
					r.above = append(r.above, "")
				}
				r.above = append(r.above, wrap(e.Heading, w)...)
			}
			rows = append(rows, r)
		}
	case viewNotes:
		for i, note := range o.Notes {
			// The number keeps two identical notes apart.
			rows = append(rows, row{id: fmt.Sprintf("%d %s", i, note), lines: wrap(clean(note), w)})
		}
	}
	return rows
}

func threadConnected(th app.Thread) string {
	if th.Connected == "" {
		return ""
	}
	return " · " + th.Connected
}

func threadRestarts(th app.Thread) string {
	if n := th.State.Restarts; n > 0 {
		return " · " + plural(n, "restart", "restarts")
	}
	return ""
}

// asks says which model a prompt goes to.
func asks(w *tasks.Work) string {
	does := "asks the model"
	if w.Summarized() {
		does = "the model summarizes"
	}
	if w.InRole != "" {
		does += " in the role " + oneLine(w.InRole)
	}
	if w.Profile == nil {
		return does
	}
	return does + ", profile " + oneLine(w.Profile.Profile)
}

// oneOffs returns the tasks waiting for their moment, the first to be set first.
func (m *model) oneOffs() []*tasks.Task {
	var waiting []*tasks.Task
	for _, t := range slices.Backward(m.overview.Tasks) {
		if t.Waiting() {
			waiting = append(waiting, t)
		}
	}
	return waiting
}

// latestOutput is the start of what a schedule's latest run produced, to go
// below its entry while that is chosen.
func (m *model) latestOutput(id string, w int) []string {
	for _, s := range m.overview.Schedules {
		if s.ID != id || s.LastOutput == nil {
			continue
		}
		lines, more := s.LastOutput.Excerpt()
		if len(lines) == 0 {
			return nil
		}
		if more {
			lines = append(lines, "(there is more; Enter shows it)")
		}
		return append([]string{"Latest output, " + m.app.ShowTime(s.LastOutput.At) + ":"}, wrapIndented("  "+strings.Join(lines, "\n  "), w)...)
	}
	return nil
}

func rjust(s string, w int) string { return strings.Repeat(" ", max(0, w-len(s))) + s }

// selected returns the chosen entry's place, or -1 if the list is empty.
func (l *list) selected(rows []row) int {
	if len(rows) == 0 {
		return -1
	}
	for i, r := range rows {
		if r.id == l.id {
			l.index = i
			return i
		}
	}
	l.index = min(max(0, l.index), len(rows)-1)
	l.id = rows[l.index].id
	return l.index
}

func (m *model) listWidth() int { return m.mainWidth() - 2 }

func (m *model) listKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if m.detailID != "" {
		return m.detailKey(key)
	}
	l := &m.lists[m.view]
	rows := m.rows(m.listWidth())
	at := l.selected(rows)
	move := func(to int) {
		if len(rows) > 0 {
			l.index = min(max(0, to), len(rows)-1)
			l.id = rows[l.index].id
		}
	}
	switch key {
	case "up":
		move(at - 1)
		return nil
	case "down":
		move(at + 1)
		return nil
	case "pgup":
		move(at - 10)
		return nil
	case "pgdown":
		move(at + 10)
		return nil
	case "esc":
		if m.view == viewChats && m.filter.Value() != "" {
			m.filter.Reset()
			return nil
		}
		return m.goTo(viewChat)
	}

	if m.view == viewChats {
		switch {
		case key == "enter" && at >= 0 && rows[at].id == newChatRow:
			return m.newChat()
		case key == "enter" && at >= 0:
			return m.openChat(rows[at].id)
		case (key == "ctrl+x" || key == "delete") && at >= 0:
			for _, c := range m.overview.Chats {
				if c.ID == rows[at].id {
					m.deleteChat(c.ID, c.Title)
				}
			}
			return nil
		}
		var cmd tea.Cmd
		m.filter, cmd = m.filter.Update(msg)
		return cmd
	}
	if at < 0 {
		return nil
	}
	id := rows[at].id
	if m.view == viewInbox {
		entry := m.overview.Inbox.Entries[at]
		if id = entry.About; key == "enter" && entry.Approve != "" {
			return m.approveSecrets(entry.Approve)
		}
		if id == "" {
			return nil // all there is to know is in the entry
		}
	}
	switch key {
	case "enter":
		if m.view != viewNotes {
			m.detailID, m.detailTop = id, 0
			m.readDetail()
		}
	case "x", "ctrl+x", "delete":
		switch m.view {
		case viewNotes:
			m.deleteNote(m.overview.Notes[at])
		case viewInbox: // there is nothing to delete; it only tells
		default:
			m.cancel(id)
		}
	case "p":
		if m.view == viewTasks || m.view == viewSchedules {
			m.chooseTaskProfile(id)
		}
	case "r":
		if isSchedule(id) {
			return m.resume(id)
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// One task or schedule
// -----------------------------------------------------------------------------

// isSchedule tells the id of a schedule from any other.
func isSchedule(id string) bool { return strings.HasPrefix(id, "s-") }

func (m *model) readDetail() {
	text, err := m.app.TaskDetails(m.detailID)
	if err != nil {
		text = "This cannot be shown: " + err.Error()
	}
	m.detail = text
}

func (m *model) detailKey(key string) tea.Cmd {
	switch key {
	case "esc", "enter":
		m.detailID = ""
	case "x", "ctrl+x", "delete":
		m.cancel(m.detailID)
	case "r":
		if isSchedule(m.detailID) {
			return m.resume(m.detailID)
		}
	case "p":
		m.chooseTaskProfile(m.detailID)
	default:
		m.detailTop = m.page(key, m.detailTop, len(wrapIndented(clean(m.detail), m.mainWidth())))
	}
	return nil
}

// page moves through a text of the given length and returns its new first line.
func (m *model) page(key string, top, length int) int {
	height := m.pagerHeight()
	switch key {
	case "up", "k":
		top--
	case "down", "j":
		top++
	case "pgup":
		top -= height - 1
	case "pgdown", "space":
		top += height - 1
	case "home":
		top = 0
	case "end":
		top = length
	}
	return max(0, min(top, length-height))
}

func (m *model) pagerHeight() int { return max(1, m.bodyHeight()-2) }

// cancel asks before cancelling a task or removing a schedule.
func (m *model) cancel(id string) {
	for _, th := range m.overview.Threads {
		if slices.ContainsFunc(th.Records(), func(sch *tasks.Schedule) bool { return sch.ID == id }) {
			m.stopThread(th.Name)
			return
		}
	}
	d := &dialog{yes: func() tea.Cmd {
		said, err := m.app.Cancel(id)
		if err != nil {
			m.complain(err)
		} else {
			m.tell(said)
		}
		if isSchedule(id) && err == nil {
			m.detailID = "" // it is gone
		}
		return m.refresh(false)
	}}
	for _, s := range m.overview.Schedules {
		if s.ID == id {
			d.title = "Remove this schedule?"
			d.body = oneLine(s.Name()) + "\n\nIt will not run again. This cannot be undone; to pause and resume a job, leave it here. A run that has already started will finish."
			m.dialog = d
			return
		}
	}
	for _, t := range m.overview.Tasks {
		if t.ID == id {
			if t.Status.Finished() {
				m.tell("That task has already finished.")
				return
			}
			d.title = "Cancel this task?"
			d.body = oneLine(t.Name())
			if t.Status == tasks.Running {
				d.body += "\n\nIt is running, and may have done part of its work already."
			}
			m.dialog = d
			return
		}
	}
}

// stopThread asks before stopping a thread, which is not deleted: only the config does
// that.
func (m *model) stopThread(name string) {
	m.dialog = &dialog{
		title: "Stop this thread?",
		body:  name + "\n\nIt reports no more events until you start it again, with r. That stays so when igor-server starts again.",
		yes: func() tea.Cmd {
			said, err := m.app.StopThread(name)
			if err != nil {
				m.complain(err)
			} else {
				m.tell(said)
			}
			return m.refresh(false)
		},
	}
}

// resume sets a paused schedule going. It runs apart from the loop, because it
// may have to ask the user something first.
func (m *model) resume(id string) tea.Cmd {
	m.tell("Resuming…")
	a, ctx := m.app, m.ctx
	return func() tea.Msg {
		said, err := a.ResumeSchedule(ctx, id)
		return doneMsg{said, err}
	}
}

// approveSecrets has the user decide about a plugin that uses a secret.
func (m *model) approveSecrets(plugin string) tea.Cmd {
	m.tell("Reading the plugin…")
	a, ctx := m.app, m.ctx
	return func() tea.Msg {
		said, err := a.ApproveSecrets(ctx, plugin)
		if errors.Is(err, app.ErrDeclined) {
			said, err = "Not approved, so the plugin "+oneLine(plugin)+" does not run.", nil
		}
		return doneMsg{said, err}
	}
}

func (m *model) deleteNote(note string) {
	m.dialog = &dialog{
		title: "Delete this note?",
		body:  clean(note) + "\n\nigor will not be told this in new chats. The chat that is open now has already read it.",
		yes: func() tea.Cmd {
			if err := m.app.DeleteNote(note); err != nil {
				m.complain(err)
			} else {
				m.tell("Deleted the note.")
			}
			return m.refresh(false)
		},
	}
}

// noNews is what the Inbox view says when it is empty.
func (m *model) noNews() string {
	if when, ever := m.app.EverTold(); ever {
		return "Nothing new since " + when + "."
	}
	return "Nothing has happened yet."
}

// -----------------------------------------------------------------------------
// Drawing
// -----------------------------------------------------------------------------

// View implements tea.Model.
func (m *model) View() tea.View {
	lines, cursor := m.draw()
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	v.Cursor = cursor
	return v
}

// draw returns exactly as many lines as the screen has, each exactly as wide.
func (m *model) draw() ([]string, *tea.Cursor) {
	if m.width <= 0 || m.height <= 0 {
		return nil, nil
	}
	if m.tooSmall() {
		lines := []string{"igor needs a larger window:", fmt.Sprintf("%d columns by %d rows", minWidth, minHeight)}
		if m.dialog != nil {
			lines = append(lines, "It has a question for you.")
		}
		return m.screen(lines, m.height), nil
	}

	w := m.mainWidth()
	var body []string
	var cursor *tea.Cursor
	switch {
	case m.dialog != nil:
		box, x, y := m.drawDialog()
		left, above := (w-m.dialogWidth())/2, max(0, (m.bodyHeight()-len(box))/2)
		for range above {
			body = append(body, "")
		}
		body = append(body, indent(box, strings.Repeat(" ", left), strings.Repeat(" ", left))...)
		if x >= 0 {
			cursor = tea.NewCursor(left+x, above+y)
		}
	case m.help:
		body = pageOf(m.drawHelp(w), m.helpTop, m.bodyHeight())
	case m.view == viewChat:
		body, cursor = m.drawChat(w)
	case m.detailID != "":
		body = append(m.heading(viewNames[m.view], m.detailID), pageOf(wrapIndented(clean(m.detail), w), m.detailTop, m.pagerHeight())...)
	default:
		body, cursor = m.drawList(w)
	}

	if m.hasSidebar() {
		side := m.drawSidebar()
		for i := range m.bodyHeight() {
			left, right := "", ""
			if i < len(side) {
				left = side[i]
			}
			if i < len(body) {
				right = body[i]
			}
			line := fit(left, sidebarWidth) + faint.Render("│") + " " + fit(right, w)
			if i < len(body) {
				body[i] = line
			} else {
				body = append(body, line)
			}
		}
		if cursor != nil {
			cursor.X += sidebarWidth + 2
		}
	}
	return append(m.screen(body, m.bodyHeight()), fit(m.hints(), m.width), fit(m.status(), m.width)), cursor
}

// screen makes lines exactly the given height and the width of the window.
func (m *model) screen(lines []string, height int) []string {
	out := make([]string, height)
	for i := range out {
		if i < len(lines) {
			out[i] = lines[i]
		}
		out[i] = fit(out[i], m.width)
	}
	return out
}

func pageOf(lines []string, top, height int) []string {
	top = max(0, min(top, len(lines)-height))
	return append([]string(nil), lines[top:min(len(lines), top+height)]...)
}

// heading is the two lines above everything but the chat.
func (m *model) heading(name, rest string) []string {
	return []string{bold.Render(name) + "  " + faint.Render(rest), ""}
}

func (m *model) count(v view) string {
	o := &m.overview
	switch v {
	case viewChats:
		return strconv.Itoa(len(o.Chats))
	case viewTasks:
		unfinished := 0
		for _, t := range o.Tasks {
			if !t.Status.Finished() {
				unfinished++
			}
		}
		if unfinished > 0 {
			return fmt.Sprintf("%d of %d", unfinished, len(o.Tasks)+len(o.Threads))
		}
		return strconv.Itoa(len(o.Tasks) + len(o.Threads))
	case viewSchedules:
		return strconv.Itoa(len(o.Schedules) + len(m.oneOffs()))
	case viewInbox:
		if o.Unseen > 0 {
			return strconv.Itoa(o.Unseen) + " new"
		}
		return "0"
	case viewNotes:
		return strconv.Itoa(len(o.Notes))
	}
	if m.turn != nil {
		return "busy"
	}
	return ""
}

func (m *model) drawSidebar() []string {
	lines := []string{bold.Render(" igor"), ""}
	for v := range viewCount {
		count := m.count(v)
		line := fit("  "+viewNames[v], sidebarWidth-1-len(count)) + count
		if v == m.view {
			line = chosen.Render(">" + line[1:])
		} else if v == viewInbox && m.overview.Unseen > 0 {
			line = warning.Render(line)
		}
		lines = append(lines, line)
	}
	return lines
}

func (m *model) drawChat(w int) ([]string, *tea.Cursor) {
	lines, _, _ := m.layOutTranscript(w)
	height := m.transcriptHeight()
	last := max(0, len(lines)-height)
	top := last
	if !m.following {
		top = min(m.top, last)
	}
	body := []string{bold.Render("Chat") + "  " + faint.Render(m.title)}
	shown := lines[top:min(len(lines), top+height)]
	body = append(body, shown...)
	for range height - len(shown) {
		body = append(body, "")
	}

	// The line between the transcript and the input box says what is going on.
	rule := ""
	if below := len(lines) - top - len(shown); below > 0 {
		rule = plural(below, "more line", "more lines") + " below."
	}
	if m.turn != nil {
		rule = m.turnRule(w-len("-- ")-1, time.Now(), rule)
	}
	if rule != "" {
		rule = "── " + rule + " "
	}
	rule += strings.Repeat("─", max(0, w-ansi.StringWidth(rule)))
	body = append(body, faint.Render(rule))

	for i, line := range strings.Split(m.input.View(), "\n") {
		prompt := "  "
		if i == 0 {
			prompt = "> "
		}
		body = append(body, prompt+line)
	}
	cursor := m.input.Cursor()
	if m.browsing {
		cursor = nil
	}
	if cursor != nil {
		cursor.X += 2
		cursor.Y += 2 + height
	}
	return body, cursor
}

func (m *model) drawList(w int) ([]string, *tea.Cursor) {
	empty := [viewCount]string{
		viewChats:     "No chat matches. Esc shows them all again.",
		viewTasks:     "There are no background tasks. Ask igor in a chat to do something in the background.",
		viewSchedules: "Nothing is scheduled. Ask igor in a chat to do something later, at a time of day, or every so often.",
		viewInbox:     m.noNews(),
		viewNotes:     "There are no notes. Ask igor in a chat to remember something.",
	}[m.view]
	body := m.heading(viewNames[m.view], "")
	var cursor *tea.Cursor
	switch {
	case m.view == viewChats:
		const label = "Find: "
		body[0] = bold.Render("Chats") + "  " + label + m.filter.View()
		if cursor = m.filter.Cursor(); cursor != nil {
			cursor.X += len("Chats  " + label)
		}
	case !m.overview.ServerRunning && m.overview.ServerState != "" && m.view != viewNotes:
		body = append(body[:1], append(styleAll(wrap(m.overview.ServerState, w), warning), "")...)
	}

	rows := m.rows(m.listWidth())
	l := &m.lists[m.view]
	at := l.selected(rows)
	if at < 0 {
		if m.latest == 0 {
			empty = "Reading…"
		}
		return append(body, wrap(empty, w)...), cursor
	}
	if m.view == viewSchedules {
		if lines := m.latestOutput(rows[at].id, m.listWidth()-2); len(lines) > 0 {
			rows[at].lines = append(rows[at].lines[:len(rows[at].lines)-1], append(lines, "")...)
		}
	}
	height := max(1, m.bodyHeight()-len(body))
	// Scroll by whole entries, just far enough to show all of the chosen one.
	l.top = min(l.top, at)
	for used := 0; ; l.top++ {
		used = 0
		for _, r := range rows[l.top : at+1] {
			used += len(r.above) + len(r.lines)
		}
		if used <= height || l.top == at {
			break
		}
	}
	for i := l.top; i < len(rows) && height > 0; i++ {
		for _, line := range rows[i].above {
			if height > 1 || i != at { // the chosen entry matters more
				body = append(body, bold.Render(line))
				if height--; height == 0 {
					break
				}
			}
		}
		for k, line := range rows[i].lines {
			if height == 0 {
				break
			}
			height--
			switch {
			case i == at && k == 0:
				line = chosen.Render("> " + line)
			case k > 0 && m.view == viewSchedules:
				line = "    " + faint.Render(line)
			default:
				line = "  " + line
			}
			body = append(body, line)
		}
	}
	return body, cursor
}

// hints is the line that says what the last action did or which keys work here.
func (m *model) hints() string {
	if m.notice != "" {
		style := warning
		if m.noticeBad {
			style = bad
		}
		return style.Render(" " + oneLine(m.notice))
	}
	hint := ""
	switch {
	case m.dialog != nil:
		hint = "Answer the question to go on"
	case m.help:
		hint = "Up/Down scroll  Any other key closes this"
	case m.view == viewChat && m.browsing:
		hint = "Up/Down choose a step  Enter opens it  a opens all  Esc back to typing"
	case m.view == viewChat:
		hint = "Enter sends  Ctrl-N new chat  Ctrl-J new line  Ctrl-O steps  Tab views  F1 keys"
		if len(m.session.Config().Profiles) > 0 {
			hint = "Enter sends  Ctrl-N new chat  Ctrl-P model  Ctrl-O steps  Tab views  F1 keys"
		}
		if len(m.app.Roles()) > 1 {
			hint = "Enter sends  Ctrl-N new chat  Ctrl-G role  Ctrl-P model  Tab views  F1 keys"
		}
	case m.view == viewChats:
		hint = "Type to find  Enter opens  Ctrl-N new chat  Ctrl-X deletes  F1 keys"
	case isSchedule(m.detailID):
		hint = "Up/Down scroll  r resumes  p model  x removes  Esc back  F1 keys"
	case m.detailID != "":
		hint = "Up/Down scroll  Esc back  Tab views  F1 keys"
	case m.view == viewInbox:
		hint = "Enter shows all of it  Tab views  F1 keys"
	case m.view == viewTasks && len(m.overview.Threads) > 0:
		hint = "Enter shows it  r starts a thread  x cancels or stops  Tab views  F1 keys"
	case m.view == viewTasks:
		hint = "Enter shows it  p model  x cancels  Tab views  F1 keys"
	case m.view == viewSchedules:
		hint = "Enter shows it  r resumes  p model  x removes  Tab views  F1 keys"
	case m.view == viewNotes:
		hint = "x deletes  Tab views  F1 keys"
	}
	if !m.hasSidebar() && m.overview.Unseen > 0 {
		hint = "Inbox: " + m.count(viewInbox) + "  " + hint
	}
	return faint.Render(" " + hint)
}

// status is the bottom line: the model, how full its memory is, and whether
// igor-server is there.
func (m *model) status() string {
	cfg := m.session.Config()
	used, window := m.session.ContextUse(), cfg.Model.ContextTokens
	context := fmt.Sprintf("context about %s", thousands(used))
	if window > 0 {
		context = fmt.Sprintf("context about %d%% of %s", used*100/window, thousands(window))
	}
	state := "igor-server running"
	if !m.overview.ServerRunning {
		state = "igor-server not running"
	}
	if m.latest == 0 {
		state = ""
	}
	using := oneLine(cfg.Model.Name)
	if cfg.Profile != "" {
		using = cfg.Profile + ": " + using
	}
	if role := m.session.Role(); role != config.DefaultRole {
		using = oneLine(role) + ", " + using
	}
	name := ansi.Truncate(using, max(8, m.width-len(context)-len(state)-8), "…")
	return " " + name + " | " + context + " | " + state
}

func thousands(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	return fmt.Sprintf("%.1fk", float64(n)/1000)
}

func (m *model) drawHelp(w int) []string {
	keys := []struct{ key, does string }{
		{"", "Everywhere"},
		{"Tab, Shift-Tab", "next or previous view"},
		{"Esc", "back; in the chat, stop igor"},
		{"Ctrl-N", "new chat"},
		{"Ctrl-P", "change this chat's model profile"},
		{"Ctrl-G", "change this chat's role"},
		{"Ctrl-C", "stop igor; twice when idle, quit"},
		{"Ctrl-D", "quit, if nothing is typed"},
		{"", "Chat"},
		{"Enter", "send"},
		{"Ctrl-J", "new line (or Alt-Enter)"},
		{"Up, Down", "earlier and later messages"},
		{"Page Up, Page Down", "scroll"},
		{"Ctrl-O", "choose a tool step to open"},
		{"Ctrl-R", "show or hide the model's thinking"},
		{"", "Lists"},
		{"Up, Down, Enter", "choose and open"},
		{"x", "delete, cancel or remove"},
		{"Ctrl-X", "the same; in Chats, x is for finding"},
		{"r", "resume a schedule, or start a thread"},
		{"p", "change the model profile of a prompt or summary"},
	}
	var lines []string
	for _, k := range keys {
		if k.key == "" {
			lines = append(lines, bold.Render(k.does))
			continue
		}
		lines = append(lines, fit("  "+fit(k.key, 20)+k.does, w))
	}
	return lines
}
