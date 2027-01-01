package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/chat"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/safetext"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file has the model answer messages that came in through a thread: the rule "ask".
//
//	takeMessage      decides whether one is accepted. The script calls it, with emit()
//	queueMessages    makes a task of each that is
//	nextMessages     says which of those is next
//	runMessage       has the model answer it
//	nextDelivery     says what there is to send: answers, and how far messages are
//	deliver          sends it with the reply plugin
//
// Who may ask, in which role the model answers and through which plugin the answer goes
// comes from the config every time. What it takes to reply is handed from the thread's
// plugin to the reply plugin, and is in nothing that the model is given.

const (
	// tooOld is how long a message can wait for the model, and something to send for the
	// reply plugin. After that, such as when igor-server was not running, it is not done any
	// more: an answer out of the blue helps nobody.
	tooOld = time.Hour
	// maxConversations is how many are kept of each thread.
	maxConversations = 200
	// maxListed is how many messages that were not accepted are told of one by one, in an
	// hour or in a row, so that strangers cannot fill the log.
	maxListed = 10
)

// wrongKind returns an error if a plugin of a thread is not of the kind that its place needs.
func wrongKind(sch *tasks.Schedule, tool *plugin.Tool) error {
	switch {
	case sch.Role == tasks.RoleReply && !tool.Replier:
		return plugin.NoReplier(tool.Name)
	case sch.Role != tasks.RoleReply && tool.Replier:
		return plugin.OnlyForReplies(tool.Name)
	}
	return nil
}

// -----------------------------------------------------------------------------
// Taking messages
// -----------------------------------------------------------------------------

func (th *liveThread) takeMessage(e plugin.Event) (plugin.Verdict, error) {
	s, rule, now := th.server, th.conf.Rule.Ask, th.server.store.Now()
	event := tasks.Event{ID: e.ID, Text: e.Text}
	why := "it says nothing of who wrote it"
	if m := e.Message; m != nil {
		event.Message = &tasks.Message{Sender: m.Sender, SenderName: m.SenderName, Place: m.Place, PlaceName: m.PlaceName,
			Conversation: m.Conversation, Reply: m.Reply, StartOver: m.StartOver}
		if why = m.Missing; why == "" {
			why = "it has no text"
			if e.ID == "" {
				why = "it has no id"
			}
		}
	}

	th.mu.Lock()
	defer th.mu.Unlock()
	// With the lock held, or one that queueMessages is moving would be counted nowhere.
	waiting := s.store.WaitingMessages(th.conf.Name)
	before := th.state.Clone()
	limits := tasks.AskLimits{TellRefused: rule.TellRefused, PerHour: th.conf.MaxPerHour, PerSender: rule.MaxPerSender,
		Waiting: waiting + len(th.state.Pending), MaxWaiting: rule.MaxWaiting}
	from := ""
	if m := event.Message; m != nil {
		limits.Allowed = rule.Allows(m.Sender, m.Place)
		from = fmt.Sprintf("a message from %s in %s", tasks.OneLine(m.Sender, 200), tasks.OneLine(m.Place, 200))
	}
	v, tell := th.state.TakeMessage(event, now, limits)
	verdict, out := plugin.Verdict{}, tasks.Delivery{At: now}
	switch v {
	case tasks.EventSeen:
		verdict.Reason = plugin.Duplicate
	case tasks.EventIncomplete:
		verdict.Reason = plugin.Incomplete
		th.list("an event was dropped, as it is no message that can be answered: " + why)
	case tasks.EventRefused:
		verdict.Reason, out.Stage, out.Text = plugin.Refused, plugin.StageRefused, rule.Texts.Refused
		if n := th.state.RefusedRow; n <= maxListed {
			more := ""
			if n == maxListed {
				more = ". More are only counted"
			}
			s.sayf("thread %s: %s was refused, as its rule does not allow both%s", th.conf.Name, from, more)
		}
	case tasks.EventOver:
		verdict.Reason, out.Stage, out.Text = plugin.OverLimit, plugin.StageBusy, rule.Texts.Limit
		th.list(from + " was turned away: there were too many in the last hour")
	case tasks.EventBusy:
		verdict.Reason, out.Stage, out.Text = plugin.Busy, plugin.StageBusy, rule.Texts.Busy
		s.sayf("thread %s: %s was turned away, as %d are waiting", th.conf.Name, from, limits.Waiting)
	default:
		verdict.Accepted, out.Stage, out.Number = true, plugin.StageAccepted, th.state.Events
		s.sayf("thread %s: %s is accepted", th.conf.Name, from)
	}
	if !tell {
		th.unsaved = true
		return verdict, nil
	}
	out.Conversation, out.Reply = event.Message.Conversation, event.Message.Reply
	if !th.state.Send(out) {
		s.sayf("thread %s: that %s is %s is not sent, as too much waits to be sent already", th.conf.Name, from, out.Stage)
	}
	if err := th.save(); err != nil {
		th.state = before
		return plugin.Verdict{}, errNotSaved
	}
	s.nudge()
	return verdict, nil
}

