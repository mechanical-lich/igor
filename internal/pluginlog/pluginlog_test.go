package pluginlog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

func TestAppend(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs", "plugins")
	if text, err := Read(dir, "a"); text != "" || err != nil {
		t.Errorf("before the first: %q, %v", text, err)
	}
	for _, text := range []string{"one", "two\nand more\n"} {
		if err := Append(dir, "a", text, now); err != nil {
			t.Fatal(err)
		}
	}
	Append(dir, "b", "other", now)
	const want = "2026-12-24T09:00:00Z  one\n2026-12-24T09:00:00Z  two\n    and more\n"
	if got, err := Read(dir, "a"); got != want || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	if info, _ := os.Stat(Path(dir, "a")); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	for _, name := range []string{"../a", "", "a/b"} {
		if Append(dir, name, "x", now) == nil {
			t.Errorf("wrote to %q", name)
		}
		if _, err := Read(dir, name); err == nil {
			t.Errorf("read %q", name)
		}
	}
}

func TestCapDropsTheOldest(t *testing.T) {
	dir := t.TempDir()
	const last = 700
	for i := range last {
		if err := Append(dir, "a", fmt.Sprintf("entry %d\n%s", i, strings.Repeat("x", 1000)), now); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := Read(dir, "a")
	if len(got) > maxFile || len(got) < keep/2 {
		t.Errorf("%d bytes", len(got))
	}
	if !strings.HasPrefix(got, "2026-12-24T09:00:00Z  entry ") || strings.Contains(got, "entry 0\n") || !strings.Contains(got, fmt.Sprintf("entry %d\n", last-1)) {
		t.Errorf("begins %q", got[:60])
	}
	Append(dir, "b", strings.Repeat("é", maxEntry), now)
	if got, _ := Read(dir, "b"); len(got) > maxEntry+100 || !strings.Contains(got, "cut off") {
		t.Errorf("%d bytes", len(got))
	}
}

func TestTwoAtOnce(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 25 {
				Append(dir, "a", "line", now)
			}
		})
	}
	wg.Wait()
	if got, _ := Read(dir, "a"); strings.Count(got, "Z  line\n") != 200 {
		t.Errorf("%d lines", strings.Count(got, "\n"))
	}
}
