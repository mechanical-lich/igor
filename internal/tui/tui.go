// Package tui is igor's full-screen terminal interface: the chat, and views of
// the saved chats, background tasks, schedules, inbox and notes.
//
// Everything on the screen belongs to Bubble Tea's own loop. A turn runs on a
// goroutine of its own and is followed by commands that wait for its next event
// and hand it to the loop as a message, so nothing else ever touches the model.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/mechanical-lich/igor/internal/app"
	"github.com/mechanical-lich/igor/internal/config"
)

const (
	refreshEvery = time.Second
	stopWait     = 5 * time.Second

	minWidth, minHeight = 40, 12
	// Below this width the list of views would leave the chat too narrow, and
	// the title line stands in for it.
	sidebarFrom  = 72
	sidebarWidth = 20
	inputRows    = 6 // the most the input box grows to
)

// view is one of the things the main area can show.
type view int

const (
	viewChat view = iota
	viewChats
	viewTasks
	viewSchedules
	viewInbox
	viewNotes
	viewCount
)

var viewNames = [viewCount]string{"Chat", "Chats", "Tasks", "Schedules", "Inbox", "Notes"}

type model struct {
	app      *app.App
	session  *app.Session
	approver *approver
	ctx      context.Context // ends with the program

	width, height int
	view          view
	help          bool
	helpTop       int
	dialog        *dialog
	waiting       []*dialog // approvals to ask for once dialog is answered
	// notice is a line about the last thing the user did. It goes away with
	// the next key.
	notice    string
	noticeBad bool
	quitAsked bool // Ctrl-C was pressed once with nothing to stop

	// The turn in progress, if there is one.
	turn      *app.Turn
	turnBegan time.Time
	stopping  bool
	progress  progress
	afterTurn func() tea.Cmd // what to do once it has ended

	title        string // of the chat; the turn's goroutine may be writing the original
	items        []*item
	showThinking bool
	top          int // first line of the transcript on the screen
	following    bool
	browsing     bool // choosing a step to open, rather than typing
	step         int  // the chosen one

	input     textarea.Model
	typed     []string // earlier messages, oldest first
	typedAt   int      // which one is in the input box; len(typed) is none
	unsent    string   // what was in the box before looking through them
	filter    textinput.Model
	lists     [viewCount]list
	detailID  string // the task or schedule being read
	detail    string
	detailTop int

	overview app.Overview
	asked    int // counts requests for an overview, to drop answers that come late
	latest   int
	greeted  bool
}

// Messages to the loop.
type (
	turnMsg struct {
		turn  *app.Turn
		event app.Event
		ok    bool
	}
	overviewMsg struct {
		overview app.Overview
		number   int
		repeat   bool
	}
	refreshMsg struct{}
	workingMsg struct{ turn *app.Turn }
	doneMsg    struct {
		said string
		err  error
	}
)

// Run opens the interface on the chat that open returns, and returns when the
// user quits. By then the turn in progress has been stopped and the terminal is
// as it was.
func Run(a *app.App, open func() (*app.Session, error), configPath string, showThinking bool) error {
	return run(a, open, configPath, showThinking, os.Stderr)
}

func run(a *app.App, open func() (*app.Session, error), configPath string, showThinking bool, out io.Writer, options ...tea.ProgramOption) error {
	approver := &approver{questions: make(chan question)}
	a.SetApprover(approver)
	a.SetStreaming(true)
	session, err := open()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := newModel(ctx, a, session, approver)
	m.showThinking = showThinking
	if !a.ConfigFound() {
		m.say(itemNotice, "No "+configPath+" found; using defaults.")
	}
	_, err = tea.NewProgram(m, options...).Run()
	cancel()
	if errors.Is(err, tea.ErrInterrupted) {
		err = nil
	}
	return errors.Join(err, m.shutDown(out))
}

// shutDown stops the turn, keeps what can be kept and says how to come back.
// The program has ended, so the model is no longer shared with anything.
func (m *model) shutDown(out io.Writer) error {
	var saveErr error
	stopped := true
	if m.turn != nil {
		m.turn.Stop()
		select {
		case <-m.turn.Done():
		case <-time.After(stopWait):
			stopped = false
		}
	}
	if stopped {
		if saveErr = m.session.Save(); saveErr != nil {
			saveErr = fmt.Errorf("could not save this chat: %w", saveErr)
		}
		if saved := m.session.Saved(); saved.Turns() > 0 && saveErr == nil {
			fmt.Fprintf(out, "Continue this chat with: igor -chat %s\n", saved.ID)
		}
	}
	return errors.Join(saveErr, m.session.Close())
}