// list tells of a message that was dropped, unless there were many. Call it with mu held.
func (th *liveThread) list(what string) {
	_, dropped := th.state.LastHour(th.server.store.Now())
	if dropped == maxListed {
		what += ". More in this hour are only counted"
	}
	if dropped <= maxListed {
		th.server.sayf("thread %s: %s", th.conf.Name, what)
	}
}

// -----------------------------------------------------------------------------
// Answering
// -----------------------------------------------------------------------------

// handleMessages makes tasks of the messages that were accepted, and sends what there is to
// send.
func (th *liveThread) handleMessages(ctx context.Context, rec *tasks.Thread) {
	th.queueMessages(rec)
	// As long as the user has stopped the thread, or has to look at what sends the answers,
	// nothing is answered. If only the plugin that reports messages waits for them, those
	// that it had reported are.
	th.holds = rec.Main.Stopped || rec.Handler.Paused
	if th.sending != nil {
		if !isClosed(th.sending) {
			return
		}
		th.sending = nil
	}
	if !th.holds {
		if d := th.nextDelivery(); d != nil {
			th.sending = th.deliver(ctx, rec.Handler, d)
		}
	}
}

func (th *liveThread) queueMessages(rec *tasks.Thread) {
	s, rule := th.server, th.conf.Rule.Ask
	th.mu.Lock()
	defer th.mu.Unlock()
	checked := th.checked
	th.checked = true
	if len(th.state.Pending) == 0 {
		return
	}
	for len(th.state.Pending) > 0 {
		e := th.state.Pending[0]
		// The server before this one may have been killed after it had queued the task and
		// before it had written that down.
		if checked || s.store.EventTask(th.conf.Name, e.Number) == nil {
			t, err := s.store.EnqueueMessage(th.conf.Name, rule.InRole, rec.Handler.Plugin, e)
			if err != nil {
				s.sayf("thread %s: message %d could not be queued: %v", th.conf.Name, e.Number, err)
				break
			}
			s.sayf("thread %s: message %d is to be answered by task %s", th.conf.Name, e.Number, t.ID)
		}
		th.state.Pending = th.state.Pending[1:]
	}
	_ = th.save()
}

func (s *Server) liveThread(name string) *liveThread {
	i := slices.IndexFunc(s.threads.all, func(th *liveThread) bool { return th.conf.Name == name })
	if i < 0 {
		return nil
	}
	return s.threads.all[i]
}

// nextMessages returns the messages that may be answered now, the next one first. Of each
// conversation that is the oldest, as what was said before belongs to the next. And
// conversations take turns: the one that has waited longest since its last turn is next.
func (s *Server) nextMessages() []*tasks.Task {
	if len(s.threads.all) == 0 {
		return nil
	}
	var next []*tasks.Task
	there := map[string]bool{}
	for _, t := range s.store.Messages() {
		th := s.liveThread(t.Event.Thread)
		if th == nil || t.Status != tasks.Queued {
			continue
		}
		if s.store.Now().Sub(t.Created) > tooOld {
			s.giveUp(t, fmt.Errorf("not answered, as it had waited for more than %s", tasks.TimeText(tooOld)))
			continue
		}
		if key := conversationOf(t); !th.holds && !there[key] {
			there[key] = true
			next = append(next, t)
		}
	}
	if !s.messages.free() {
		return next // which may be using what the order goes by
	}
	if len(next) == 0 {
		s.served = nil
	}
	slices.SortStableFunc(next, func(a, b *tasks.Task) int {
		return cmp.Compare(s.served[conversationOf(a)], s.served[conversationOf(b)])
	})
	return next
}

func conversationOf(t *tasks.Task) string { return t.Event.Thread + "\n" + t.Message.Conversation }

// giveUp ends a message that is still in the queue.
func (s *Server) giveUp(t *tasks.Task, why error) {
	_, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
		if t.Status != tasks.Queued {
			return errSkip
		}
		t.Status, t.Finished, t.Error = tasks.Failed, s.store.Now(), why.Error()
		t.Notification = t.Answered(s.store.Now())
		return nil
	})
	if err == nil {
		s.countFailure(t)
		s.sayf("%s: %v", called(t), why)
	}
}

