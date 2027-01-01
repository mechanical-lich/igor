// Package chat saves conversations to disk so they can be picked up later.
//
// Each conversation is one JSON file in the chats folder of igor's home,
// named by the time it started. It is rewritten after every completed turn,
// so a crash or Ctrl-D loses at most the turn in progress. The folder is
// outside the workspace: plugins cannot read or change saved chats.
package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/sessionlog"
)

// Chat is one saved conversation.
type Chat struct {
	ID      string    `json:"id"`
	Started time.Time `json:"started"`
	Updated time.Time `json:"updated"`
	Model   string    `json:"model"`
	// Profile is the model profile the chat used last, and Server the address
	// of the model server that has been sent the conversation.
	Profile string `json:"profile,omitempty"`
	Server  string `json:"server,omitempty"`
	// Role is the role the chat is in, or empty for the default one.
	Role string `json:"role,omitempty"`
	// Conversation is set if this is not a chat of the user's, but one with somebody who
	// writes through a thread: it tells theirs from others, as the thread's plugin does.
	Conversation string `json:"conversation,omitempty"`
	// Rule is the rule of the thread that it goes by. Each has conversations of its own.
	Rule string `json:"rule,omitempty"`
	// Title is the start of the first thing the user said.
	Title    string        `json:"title"`
	Messages []llm.Message `json:"messages"`
}

// Turns is how many times the user has spoken.
func (c *Chat) Turns() int {
	n := 0
	for _, m := range c.Messages {
		if m.Role == llm.RoleUser {
			n++
		}
	}
	return n
}

// Store reads and writes the chats in one folder.
type Store struct {
	dir string
	of  string // the thread whose conversations these are, or empty
	now func() time.Time

	// summaries remembers what Summaries read, by id, so that a screen
	// refreshed every second does not read every conversation each time.
	mu        sync.Mutex
	summaries map[string]cachedSummary
}

// Summary is what a list of chats shows of each one.
type Summary struct {
	ID, Title string
	Updated   time.Time
	Turns     int
	// Conversation and Rule are those of the Chat.
	Conversation, Rule string
}

type cachedSummary struct {
	Summary
	modified time.Time
	size     int64
}

// Open returns a store for dir. The folder is created on first save.
func Open(dir string) *Store { return &Store{dir: dir, now: time.Now} }

// OpenThread returns the store for the conversations of a thread. They are kept like the
// user's own chats, in a folder of their own.
func OpenThread(dir, thread string) *Store { return &Store{dir: dir, of: thread, now: time.Now} }

// SetClock replaces the store's source of the current time.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// LogID is what the session logs of a chat call it. Two chats in different folders can have
// the same id.
func (s *Store) LogID(id string) string {
	if s.of == "" {
		return id
	}
	return s.of + "/" + id
}

// Current returns the chat that was used last in a conversation by a rule, or nil if there
// is none.
func (s *Store) Current(rule, conversation string) (*Chat, error) {
	all, err := s.Summaries()
	if err != nil {
		return nil, err
	}
	var last *Summary
	for i, one := range all {
		if one.Rule == rule && one.Conversation == conversation && (last == nil || one.Updated.Equal(last.Updated) && one.ID > last.ID) {
			last = &all[i]
		}
	}
	if last == nil {
		return nil, nil
	}
	return s.Load(last.ID)
}

// Keep deletes those used longest ago, with their logs, until there are no more than most.
func (s *Store) Keep(most int, logDir string) error {
	all, err := s.Summaries()
	if err != nil || len(all) <= most {
		return err
	}
	var failed error
	for _, one := range all[most:] {
		if _, err := s.Delete(one.ID, logDir); err != nil {
			failed = err
		}
	}
	return failed
}

