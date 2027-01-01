package tasks

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// This file is about messages that came in through a thread and that the model answers; see
// the rule "ask" in package config. What is checked before one is accepted is in
// TakeMessage. One that is accepted becomes a prompt task with a Message on its record, and
// what there is to say about it without the model is in the Outbox of the thread's state.
//
// The answer is the Notification of the task. So it is on the record in the same write as
// the end of the run, is sent at most once, and is not lost if a server stops in between.

// Message is who wrote a message, where, and what it takes to answer. All of it is as the
// thread's plugin gave it.
type Message struct {
	Sender       string          `json:"sender"`
	SenderName   string          `json:"sender_name,omitempty"`
	Place        string          `json:"place"`
	PlaceName    string          `json:"place_name,omitempty"`
	Conversation string          `json:"conversation"`
	Reply        json.RawMessage `json:"reply,omitempty"` // which the model never gets to see
	StartOver    bool            `json:"start_over,omitempty"`
	// Rule is the key of the rule that it is answered by, once there is a task. Each rule
	// has conversations of its own.
	Rule string `json:"rule,omitempty"`
	// Through is the plugin that answers, once there is a task.
	Through string `json:"through,omitempty"`
}

// OnlyStartsOver is the prompt of a task whose message had no text but asked to start over.
// There is nothing in it for the model.
const OnlyStartsOver = "(start over)"

// Name is what to call whoever wrote it, in a list.
func (m *Message) Name() string {
	if m.SenderName != "" {
		return m.SenderName
	}
	return m.Sender
}

// Delivery is something to send about a message that is not the end of a task.
type Delivery struct {
	Stage        string          `json:"stage"`
	Text         string          `json:"text,omitempty"`
	Conversation string          `json:"conversation"`
	Reply        json.RawMessage `json:"reply"`
	Number       int64           `json:"number,omitempty"` // of the event, if it was accepted
	Through      string          `json:"through"`          // the reply plugin
	At           time.Time       `json:"at"`
	// Sending is as in Event.
	Sending bool `json:"sending,omitempty"`
}

// SenderHour is what one sender did in the last hour.
type SenderHour struct {
	Messages []int64 `json:"messages,omitempty"` // when, in seconds since 1970
	// Told is when they were last told that there were too many, or that they may not ask.
	Told int64 `json:"told,omitempty"`
}

const (
	// maxCourtesies is how many messages that were not accepted are answered in an hour, apart
	// from those that find igor busy, which count as messages. Without it, strangers could
	// have igor write without end.
	maxCourtesies = 20
	maxOutbox     = 100
	// manyRefused is from how many refusals on, each less than an hour after the one before,
	// the inbox tells of them.
	manyRefused = 10
)

// AskLimits is what TakeMessage goes by.
type AskLimits struct {
	Allowed             bool   // the sender and the place, by any rule
	Rule                string // the key of that, for what is counted by rule
	TellRefused         bool
	PerHour, PerSender  int
	Waiting, MaxWaiting int // how many wait for the model
}

const (
	// More verdicts, for messages only.
	EventIncomplete Verdict = iota + 100
	EventRefused
	EventBusy
)

// TakeMessage decides about a message, in the order of these checks, and adds it if it is
// accepted. tell is set if whoever wrote one that is not should hear of it.
//
// A refused message leaves nothing behind but a count, not even its id, so strangers cannot
// use up anything.
func (s *ThreadState) TakeMessage(e Event, now time.Time, l AskLimits) (v Verdict, tell bool) {
	count := s.minute(now)
	if e.ID == "" || e.Message == nil || e.Message.Sender == "" || e.Message.Place == "" || e.Message.Conversation == "" ||
		len(e.Message.Reply) == 0 || e.Text == "" && !e.Message.StartOver {
		count.Dropped++
		return EventIncomplete, false
	}
	hash := hashID(e.ID)
	if i := slices.Index(s.Seen, hash); i >= 0 {
		s.Seen = append(slices.Delete(s.Seen, i, i+1), hash)
		return EventSeen, false
	}
	s.tidySenders(now)
	who, here := hashID(e.Message.Sender), hashID(l.Rule+"\n"+e.Message.Sender)
	if !l.Allowed {
		if now.Sub(s.LastRefused) > time.Hour {
			s.RefusedRow = 0
		}
		s.RefusedRow++
		s.LastRefused = now
		count.Refused++
		return EventRefused, l.TellRefused && s.courtesy(who, now)
	}

	// From here on it is dealt with, one way or the other, and not looked at again. Whoever
	// wrote it may have been told to try again, which must not bring two answers.
	s.Seen = append(s.Seen, hash)
	s.Seen = s.Seen[max(0, len(s.Seen)-maxSeen):]
	accepted, _ := s.LastHour(now)
	over := accepted+s.hour(now).Busy >= l.PerHour
	if sender := s.Senders[here]; over || sender != nil && len(sender.Messages) >= l.PerSender {
		count.Dropped++
		if over {
			if now.Sub(s.LastDrop) > time.Hour {
				s.Dropped = 0
			}
			s.Dropped++
			s.LastDrop = now
		}
		return EventOver, s.courtesy(who, now)
	}
	sender := s.sender(here)
	sender.Messages = append(sender.Messages, now.Unix())
	if l.Waiting >= l.MaxWaiting {
		count.Busy++ // it is answered, so it counts, or there would be no end to that
		return EventBusy, true
	}
	count.accept(e.Rule)
	s.Events++
	s.LastEvent = now
	e.Number, e.At, e.Data = s.Events, now, nil
	s.Pending = append(s.Pending, e)
	return EventTaken, true
}