// countFailure counts a message that was not answered, for the lists.
func (s *Server) countFailure(t *tasks.Task) {
	if th := s.liveThread(t.Event.Thread); th != nil {
		_ = th.change(func(state *tasks.ThreadState) { state.CountFailure(s.store.Now()) })
	}
}

// answer runs the task of a message, once nothing else uses the model.
func (s *Server) answer(ctx context.Context, t *tasks.Task) bool {
	has := &turn{s.floor, s.floor.take(ctx, true)}
	defer has.end()
	if !has.has || !s.runTask(ctx, t, has) {
		return false
	}
	if s.served == nil {
		s.served = map[string]int{}
	}
	s.turns++
	s.served[conversationOf(t)] = s.turns
	return true
}

// restrict has the task of a message load only the plugins that its role names. One that a
// prompt is changing at this moment is not there: that prompt may have been stopped halfway
// for this message.
func (s *Server) restrict(b *bench) {
	role := b.cfg.RoleInUse()
	b.plugins.Restrict(func(src plugin.Source) bool {
		if why, _ := s.edits.changing(b.sandbox, src.Paths); why != "" {
			return false
		}
		return role.EveryPlugin() || slices.ContainsFunc(role.Plugins, src.MayDefine)
	})
}

// runMessage has the model answer a message, with what was said before in its conversation.
func (s *Server) runMessage(ctx context.Context, t *tasks.Task, b *bench) (string, error) {
	conf, ok := s.cfg.Threads.Find(t.Event.Thread)
	if !ok || conf.Rule.Ask == nil {
		return "", fmt.Errorf("the thread %s does not answer messages any more", t.Event.Thread)
	}
	rule := conf.Rule.Ask
	talks, talk, err := s.conversation(t, rule, &b.cfg)
	if err != nil {
		return "", err
	}
	if t.Prompt == tasks.OnlyStartsOver {
		return rule.Texts.New, nil
	}

	limit := time.Duration(rule.TimeoutSeconds) * time.Second
	ctx, over := limited(ctx, limit, fmt.Errorf("stopped after %s without an answer, the limit set by timeout_seconds in the rule of the thread", limit))
	defer over.cancel()

	limits := b.cfg.Limits
	limits.MaxSteps = min(limits.MaxSteps, config.AskSteps)
	blank := b.sandbox.Secrets().Blank
	ag := agent.New(blanking{s.newModel(b.cfg), blank}, b.plugins, limits, agent.Observer{})
	ag.SetWritePlugins(false)
	ag.SetPluginMode(b.cfg.PluginMode)
	ag.SetContextTokens(b.cfg.Model.ContextTokens)
	// The user's notes are not in there: they are not for those who write.
	ag.AnswersMessages()
	id := ""
	if talk != nil {
		ag.Restore(talk.Messages)
		id = talks.LogID(talk.ID)
	}
	log, err := s.openLog(t, b, id)
	if err != nil {
		return "", err
	}
	if log != nil {
		defer log.Close()
		ag.SetRecorder(log)
	}

	answer, err := ag.Send(ctx, agent.MessageText(t.Message, t.Prompt))
	if err = over.explain(ctx, err); err != nil {
		return "", err
	}
	// Blanked again, as cleaning can bring together what was apart.
	answer = strings.TrimSpace(blank(safetext.Clean(answer)))
	if answer == "" {
		return "", errors.New("the model gave an empty answer")
	}
	if talk != nil {
		if talk.Title == "" {
			talk.Title = tasks.OneLine(t.Prompt, 80)
		}
		talk.Model, talk.Profile, talk.Server = b.cfg.Model.Name, b.cfg.Profile, b.cfg.Model.BaseURL
		if err := talks.Save(talk, ag.Messages()); err != nil {
			s.sayf("%s: what was said could not be kept, so the next message in this conversation is answered without it: %v", called(t), err)
		} else if err := talks.Keep(maxConversations, s.cfg.LogDir); err != nil {
			s.sayf("thread %s: old conversations could not be deleted: %v", conf.Name, err)
		}
	}
	return answer, nil
}

// blanking takes secrets out of what a model writes, before it gets into a log, a
// conversation or an answer. It is given none, so this is for one that came some other way.
type blanking struct {
	llm.Client
	blank func(string) string
}

func (m blanking) Chat(ctx context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	reply, err := m.Client.Chat(ctx, messages, tools)
	reply.Content = m.blank(reply.Content)
	return reply, err
}