func newModel(ctx context.Context, a *app.App, session *app.Session, approver *approver) *model {
	input := textarea.New()
	input.ShowLineNumbers = false
	input.Prompt = ""
	input.Placeholder = "Type a message"
	input.CharLimit = 0
	input.DynamicHeight = true
	input.MinHeight, input.MaxHeight = 1, inputRows
	input.MaxContentHeight = 10_000
	// Enter sends, so a new line needs another key. Shift-Enter reaches a
	// program only in some terminals, and Ctrl-J in all of them.
	input.KeyMap.InsertNewline.SetKeys("ctrl+j", "shift+enter", "alt+enter")
	styles := textarea.DefaultDarkStyles()
	styles.Focused.CursorLine = styles.Focused.Text // no band across the line
	styles.Focused.Placeholder = faint
	input.SetStyles(styles)
	input.SetVirtualCursor(false)
	input.Focus()

	filter := textinput.New()
	filter.Prompt = ""
	filter.SetVirtualCursor(false)
	filter.Focus()

	m := &model{app: a, approver: approver, ctx: ctx, input: input, filter: filter, width: 80, height: 24}
	m.show(session)
	for _, warning := range a.Warnings() {
		m.say(itemNotice, "Warning: "+warning)
	}
	return m
}

// show makes session the chat on the screen.
func (m *model) show(session *app.Session) {
	m.session = session
	m.items, m.typed = transcriptOf(session.Saved().Messages)
	m.typedAt, m.unsent = len(m.typed), ""
	m.browsing, m.following = false, true
	using := ""
	if role := session.Role(); role != config.DefaultRole {
		using = " It is in the role " + oneLine(role) + "."
	}
	if cfg := session.Config(); cfg.Profile != "" {
		using += " Using " + oneLine(cfg.Using()) + "."
	}
	if note := session.Note(); note != "" {
		using += " " + note
	}
	if session.Resumed() {
		m.say(itemNotice, "Continuing chat "+session.ID()+"."+using)
	} else {
		m.say(itemNotice, "This is a new chat. Type a message and press Enter. F1 lists the keys."+using)
	}
	m.title = oneLine(session.Saved().Title)
	m.view = viewChat
	m.input.Reset()
	m.filter.Reset()
}

func (m *model) say(kind itemKind, text string) {
	m.items = append(m.items, &item{kind: kind, text: text})
}

func (m *model) tell(text string)      { m.notice, m.noticeBad = text, false }
func (m *model) complain(err error)    { m.notice, m.noticeBad = "Error: "+err.Error(), true }
func (m *model) tooSmall() bool        { return m.width < minWidth || m.height < minHeight }
func (m *model) hasSidebar() bool      { return m.width >= sidebarFrom }
func (m *model) bodyHeight() int       { return m.height - 2 }
func (m *model) transcriptHeight() int { return m.bodyHeight() - 2 - m.input.Height() }
func (m *model) Init() tea.Cmd         { return tea.Batch(m.refresh(true), m.approver.next, m.checkThinking()) }

func (m *model) mainWidth() int {
	if m.hasSidebar() {
		return m.width - sidebarWidth - 2
	}
	return m.width
}

// refresh reads the files again. With repeat it does so from then on.
func (m *model) refresh(repeat bool) tea.Cmd {
	m.asked++
	a, number := m.app, m.asked
	return func() tea.Msg { return overviewMsg{a.Overview(), number, repeat} }
}

// warningMsg is something about the setup that took a while to find out.
type warningMsg string

// checkThinking warns if the chat's model does not accept its reasoning_effort,
// whenever the server has said so.
func (m *model) checkThinking() tea.Cmd {
	found := m.app.CheckThinking(m.session.Config())
	return func() tea.Msg {
		if warning, ok := <-found; ok {
			return warningMsg(warning)
		}
		return nil
	}
}

func follow(turn *app.Turn) tea.Cmd {
	return func() tea.Msg {
		event, ok := turn.Next()
		return turnMsg{turn, event, ok}
	}
}

func working(turn *app.Turn) tea.Cmd {
	return tea.Tick(250*time.Millisecond, func(time.Time) tea.Msg { return workingMsg{turn} })
}

// Update implements tea.Model.
func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	return m, m.update(msg)
}

