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
	"time"

	"github.com/mechanical-lich/igor/internal/llm"
)

// Chat is one saved conversation.
type Chat struct {
	ID      string    `json:"id"`
	Started time.Time `json:"started"`
	Updated time.Time `json:"updated"`
	Model   string    `json:"model"`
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
}

// Open returns a store for dir. The folder is created on first save.
func Open(dir string) *Store { return &Store{dir: dir} }

var idRE = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}(-[0-9]+)?$`)

// New starts a chat with an id no existing chat has.
func (s *Store) New(model string) *Chat {
	now := time.Now()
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
	c.Updated = time.Now()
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

// Load reads one chat by id.
func (s *Store) Load(id string) (*Chat, error) {
	if !idRE.MatchString(id) {
		return nil, fmt.Errorf("%q is not a chat id; ids look like 20261224-093015", id)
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
	return &c, nil
}

// List returns every saved chat, most recently used first. Chats that cannot
// be read are skipped.
func (s *Store) List() ([]*Chat, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var chats []*Chat
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idRE.MatchString(id) {
			continue
		}
		if c, err := s.Load(id); err == nil {
			chats = append(chats, c)
		}
	}
	sort.Slice(chats, func(a, b int) bool { return chats[a].Updated.After(chats[b].Updated) })
	return chats, nil
}

// Latest returns the most recently used chat, or nil if there are none.
func (s *Store) Latest() (*Chat, error) {
	chats, err := s.List()
	if err != nil || len(chats) == 0 {
		return nil, err
	}
	return chats[0], nil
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