func (s *ThreadState) sender(who string) *SenderHour {
	if s.Senders == nil {
		s.Senders = map[string]*SenderHour{}
	}
	if s.Senders[who] == nil {
		s.Senders[who] = &SenderHour{}
	}
	return s.Senders[who]
}

// tidySenders forgets what is more than an hour ago, or later than now, as the clock was put
// back since.
func (s *ThreadState) tidySenders(now time.Time) {
	old := func(at int64) bool { return at <= now.Add(-time.Hour).Unix() || at > now.Unix() }
	for who, one := range s.Senders {
		one.Messages = slices.DeleteFunc(one.Messages, old)
		if old(one.Told) {
			one.Told = 0
		}
		if len(one.Messages) == 0 && one.Told == 0 {
			delete(s.Senders, who)
		}
	}
}

// courtesy reports whether to answer a message that was not accepted: once an hour for each
// sender.
func (s *ThreadState) courtesy(who string, now time.Time) bool {
	told := 0
	for _, one := range s.Senders {
		if one.Told != 0 {
			told++
		}
	}
	if told >= maxCourtesies || s.Senders[who] != nil && s.Senders[who].Told != 0 {
		return false
	}
	s.sender(who).Told = now.Unix()
	return true
}

// Send adds something to send about a message. It reports whether there was room.
func (s *ThreadState) Send(d Delivery) bool {
	if len(s.Outbox) >= maxOutbox {
		return false
	}
	s.Outbox = append(s.Outbox, d)
	return true
}

// hour adds up the last hour.
func (s *ThreadState) hour(now time.Time) (sum EventCount) {
	for _, c := range s.Hour {
		if c.within(now) {
			sum.Accepted += c.Accepted
			sum.Dropped += c.Dropped
			sum.Refused += c.Refused
			sum.Busy += c.Busy
			sum.Failed += c.Failed
		}
	}
	return sum
}

func (c *EventCount) accept(rule string) {
	c.Accepted++
	if rule != "" {
		if c.Rules == nil {
			c.Rules = map[string]int{}
		}
		c.Rules[rule]++
	}
}

// byRule says how many events each rule accepted in the last hour, or is empty if there is
// only one or there were none.
func (s *Store) byRule(th *Thread) string {
	sum := map[string]int{}
	for _, c := range th.State.Hour {
		if c.within(s.now()) {
			for rule, n := range c.Rules {
				sum[rule] += n
			}
		}
	}
	var out []string
	for _, rule := range slices.Sorted(maps.Keys(sum)) {
		out = append(out, fmt.Sprintf("%s %d", OneLine(rule, 100), sum[rule]))
	}
	return strings.Join(out, ", ")
}

// CountFailure counts a message that was accepted and not answered.
func (s *ThreadState) CountFailure(now time.Time) { s.minute(now).Failed++ }

// -----------------------------------------------------------------------------
// Tasks
// -----------------------------------------------------------------------------

// EnqueueMessage queues the task that answers a message.
func (s *Store) EnqueueMessage(thread, rule, role, through string, e Event) (*Task, error) {
	m := *e.Message
	m.Rule, m.Through = rule, through
	work := Work{Kind: KindPrompt, Title: OneLine(thread+": message from "+m.Name(), 80), Prompt: e.Text, InRole: role}
	if strings.TrimSpace(e.Text) == "" {
		work.Prompt = OnlyStartsOver
	}
	return s.enqueue(work, "", func(t *Task) error {
		t.Event, t.Message = &TaskEvent{Thread: thread, Number: e.Number}, &m
		t.Created = e.At
		return nil
	})
}

// answered is what to put on the record of a message that has come to its end, so that
// whoever wrote it hears of that.
func (t *Task) answered(now time.Time) *Notification {
	return &Notification{To: t.Message.Through, State: NotifyWaiting, Due: now}
}

// Answered is that for package server.
func (t *Task) Answered(now time.Time) *Notification { return t.answered(now) }

// Messages returns the tasks about messages that are not over yet, or whose answer has not
// been dealt with, oldest first.
func (s *Store) Messages() []*Task {
	all := slices.DeleteFunc(s.unsettled(), func(t *Task) bool { return t.Message == nil || t.Event == nil })
	slices.SortStableFunc(all, func(a, b *Task) int {
		return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.Event.Number, b.Event.Number))
	})
	return all
}

// WaitingMessages is how many messages of a thread wait for the model.
func (s *Store) WaitingMessages(thread string) int {
	n := 0
	for _, t := range s.Messages() {
		if t.Event.Thread == thread && t.Status == Queued {
			n++
		}
	}
	return n
}