func (m *model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.input.SetWidth(max(10, m.mainWidth()-2))
		m.filter.SetWidth(max(5, m.mainWidth()-20))
	case tea.KeyPressMsg:
		return m.key(msg)
	case tea.PasteMsg:
		return m.paste(msg)
	case turnMsg:
		return m.turnEvent(msg)
	case workingMsg:
		if msg.turn == m.turn && m.turn != nil {
			return working(m.turn) // only so that the clock is drawn again
		}
	case question:
		m.ask(msg)
		return m.approver.next
	case overviewMsg:
		if msg.number > m.latest {
			m.latest = msg.number
			m.setOverview(msg.overview)
		}
		if msg.repeat {
			return tea.Tick(refreshEvery, func(time.Time) tea.Msg { return refreshMsg{} })
		}
	case refreshMsg:
		return m.refresh(true)
	case profileMsg:
		switch {
		case msg.err != nil:
			m.complain(msg.err)
		case msg.session == m.session:
			m.say(itemNotice, msg.said)
			m.tell(msg.said)
			return tea.Batch(m.refresh(false), m.checkThinking())
		}
		return m.refresh(false)
	case warningMsg:
		m.say(itemNotice, "Warning: "+string(msg))
	case doneMsg:
		if msg.err != nil {
			m.complain(msg.err)
		} else {
			m.tell(msg.said)
		}
		return m.refresh(false)
	}
	return nil
}

func (m *model) setOverview(o app.Overview) {
	m.overview = o
	m.nextDialog() // an approval may have been given up on
	if m.detailID != "" {
		m.readDetail()
	}
	if !m.greeted {
		m.greeted = true
		m.greet()
	}
	if o.Err != nil && m.notice == "" {
		m.complain(o.Err)
	}
}

// greet says that there is news, once, without showing it: the Inbox does.
func (m *model) greet() {
	var news []string
	if n := m.overview.Unseen - m.overview.Inbox.NewUnapproved - m.overview.Inbox.NewWaitingThreads; n > 0 {
		news = append(news, plural(n, "schedule or task has", "schedules or tasks have")+" news")
	}
	if n := m.overview.Inbox.Paused; n > 0 {
		news = append(news, plural(n, "schedule is", "schedules are")+" paused")
	}
	if n := m.overview.Inbox.WaitingThreads; n > 0 {
		news = append(news, plural(n, "plugin of a thread needs", "plugins of threads need")+" you")
	}
	if n := m.overview.Inbox.Unapproved; n > 0 {
		news = append(news, plural(n, "plugin needs", "plugins need")+" your approval to use a secret")
	}
	if len(news) > 0 {
		m.say(itemNotice, "While you were away: "+strings.Join(news, ", ")+". Press Tab to go to the Inbox.")
	}
}

// -----------------------------------------------------------------------------
// Turns
// -----------------------------------------------------------------------------

func (m *model) send() tea.Cmd {
	text := strings.TrimSpace(m.input.Value())
	if text == "" {
		return nil
	}
	if m.turn != nil {
		m.tell("igor is still working on your last message. Esc stops it.")
		return nil
	}
	turn, err := m.session.Start(text)
	if err != nil {
		m.complain(err)
		return nil
	}
	m.turn, m.turnBegan, m.stopping, m.progress = turn, time.Now(), false, progress{heard: time.Now()}
	m.say(itemUser, text)
	m.typed = append(m.typed, text)
	m.typedAt, m.unsent = len(m.typed), ""
	m.input.Reset()
	m.following = true
	return tea.Batch(follow(turn), working(turn))
}

func (m *model) stopTurn() {
	if m.turn != nil {
		m.turn.Stop()
		m.stopping = true
	}
}