func (s *Server) conversations(thread string) *chat.Store {
	all := chat.OpenThread(s.cfg.ConversationDir(thread), thread)
	all.SetClock(s.store.Now)
	return all
}

// conversation returns the one that a message belongs to, which may be new. It is nil if the
// rule has no memory.
func (s *Server) conversation(t *tasks.Task, rule *config.AskRule, cfg *config.Config) (*chat.Store, *chat.Chat, error) {
	if !rule.Memory {
		return nil, nil, nil
	}
	all := s.conversations(t.Event.Thread)
	now, err := all.Current(t.Message.Conversation)
	if err != nil {
		s.sayf("%s: what was said before in this conversation cannot be read, so it begins anew: %v", called(t), err)
	}
	// What was said in another role may be nothing for this one, and what went to one server
	// need not go to another.
	if now != nil && !t.Message.StartOver && now.Role == cfg.Role && s.store.Now().Sub(now.Updated) < time.Duration(rule.QuietHours)*time.Hour &&
		(len(now.Messages) == 0 || cfg.MayMove(now.Server, cfg.Model.BaseURL)) {
		return all, now, nil
	}
	begins := all.New(cfg.Model.Name)
	begins.Conversation, begins.Role = t.Message.Conversation, cfg.Role
	if t.Message.StartOver {
		// Kept at once. If there is no answer to this message, the next one must still not
		// go on where the old conversation was.
		if err := all.Save(begins, nil); err != nil {
			return nil, nil, fmt.Errorf("a new conversation could not be begun: %w", err)
		}
	}
	return all, begins, nil
}

// forgetConversations deletes those of a thread that is not in the config any more.
func (s *Server) forgetConversations(thread string) {
	if !config.ValidThreadName(thread) {
		return
	}
	err := s.conversations(thread).Keep(0, s.cfg.LogDir)
	if err == nil {
		err = os.RemoveAll(s.cfg.ConversationDir(thread))
	}
	if err != nil {
		s.sayf("the conversations of the thread %s could not be deleted: %v", thread, err)
	}
}

// recoverMessages deals with what an earlier server was sending when it stopped, and with
// messages that no thread answers any more.
func (s *Server) recoverMessages() {
	for _, t := range s.store.Messages() {
		th := s.liveThread(t.Event.Thread)
		gone := th == nil || th.conf.Rule.Do != config.DoAsk
		unsure := t.Notification != nil && t.Notification.State == tasks.NotifySending
		if !gone && !unsure {
			continue
		}
		_, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
			if !t.Status.Finished() {
				t.Status, t.Finished, t.Error = tasks.Cancelled, s.store.Now(), "its thread does not answer messages any more"
				t.Notification = nil
				return nil
			}
			why := errUnsure.Error()
			if !unsure {
				why = "its thread does not answer messages any more"
			}
			t.Notification.State, t.Notification.At, t.Notification.Error = tasks.NotifyFailed, s.store.Now(), why
			return nil
		})
		if err != nil {
			s.sayf("could not update a message left over from last time: %v", err)
		}
	}
}

// -----------------------------------------------------------------------------
// Sending
// -----------------------------------------------------------------------------

// delivery is something to give to the reply plugin.
type delivery struct {
	plugin.Reply
	what  string    // for the server's lines
	since time.Time // when there was something to send
	// begin records that it is being sent, and end what came of it.
	begin func() error
	end   func(failure error)
}