// ForgetMessages deletes the records of the tasks of a conversation under a rule, which hold
// what was said in it. It is an error if one of them is not over.
func (s *Store) ForgetMessages(thread, rule, conversation string) error {
	release, err := s.lock()
	if err != nil {
		return err
	}
	defer release()
	var all []*Task
	for _, t := range s.Tasks() {
		if t.Message == nil || t.Event == nil || t.Event.Thread != thread || t.Message.Rule != rule || t.Message.Conversation != conversation {
			continue
		}
		if !t.Status.Finished() || t.Notification.Pending() {
			return fmt.Errorf("a message of this conversation is being answered (task %s). Try again when that is over, or cancel it first: igor -cancel %s", t.ID, t.ID)
		}
		all = append(all, t)
	}
	for _, t := range all {
		if path, err := s.path(t.ID); err == nil {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// For the user
// -----------------------------------------------------------------------------

// Asks reports whether the model answers events of the thread.
func (th *Thread) Asks() bool {
	return slices.ContainsFunc(th.Handlers, func(sch *Schedule) bool { return sch.Role == RoleReply })
}

// conversations counts the conversations of a thread. They are in the home folder, beside
// the tasks; see config.ConversationDir.
func (s *Store) conversations(thread string) int {
	found, _ := filepath.Glob(filepath.Join(filepath.Dir(s.dir), "conversations", thread, "*.json"))
	return len(found)
}

// askHour says what came of the messages of the last hour.
func (s *Store) askHour(th *Thread) string {
	sum := th.State.hour(s.now())
	text := fmt.Sprintf("%d accepted, %d refused, %d turned away as busy, %d failed", sum.Accepted, sum.Refused, sum.Busy, sum.Failed)
	if sum.Dropped > 0 {
		text += fmt.Sprintf(", %d dropped", sum.Dropped)
	}
	return text
}

// askNow says what there is of them now.
func (s *Store) askNow(th *Thread) string {
	held := s.conversations(th.Name)
	text := fmt.Sprintf("%d waiting, %d conversations held", len(th.State.Pending)+s.WaitingMessages(th.Name), held)
	if held == 1 {
		text = strings.Replace(text, "conversations", "conversation", 1)
	}
	return text
}

func (s *Store) askCounts(th *Thread) string {
	text := "messages in the last hour: " + s.askHour(th) + "; " + s.askNow(th)
	if at := th.State.LastEvent; !at.IsZero() {
		return text + "; the last accepted on " + s.when(at)
	}
	return text + "; none accepted ever"
}

// messageNews is the part of the inbox about single messages. That one was answered is no
// news.
func (s *Store) messageNews(since Seen, finished []*Task, in *Inbox) (out []Entry) {
	type group struct {
		count  int
		latest *Task
	}
	failed, unsent := map[string]*group{}, map[string]*group{}
	var order []string
	add := func(to map[string]*group, t *Task) {
		thread := t.Event.Thread
		if !slices.Contains(order, thread) {
			order = append(order, thread)
		}
		if to[thread] == nil {
			to[thread] = &group{}
		}
		to[thread].count++
		to[thread].latest = t
	}
	for _, t := range finished {
		if t.Message == nil || t.Event == nil {
			continue
		}
		if t.Status == Failed && unseen(t, since) {
			add(failed, t)
		}
		if t.Notification.failedSince(since.At) {
			add(unsent, t)
		}
	}
	for _, thread := range order {
		if g := failed[thread]; g != nil {
			in.News++
			out = append(out, Entry{Heading: "Messages that could not be answered:", ID: "message failed " + thread, About: g.latest.ID,
				Text: fmt.Sprintf("%s: %s, the latest on %s (%s): %s", OneLine(thread, 64), counted(g.count, "message"), s.Show(g.latest.Finished), g.latest.ID, OneLine(g.latest.Error, 300))})
		}
	}
	for _, thread := range order {
		if g := unsent[thread]; g != nil {
			in.News++
			n := g.latest.Notification
			out = append(out, Entry{Heading: "Answers that could not be sent:", ID: "message unsent " + thread, About: g.latest.ID,
				Text: fmt.Sprintf("%s: %s, the latest on %s (%s), through %s: %s\n  It is not sent again. What the model answered is in the task", OneLine(thread, 64), counted(g.count, "answer"), s.Show(n.At), g.latest.ID, OneLine(n.To, 64), OneLine(n.Error, 600))})
		}
	}
	return out
}

func counted(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// refusedNews tells of a thread with many refusals.
func (s *Store) refusedNews(th *Thread, since Seen, in *Inbox) []Entry {
	if th.State.RefusedRow < manyRefused || !th.State.LastRefused.After(since.At) {
		return nil
	}
	in.News++
	return []Entry{{Heading: "Threads with many messages from people or places that are not allowed:", ID: "refused " + th.Name, About: th.Main.ID,
		Text: fmt.Sprintf("%s (%s): %d were refused, the latest on %s. The model has seen none of them. What igor-server printed names some of the senders", th.Name, th.Main.ID, th.State.RefusedRow, s.Show(th.State.LastRefused))}}
}
