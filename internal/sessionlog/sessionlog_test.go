package sessionlog

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLogWritesOneJSONObjectPerLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	log, err := Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Create(dir) // same second: must get its own file
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if second.Path() == log.Path() {
		t.Fatal("two sessions share a log file")
	}

	log.Record("user", map[string]any{"text": "line one\nline two"})
	log.Record("tool_result", map[string]any{"name": "read_file", "failed": true})
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(log.Path())
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("log file mode is %o, want 600", perm)
	}

	file, _ := os.Open(log.Path())
	defer file.Close()
	var entries []map[string]any
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var entry map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatalf("line is not JSON: %s", scanner.Text())
		}
		entries = append(entries, entry)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if entries[0]["event"] != "user" || entries[0]["text"] != "line one\nline two" || entries[0]["time"] == nil {
		t.Errorf("unexpected first entry %v", entries[0])
	}
	if entries[1]["failed"] != true {
		t.Errorf("unexpected second entry %v", entries[1])
	}
}