var idRE = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}(-[0-9]+)?$`)

// New starts a chat with an id no existing chat has.
func (s *Store) New(model string) *Chat {
	now := s.now()
	base := now.Format("20060102-150405")
	id := base
	for n := 2; ; n++ {
		if _, err := os.Stat(s.path(id)); errors.Is(err, fs.ErrNotExist) {
			break
		}
		id = fmt.Sprintf("%s-%d", base, n)
	}
	return &Chat{ID: id, Started: now, Model: model}
}

func (s *Store) path(id string) string { return filepath.Join(s.dir, id+".json") }

// Save writes the chat with the given messages. The file is replaced in one
// step, so a reader never sees a half-written chat.
func (s *Store) Save(c *Chat, messages []llm.Message) error {
	c.Messages = messages
	c.Updated = s.now()
	if c.Title == "" {
		for _, m := range messages {
			if m.Role == llm.RoleUser {
				c.Title = clip(strings.Join(strings.Fields(m.Content), " "), 80)
				break
			}
		}
	}

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create chats folder: %w", err)
	}
	data, err := json.MarshalIndent(c, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".saving-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once the rename has happened
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path(c.ID))
}

// checkID keeps an id that is really a path from reaching any other file.
func checkID(id string) error {
	if !idRE.MatchString(id) {
		return fmt.Errorf("%q is not a chat id; ids look like 20261224-093015", id)
	}
	return nil
}

// Delete removes a saved chat and the session logs in logDir that belong to
// it, which hold the same conversation in full. It returns how many logs were
// removed. logDir may be "" if there are none. A damaged chat can be deleted
// too.
func (s *Store) Delete(id, logDir string) (logs int, err error) {
	if err := checkID(id); err != nil {
		return 0, err
	}
	if _, err := os.Stat(s.path(id)); errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("no saved chat with id %s", id)
	} else if err != nil {
		return 0, err
	}
	// The logs go first. If one cannot be removed the chat is still listed,
	// so the user can see that it is not all gone and try again.
	if logDir != "" {
		if logs, err = sessionlog.RemoveChat(logDir, s.LogID(id)); err != nil {
			return logs, fmt.Errorf("remove the logs of chat %s: %w", id, err)
		}
	}
	return logs, os.Remove(s.path(id))
}

// Load reads one chat by id.
func (s *Store) Load(id string) (*Chat, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(s.path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no saved chat with id %s", id)
	}
	if err != nil {
		return nil, err
	}
	var c Chat
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("chat %s is damaged: %w", id, err)
	}
	c.ID = id // the file's name is what counts, or saving would write another file
	return &c, nil
}

// Summaries describes every saved chat, most recently used first. Chats that
// cannot be read are skipped. Only files that changed since the last call are
// read.
func (s *Store) Summaries() ([]Summary, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	known := map[string]cachedSummary{}
	var all []Summary
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idRE.MatchString(id) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // deleted a moment ago
		}
		c, ok := s.summaries[id]
		if !ok || !c.modified.Equal(info.ModTime()) || c.size != info.Size() {
			full, err := s.Load(id)
			if err != nil {
				continue
			}
			// The file's name is what opens it, whatever a hand-edited file says.
			c = cachedSummary{Summary{ID: id, Title: full.Title, Updated: full.Updated, Turns: full.Turns(), Conversation: full.Conversation, Rule: full.Rule}, info.ModTime(), info.Size()}
		}
		known[id] = c
		all = append(all, c.Summary)
	}
	s.summaries = known
	sort.SliceStable(all, func(a, b int) bool { return all[a].Updated.After(all[b].Updated) })
	return all, nil
}

// List returns every saved chat in full, most recently used first.
func (s *Store) List() ([]*Chat, error) {
	all, err := s.Summaries()
	if err != nil {
		return nil, err
	}
	var chats []*Chat
	for _, summary := range all {
		if c, err := s.Load(summary.ID); err == nil {
			chats = append(chats, c)
		}
	}
	return chats, nil
}

// Latest returns the most recently used chat, or nil if there are none.
func (s *Store) Latest() (*Chat, error) {
	chats, err := s.Summaries()
	if err != nil || len(chats) == 0 {
		return nil, err
	}
	return s.Load(chats[0].ID)
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "..."
}