// nextDelivery returns what to send next, or nil: answers first, as they are what people
// wait for.
func (th *liveThread) nextDelivery() *delivery {
	s, texts := th.server, th.conf.Rule.Ask.Texts
	for _, t := range s.store.Messages() {
		if t.Event.Thread != th.conf.Name || !t.Status.Finished() || t.Notification == nil || t.Notification.State != tasks.NotifyWaiting {
			continue
		}
		// That it is accepted is nothing to say any more.
		th.mu.Lock()
		if i := slices.IndexFunc(th.state.Outbox, func(d tasks.Delivery) bool { return d.Number == t.Event.Number }); i >= 0 {
			th.state.Outbox = slices.Delete(slices.Clone(th.state.Outbox), i, i+1)
			th.unsaved = true
		}
		th.mu.Unlock()

		d := &delivery{what: "the answer of " + called(t), since: t.Notification.Due}
		d.Stage, d.Text, d.Conversation, d.Reply.Reply = plugin.StageAnswer, t.Result, t.Message.Conversation, t.Message.Reply
		if t.Status != tasks.Done {
			d.Stage, d.Text, d.what = plugin.StageFailed, texts.Failed, "that "+called(t)+" has no answer"
		}
		mark := func(state tasks.NotificationState, why string) error {
			_, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
				if !t.Notification.Pending() {
					return errSkip
				}
				t.Notification.State, t.Notification.Error = state, why
				if state != tasks.NotifySending {
					t.Notification.At = s.store.Now()
				}
				return nil
			})
			return err
		}
		d.begin = func() error { return mark(tasks.NotifySending, "") }
		d.end = func(failure error) {
			state, why := tasks.NotifySent, ""
			if failure != nil {
				state, why = tasks.NotifyFailed, clip(failure.Error(), maxNoticeError)
			}
			if err := mark(state, why); err != nil && !errors.Is(err, errSkip) && !errors.Is(err, tasks.ErrNotFound) {
				s.sayf("%s: how sending its answer went could not be recorded: %v", called(t), err)
			}
		}
		return d
	}

	th.mu.Lock()
	defer th.mu.Unlock()
	if len(th.state.Outbox) == 0 {
		return nil
	}
	first := th.state.Outbox[0]
	d := &delivery{what: "that a message is " + first.Stage, since: first.At}
	d.Stage, d.Text, d.Conversation, d.Reply.Reply = first.Stage, first.Text, first.Conversation, first.Reply
	d.begin = func() error { return th.change(func(state *tasks.ThreadState) { state.Outbox[0].Sending = true }) }
	d.end = func(failure error) {
		_ = th.change(func(state *tasks.ThreadState) {
			state.Outbox = state.Outbox[1:]
			if failure != nil {
				th.failedDelivery(failure)
			}
		})
	}
	return d
}

// failedDelivery records that how far a message is could not be sent. Call it with mu held.
func (th *liveThread) failedDelivery(why error) {
	th.state.NotSent(tasks.SendFailure{At: th.server.store.Now(), To: th.conf.Rule.Ask.Reply, Error: clip(why.Error(), maxNoticeError)})
}

// deliver calls the reply plugin, in a goroutine. It waits for neither lane, so nothing
// that runs there can hold up an answer. There is one at a time for each thread, so the
// plugin need not reckon with running twice at once. What fails is not tried again.
func (th *liveThread) deliver(ctx context.Context, handler *tasks.Schedule, d *delivery) chan struct{} {
	s, done := th.server, make(chan struct{})
	d.Thread = th.conf.Name
	go func() {
		defer close(done)
		var b *bench
		err := fmt.Errorf("not sent, as it had waited for more than %s", tasks.TimeText(tooOld))
		if s.store.Now().Sub(d.since) <= tooOld {
			var wait bool
			b, wait, err = th.openReplier(ctx, handler)
			defer b.close()
			if wait || ctx.Err() != nil {
				return // it stays where it is
			}
		}
		if d.begin() != nil {
			return // or it could be sent twice
		}
		if err == nil {
			// Like a notification, it is short and allowed to finish.
			err = reply(context.WithoutCancel(ctx), b, handler.Plugin, d.Reply)
		}
		d.end(err)
		if err != nil {
			s.sayf("thread %s: %s could not be sent: %s", th.conf.Name, d.what, tasks.OneLine(err.Error(), 300))
		} else {
			s.sayf("thread %s: %s was sent", th.conf.Name, d.what)
		}
		s.nudge()
	}()
	return done
}

func reply(ctx context.Context, b *bench, name string, r plugin.Reply) (err error) {
	defer caught(&err)
	if len(r.Reply) == 0 {
		r.Reply = json.RawMessage("{}")
	}
	return b.plugins.Answer(ctx, name, r)
}

// openReplier loads the reply plugin, if it is the version that was approved. If not, the
// thread waits for the user from now on, and so does what there is to send. wait is also set
// while a prompt is changing the plugin.
func (th *liveThread) openReplier(ctx context.Context, sch *tasks.Schedule) (b *bench, wait bool, err error) {
	s := th.server
	t := &tasks.Task{ID: "the thread " + th.conf.Name, Work: sch.Work, ScheduleID: sch.ID}
	if b, err = s.benchFor(t); err != nil {
		return b, false, err
	}
	if b.held != "" || s.checkSchedule(t, b) != "" {
		return b, true, nil
	}
	tool, there := b.plugins.Lookup(sch.Plugin)
	if !there {
		return b, false, fmt.Errorf("the plugin %s does not load", sch.Plugin)
	}
	if err := errors.Join(wrongKind(sch, tool), b.plugins.CheckSecrets(ctx, tool)); err != nil {
		s.pause(sch.ID, err.Error())
		return b, true, nil
	}
	return b, false, nil
}
