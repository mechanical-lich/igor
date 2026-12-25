// Package sessionlog writes a record of one igor session to disk.
//
// Each session gets its own file of JSON Lines: one JSON object per line,
// each with a "time" and an "event" plus the event's own fields. The events
// are "session", "user", "assistant", "tool_result" and "error". Tool
// arguments and results are stored in full, so a plugin the model wrote and
// then overwrote can still be read back from the log.
package sessionlog

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Log is an open session log. Its methods are safe to call from several
// goroutines.
type Log struct {
	mu   sync.Mutex
	file *os.File
	path string
}

// Create makes dir if needed and opens a new log file in it, named for the
// time the session started. The file is readable only by its owner, since it
// holds the whole conversation.
func Create(dir string) (*Log, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create log folder: %w", err)
	}

	stamp := time.Now().Format("20060102-150405")
	for attempt := 0; ; attempt++ {
		name := fmt.Sprintf("session-%s.jsonl", stamp)
		if attempt > 0 {
			name = fmt.Sprintf("session-%s-%d.jsonl", stamp, attempt)
		}
		path := filepath.Join(dir, name)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) && attempt < 100 {
			continue // another session started in the same second
		}
		if err != nil {
			return nil, fmt.Errorf("create session log: %w", err)
		}
		return &Log{file: file, path: path}, nil
	}
}

// Path returns where the log is being written.
func (l *Log) Path() string { return l.path }

// Record appends one event. Logging is best-effort: a failed write must not
// interrupt the conversation, so errors are dropped.
func (l *Log) Record(event string, fields map[string]any) {
	entry := make(map[string]any, len(fields)+2)
	for k, v := range fields {
		entry[k] = v
	}
	entry["time"] = time.Now().Format(time.RFC3339Nano)
	entry["event"] = event

	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.file.Write(append(line, '\n'))
}

// Close flushes and closes the log file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.file.Close()
}

// RemoveChat deletes the logs in dir that belong to the chat with the given id
// and returns how many there were. A chat has one for each time it was opened.
// The first record of a log says which chat it is; a log that does not say, such
// as that of a background task, is left alone.
func RemoveChat(dir, chatID string) (removed int, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var failed error
	for _, e := range entries {
		if match, _ := filepath.Match("session-*.jsonl", e.Name()); !match || !e.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if chatID == "" || chatOf(path) != chatID {
			continue
		}
		if err := os.Remove(path); err != nil {
			failed = err
			continue
		}
		removed++
	}
	return removed, failed
}

// chatOf returns the id of the chat a log belongs to, or "".
func chatOf(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	line, err := bufio.NewReader(file).ReadBytes('\n')
	if err != nil {
		return ""
	}
	var first struct {
		Event string `json:"event"`
		Chat  string `json:"chat"`
	}
	if json.Unmarshal(line, &first) != nil || first.Event != "session" {
		return ""
	}
	return first.Chat
}