func (m *model) turnEvent(msg turnMsg) tea.Cmd {
	if msg.turn != m.turn || !msg.ok {
		return nil
	}
	e := msg.event
	switch e.Kind {
	case app.StepStarted:
		m.progress = progress{step: e.Step, heard: time.Now()}
	case app.Thinking:
		m.addThinking(e.Text)
		return followSlowly(msg.turn)
	case app.Writing:
		m.addDraft(e.Text)
		return followSlowly(msg.turn)
	case app.Preparing:
		m.progress.doing, m.progress.action = preparing, uncapitalised(oneLine(e.Label))
	case app.Said:
		m.settle(itemRemark, e.Text)
	case app.ToolCall:
		m.progress.doing, m.progress.action = running, uncapitalised(oneLine(e.Label))
		m.items = append(m.items, &item{kind: itemStep, label: e.Label, name: e.Name, args: e.Text})
	case app.ToolResult:
		// Tools run one at a time, so this belongs to the last call.
		if last := m.nextStep(len(m.items), -1); last >= 0 {
			step := m.items[last]
			step.result, step.failed, step.finished = e.Text, e.Failed, true
		}
	case app.Trimmed:
		m.say(itemNotice, "The conversation was trimmed to fit the model's memory: "+e.Text)
	case app.Retrying:
		m.discardReply()
		// The model is not doing anything until the wait is over.
		m.progress.doing, m.progress.heard = waiting, time.Now().Add(e.Wait)
		m.say(itemNotice, capitalised(oneLine(e.Text)))
	case app.SaveFailed:
		m.say(itemError, "This chat could not be saved: "+e.Err.Error())
	case app.Answer:
		m.settle(itemAnswer, e.Text)
		return m.turnEnded()
	case app.TurnFailed:
		if errors.Is(e.Err, context.Canceled) {
			// What is there of an answer stays, since the user may want it.
			m.say(itemNotice, "Stopped. igor will not remember this message. The Up key brings it back.")
		} else {
			m.discardReply()
			m.say(itemError, "Error: "+e.Err.Error())
		}
		return m.turnEnded()
	}
	return follow(msg.turn)
}

func (m *model) turnEnded() tea.Cmd {
	m.turn, m.stopping = nil, false
	m.title = oneLine(m.session.Saved().Title)
	m.nextDialog()
	after := m.afterTurn
	m.afterTurn = nil
	refresh := m.refresh(false)
	if after != nil {
		return tea.Batch(refresh, after())
	}
	return refresh
}

// leaveChat moves to another chat, first stopping the turn in progress if the
// user agrees to that.
func (m *model) leaveChat(doing string, open func() (*app.Session, error)) tea.Cmd {
	move := func() tea.Cmd {
		// Losing part of a chat is worse than not being able to leave it.
		if err := m.session.Save(); err != nil {
			m.complain(fmt.Errorf("this chat could not be saved, so it stays open: %w", err))
			return nil
		}
		session, err := open()
		if err != nil {
			m.complain(err)
			return nil
		}
		if err := m.session.Close(); err != nil {
			m.complain(err)
		}
		m.show(session)
		return tea.Batch(m.refresh(false), m.checkThinking())
	}
	if m.turn == nil {
		return move()
	}
	m.dialog = &dialog{
		title: "Stop igor and " + doing + "?",
		body:  "igor is still working on your last message in this chat. Leaving stops it, and that message will not be remembered.",
		yes: func() tea.Cmd {
			if m.turn == nil { // it finished while the question was open
				return move()
			}
			m.afterTurn = move
			m.stopTurn()
			return nil
		},
	}
	return nil
}

// profileMsg is the outcome of changing the profile or the role of a chat.
type profileMsg struct {
	session *app.Session
	said    string
	err     error
}

// chooseChatProfile lets the user pick the model profile this chat goes on with.
func (m *model) chooseChatProfile() tea.Cmd {
	if m.turn != nil {
		m.tell("igor is working. Wait for the answer, or stop it with Esc in the Chat view, before changing profile.")
		return nil
	}
	session, ctx := m.session, m.ctx
	m.chooseProfile("Which model should this chat use?", session.Profiles(), session.Config().Profile, func(name string) tea.Cmd {
		return func() tea.Msg {
			said, err := session.SetProfile(ctx, name)
			return profileMsg{session, said, err}
		}
	})
	return nil
}

// chooseRole lets the user pick the role this chat goes on in.
func (m *model) chooseRole() tea.Cmd {
	if m.turn != nil {
		m.tell("igor is working. Wait for the answer, or stop it with Esc in the Chat view, before changing role.")
		return nil
	}
	roles := m.app.Roles()
	if len(roles) < 2 {
		m.tell("There are no roles in the config besides the built-in one. The documentation says how to add them.")
		return nil
	}
	session, ctx := m.session, m.ctx
	d := &dialog{title: "In which role should this chat go on?", pick: func(name string) tea.Cmd {
		return func() tea.Msg {
			said, err := session.SetRole(ctx, name)
			return profileMsg{session, said, err}
		}
	}}
	for i, r := range roles {
		name := r.Name
		if name == session.Role() {
			name += " (now)"
			d.at = i
		}
		d.options = append(d.options, option{value: r.Name, lines: []string{name, oneLine(r.Description)}})
	}
	m.dialog = d
	return nil
}

