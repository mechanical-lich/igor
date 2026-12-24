// Package sessionlog writes a record of one igor session to disk.
//
// Each session gets its own file of JSON Lines: one JSON object per line,
// each with a "time" and an "event" plus the event's own fields. The events
// are "session", "user", "assistant", "tool_result" and "error". Tool
// arguments and results are stored in full, so a plugin the model wrote and
// then overwrote can still be read back from the log.
package sessionlog

import (
	"encoding/json"
	"fmt"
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
