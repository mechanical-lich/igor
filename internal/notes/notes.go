// Package notes keeps the short list of things the user has asked igor to
// remember between sessions.
//
// Notes live in one Markdown file in igor's home folder, one per line, so
// the user can read and edit them by hand. The file is outside the
// workspace: plugins cannot touch it, and the model can only change it
// through the remember and forget tools.
package notes

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// MaxNote is the longest single note, in characters.
	MaxNote = 500
	// MaxTotal caps the whole file. Notes are loaded into every session, so
	// an unbounded file would eat the model's context window.
	MaxTotal = 6000

	header = "# Notes\n\nThings the user asked igor to remember. One note per line; edit freely.\n\n"
)

// Store reads and writes the notes file.
type Store struct {
	path string
}

// Open returns a store for the file at path. The file is created on first use.
func Open(path string) *Store { return &Store{path: path} }

// List returns the notes, oldest first, without their list markers.
func (s *Store) List() ([]string, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var notes []string
	for _, line := range strings.Split(string(data), "\n") {
		if note, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok && strings.TrimSpace(note) != "" {
			notes = append(notes, strings.TrimSpace(note))
		}
	}
	return notes, nil
}

func (s *Store) write(notes []string) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString(header)
	for _, n := range notes {
		b.WriteString("- " + n + "\n")
	}
	return os.WriteFile(s.path, []byte(b.String()), 0o600)
}

// Add saves a note, stamped with today's date.
func (s *Store) Add(note string) error {
	note = strings.Join(strings.Fields(note), " ") // one line
	if note == "" {
		return errors.New("the note is empty")
	}
	if len(note) > MaxNote {
		return fmt.Errorf("the note is %d characters; keep notes under %d", len(note), MaxNote)
	}
	notes, err := s.List()
	if err != nil {
		return err
	}
	entry := fmt.Sprintf("%s (noted %s)", note, time.Now().Format("2006-01-02"))
	total := len(entry)
	for _, n := range notes {
		total += len(n)
	}
	if total > MaxTotal {
		return fmt.Errorf("the notes are full (%d characters at most); ask the user which older notes to forget first", MaxTotal)
	}
	return s.write(append(notes, entry))
}

// Remove deletes the one note containing text, ignoring case. It refuses if
// no note or more than one matches, and says which, so nothing is removed
// by a loose match.
func (s *Store) Remove(text string) (removed string, err error) {
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "" {
		return "", errors.New("say which note to forget")
	}
	notes, err := s.List()
	if err != nil {
		return "", err
	}
	var matches []int
	for i, n := range notes {
		if strings.Contains(strings.ToLower(n), text) {
			matches = append(matches, i)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no note contains %q", text)
	case 1:
		i := matches[0]
		removed = notes[i]
		return removed, s.write(append(notes[:i:i], notes[i+1:]...))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d notes contain %q; be more specific:", len(matches), text)
	for _, i := range matches {
		b.WriteString("\n- " + notes[i])
	}
	return "", errors.New(b.String())
}

// Delete removes one note, given exactly as List returned it. Unlike Remove it
// can tell apart two notes when one contains the other, and it is for a user
// who picked the note from a list.
func (s *Store) Delete(note string) error {
	notes, err := s.List()
	if err != nil {
		return err
	}
	i := slices.Index(notes, note)
	if i < 0 {
		return errors.New("that note is no longer there")
	}
	return s.write(slices.Delete(notes, i, i+1))
}

// Prompt returns the notes as a section to add to the system prompt, or ""
// when there are none.
func (s *Store) Prompt() string {
	notes, err := s.List()
	if err != nil || len(notes) == 0 {
		return ""
	}
	return "# Notes from earlier sessions\n\nThe user asked you to remember these. Treat them as standing instructions and facts:\n- " +
		strings.Join(notes, "\n- ")
}