// chooseTaskProfile does the same for a task or schedule.
func (m *model) chooseTaskProfile(id string) {
	choices, current, err := m.app.TaskProfiles(id)
	if err != nil {
		m.tell(capitalised(err.Error()) + ".")
		return
	}
	a, ctx := m.app, m.ctx
	title := "Which model should this task use?"
	if isSchedule(id) {
		title = "Which model should this schedule use?"
	}
	m.chooseProfile(title, choices, current, func(name string) tea.Cmd {
		return func() tea.Msg {
			said, err := a.SetTaskProfile(ctx, id, name)
			return doneMsg{said, err}
		}
	})
}

func (m *model) chooseProfile(title string, choices []app.ProfileChoice, current string, pick func(string) tea.Cmd) {
	if len(choices) == 0 {
		m.tell("There are no model profiles in the config. The documentation says how to add them.")
		return
	}
	d := &dialog{title: title, pick: pick}
	for i, c := range choices {
		name := c.Name
		if c.Name == current {
			name += " (now)"
			d.at = i
		}
		o := option{value: c.Name, lines: []string{name, oneLine(c.Model) + " at " + oneLine(c.Server)}}
		if c.Description != "" {
			o.lines = append(o.lines, oneLine(c.Description))
		}
		if c.Asks {
			o.lines = append(o.lines, "On another server; asks first.")
		}
		d.options = append(d.options, o)
	}
	m.dialog = d
}

func (m *model) newChat() tea.Cmd { return m.leaveChat("start a new chat", m.app.NewChat) }

func (m *model) openChat(id string) tea.Cmd {
	if id == m.session.ID() {
		m.view = viewChat
		return nil
	}
	return m.leaveChat("open the other chat", func() (*app.Session, error) { return m.app.OpenChat(id) })
}

func (m *model) deleteChat(id, title string) {
	if id == m.session.ID() && m.turn != nil {
		m.tell("igor is working in that chat. Stop it first, with Esc in the Chat view.")
		return
	}
	m.dialog = &dialog{
		title: "Delete this chat?",
		body: fmt.Sprintf("%s\n\nThis removes the saved chat and its session logs, which hold the same conversation in full. It cannot be undone. Files in the workspace stay.",
			oneLine(title)),
		yes: func() tea.Cmd {
			if id == m.session.ID() {
				// Its log is open, and its next turn would save it again.
				fresh, err := m.app.NewChat()
				if err != nil {
					m.complain(err)
					return nil
				}
				if err := m.session.Close(); err != nil {
					m.complain(err)
				}
				at := m.view
				m.show(fresh)
				m.view = at
			}
			logs, err := m.app.DeleteChat(id)
			if err != nil {
				m.complain(err)
			} else {
				m.tell("Deleted the chat and " + app.CountLogs(logs) + ".")
			}
			return m.refresh(false)
		},
	}
}

// -----------------------------------------------------------------------------
// Keys
// -----------------------------------------------------------------------------

func (m *model) paste(msg tea.PasteMsg) tea.Cmd {
	var cmd tea.Cmd
	switch {
	case m.dialog != nil || m.help:
	case m.view == viewChat && !m.browsing:
		m.input, cmd = m.input.Update(msg)
	case m.view == viewChats:
		m.filter, cmd = m.filter.Update(msg)
	}
	return cmd
}

func (m *model) key(msg tea.KeyPressMsg) tea.Cmd {
	if m.dialog != nil {
		return m.dialogKey(msg)
	}
	key := msg.String()
	m.notice = ""
	quitAsked := m.quitAsked
	m.quitAsked = false
	if m.view == viewInbox {
		// A key shows that somebody is there to have read what arrived while
		// the inbox was open.
		defer m.markSeen()
	}

	if key == "ctrl+c" {
		switch {
		case m.turn != nil:
			m.stopTurn()
			return nil
		case quitAsked:
			return tea.Quit
		}
		m.quitAsked = true
		m.tell("Press Ctrl-C again to quit.")
		return nil
	}
	if m.help {
		at := m.helpTop
		if m.helpTop = m.page(key, at, len(m.drawHelp(m.mainWidth()))+2); m.helpTop == at && !slices.Contains([]string{"up", "down", "pgup", "pgdown"}, key) {
			m.help, m.helpTop = false, 0
		}
		return nil
	}
	typing := m.view == viewChat && !m.browsing && m.input.Value() != "" || m.view == viewChats && m.filter.Value() != ""
	switch key {
	case "ctrl+d":
		if !typing {
			return tea.Quit
		}
	case "f1":
		m.help = true
		return nil
	case "?":
		if !typing {
			m.help = true
			return nil
		}
	case "tab":
		return m.goTo((m.view + 1) % viewCount)
	case "shift+tab":
		return m.goTo((m.view + viewCount - 1) % viewCount)
	case "ctrl+n":
		return m.newChat()
	case "ctrl+p":
		return m.chooseChatProfile()
	case "ctrl+g":
		return m.chooseRole()
	}
	if m.tooSmall() {
		return nil
	}
	switch m.view {
	case viewChat:
		return m.chatKey(msg)
	}
	return m.listKey(msg)
}

func (m *model) goTo(v view) tea.Cmd {
	m.view, m.detailID, m.browsing = v, "", false
	if v == viewInbox {
		m.lists[v] = list{}
		m.markSeen()
	}
	return m.refresh(false)
}

// markSeen records that the user has been shown the inbox as it is drawn now.
func (m *model) markSeen() {
	if m.overview.Unseen == 0 {
		return
	}
	if err := m.app.MarkSeen(m.overview.Inbox); err != nil {
		m.complain(fmt.Errorf("this will be shown as new again: %w", err))
		return
	}
	m.overview.Unseen = 0
}

func (m *model) chatKey(msg tea.KeyPressMsg) tea.Cmd {
	page := max(1, m.transcriptHeight()-2)
	switch msg.String() {
	case "pgup":
		m.scroll(-page)
		return nil
	case "pgdown":
		m.scroll(page)
		return nil
	case "ctrl+r":
		m.toggleThinking()
		return nil
	case "ctrl+o":
		if m.browsing = !m.browsing; m.browsing {
			if m.step = m.nextStep(len(m.items), -1); m.step < 0 {
				m.browsing = false
				m.tell("igor has not used any tools in this chat yet.")
			}
			m.showStep()
		}
		return nil
	}
	if m.browsing {
		m.browseKey(msg.String())
		return nil
	}

	info := m.input.LineInfo()
	switch msg.String() {
	case "esc":
		m.stopTurn()
		return nil
	case "enter":
		return m.send()
	case "up":
		if m.input.Line() == 0 && info.RowOffset == 0 {
			m.recall(-1)
			return nil
		}
	case "down":
		if m.input.Line() == m.input.LineCount()-1 && info.RowOffset >= info.Height-1 {
			m.recall(1)
			return nil
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return cmd
}

// recall puts an earlier or later message in the input box.
func (m *model) recall(direction int) {
	at := m.typedAt + direction
	if at < 0 || at > len(m.typed) {
		return
	}
	if m.typedAt == len(m.typed) {
		m.unsent = m.input.Value()
	}
	m.typedAt = at
	text := m.unsent
	if at < len(m.typed) {
		text = m.typed[at]
	}
	m.input.SetValue(text)
	m.input.MoveToEnd()
}

func (m *model) browseKey(key string) {
	switch key {
	case "esc":
		m.browsing = false
	case "up", "k":
		if i := m.nextStep(m.step, -1); i >= 0 {
			m.step = i
		}
		m.showStep()
	case "down", "j":
		if i := m.nextStep(m.step, 1); i >= 0 {
			m.step = i
		}
		m.showStep()
	case "enter", "space":
		m.items[m.step].open = !m.items[m.step].open
		m.showStep()
	case "a":
		open := !m.items[m.step].open
		for _, it := range m.items {
			it.open = open
		}
		m.showStep()
	}
}

// scroll moves the transcript. At the bottom it follows new lines again.
func (m *model) scroll(by int) {
	lines, _, _ := m.layOutTranscript(m.mainWidth())
	last := max(0, len(lines)-m.transcriptHeight())
	top := last
	if !m.following {
		top = min(m.top, last)
	}
	m.top = min(last, max(0, top+by))
	m.following = m.top == last
}

// showStep scrolls so that the start of the chosen step is on the screen, and
// as much of the rest as fits.
func (m *model) showStep() {
	if !m.browsing {
		return
	}
	m.scroll(0)
	lines, from, to := m.layOutTranscript(m.mainWidth())
	height := m.transcriptHeight()
	if to > m.top+height {
		m.top = to - height
	}
	if from < m.top {
		m.top = from
	}
	m.following = m.top >= len(lines)-height
}
