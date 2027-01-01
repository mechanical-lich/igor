package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

// leftovers returns the names in a folder on disk that igor uses while saving.
func leftovers(t *testing.T, dir string) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if isSaving(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestReadersNeverSeeHalfAFile(t *testing.T) {
	f, parent := newSandbox(t, nil)
	dir := filepath.Join(parent, "workspace", "plugins")
	texts := []any{strings.Repeat("a", 600_000), strings.Repeat("b", 400_000)}
	if _, err := f["file_write"]("plugins/x.bas", texts[0]); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { // another program
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if data, err := os.ReadFile(filepath.Join(dir, "x.bas")); err != nil || string(data) != texts[0] && string(data) != texts[1] {
				t.Errorf("read %d bytes, %v", len(data), err)
				return
			}
		}
	}()
	go func() { // another script
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if names, err := f["file_list"]("plugins"); err != nil || len(names.([]any)) != 1 {
				t.Errorf("listed %v, %v", names, err)
				return
			}
		}
	}()
	for i := range 200 {
		if _, err := f["file_write"]("plugins/x.bas", texts[i%2]); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	readers.Wait()
	if left := leftovers(t, dir); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestFailedWriteLeavesTheOldFileAndNothingElse(t *testing.T) {
	f, parent := newSandbox(t, nil)
	dir := filepath.Join(parent, "workspace")
	f["file_write"]("a.txt", "old")
	defer func(was func(*os.Root, string, string) error) { rename = was }(rename)
	rename = func(*os.Root, string, string) error {
		if len(leftovers(t, dir)) != 1 {
			t.Error("the new text should have been written to a file of its own first")
		}
		return errors.New("no luck")
	}
	if _, err := f["file_write"]("a.txt", "new"); err == nil || !strings.Contains(err.Error(), "no luck") {
		t.Errorf("error: %v", err)
	}
	if got, _ := f["file_read"]("a.txt"); got != "old" {
		t.Errorf("the file holds %q", got)
	}
	if left := leftovers(t, dir); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestReplacingKeepsWhatTheUserSetUp(t *testing.T) {
	f, parent := newSandbox(t, nil)
	in := func(name string) string { return filepath.Join(parent, "workspace", name) }
	f["file_write"]("real/a.txt", "old")
	os.Chmod(in("real/a.txt"), 0o600)
	os.Symlink("real", in("folder"))
	os.Symlink("../real/a.txt", in("real/up.txt"))
	os.Symlink("folder/up.txt", in("link.txt")) // through two more links

	if _, err := f["file_write"]("link.txt", "new"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(in("link.txt")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Error("the link was replaced and not the file it leads to")
	}
	data, _ := os.ReadFile(in("real/a.txt"))
	info, err := os.Stat(in("real/a.txt"))
	if err != nil || string(data) != "new" || info.Mode().Perm() != 0o600 {
		t.Errorf("%q, %v, %v", data, info.Mode(), err)
	}

	if os.Getuid() != 0 { // root may write anything
		os.Chmod(in("real/a.txt"), 0o400)
		if _, err := f["file_write"]("real/a.txt", "newer"); err == nil {
			t.Error("a read-only file was replaced")
		}
	}
	if _, err := f["file_write"]("real", "x"); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Errorf("writing over a folder: %v", err)
	}
	os.Symlink("loop", in("loop"))
	if _, err := f["file_write"]("loop", "x"); err == nil {
		t.Error("a link to itself was followed")
	}
}

func TestAppendsFromTwoTasksAreAllKept(t *testing.T) {
	cfg := config.Default()
	cfg.Workspace = t.TempDir()
	var both sync.WaitGroup
	for _, mark := range []string{"a\n", "b\n"} {
		sb, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer sb.Close()
		both.Go(func() {
			for range 500 {
				if err := sb.writeFile("log.txt", mark, true); err != nil {
					t.Error(err)
				}
			}
		})
	}
	both.Wait()
	data, _ := os.ReadFile(filepath.Join(cfg.Workspace, "log.txt"))
	if a, b := strings.Count(string(data), "a\n"), strings.Count(string(data), "b\n"); a != 500 || b != 500 || len(data) != 2000 {
		t.Errorf("%d and %d lines in %d bytes", a, b, len(data))
	}
}

func TestScriptsCannotUseTheNamesOfFilesBeingSaved(t *testing.T) {
	f, parent := newSandbox(t, nil)
	name := savingPrefix + "X"
	full := filepath.Join(parent, "workspace", name)
	os.MkdirAll(filepath.Dir(full), 0o755)
	os.WriteFile(full, []byte("being saved"), 0o644)
	for _, p := range []string{name, "/" + name, "a/../" + name, strings.ToUpper(name), name + "/a.txt"} {
		for fn, args := range map[string][]any{
			"file_read": {p}, "file_write": {p, "x"}, "file_append": {p, "x"}, "file_delete": {p}, "file_list": {p}, "dir_create": {p},
		} {
			if _, err := f[fn](args...); err == nil || !strings.Contains(err.Error(), "reserved") {
				t.Errorf("%s(%q): %v", fn, p, err)
			}
		}
		if there, _ := f["file_exists"](p); there != false {
			t.Errorf("file_exists(%q) told", p)
		}
	}
	if data, _ := os.ReadFile(full); string(data) != "being saved" {
		t.Errorf("it now holds %q", data)
	}

	// One a killed program left behind is cleared away in time, or its folder
	// could never be deleted.
	f["file_list"]()
	if len(leftovers(t, filepath.Dir(full))) != 1 {
		t.Error("a file that may still be in use was removed")
	}
	old := time.Now().Add(-2 * abandonedAfter)
	os.Chtimes(full, old, old)
	if names, _ := f["file_list"](); len(names.([]any)) != 0 || len(leftovers(t, filepath.Dir(full))) != 0 {
		t.Errorf("still there, or listed: %v", names)
	}
}

func TestChangesAreRecognisedUnderAnyName(t *testing.T) {
	cfg := config.Default()
	cfg.Workspace = t.TempDir()
	sb, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	f := funcs{}
	sb.registerFiles(f)
	f["file_write"]("elsewhere/a.bas", "x")
	f["file_write"]("plugins/b.bas", "x")
	os.Symlink("../elsewhere/a.bas", filepath.Join(cfg.Workspace, "plugins", "a.bas"))

	var changed []string
	sb.OnChange(func(path string) { changed = append(changed, path) })
	for _, c := range []struct {
		do   func() (any, error)
		a, b bool // is it plugins/a.bas, plugins/b.bas
	}{
		{func() (any, error) { return f["file_write"]("elsewhere/a.bas", "y") }, true, false},
		{func() (any, error) { return f["file_append"]("/plugins/./a.bas", "y") }, true, false},
		{func() (any, error) { return f["file_write"]("plugins/B.BAS", "y") }, false, true},
		{func() (any, error) { return f["file_write"]("plugins/bb.bas", "y") }, false, false},
		{func() (any, error) { return f["file_delete"]("plugins/a.bas") }, true, false},
		{func() (any, error) { return f["file_delete"]("plugins\\b.bas") }, false, true},
	} {
		changed = nil
		if _, err := c.do(); err != nil {
			t.Fatal(err)
		}
		if len(changed) != 1 || sb.Same(changed[0], "plugins/a.bas") != c.a || sb.Same(changed[0], "plugins/b.bas") != c.b {
			t.Errorf("changed %q, want a %v, b %v", changed, c.a, c.b)
		}
	}
	changed = nil
	f["file_read"]("elsewhere/a.bas")
	f["file_list"]("plugins")
	f["dir_create"]("plugins/new")
	if len(changed) != 0 {
		t.Errorf("nothing was written, but it reported %q", changed)
	}
}

func TestAProtectedFolderCanOnlyBeRead(t *testing.T) {
	cfg := config.Default()
	cfg.Workspace = t.TempDir()
	sb, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	f := funcs{}
	sb.registerFiles(f)
	sb.Protect("plugins", "with this model")
	refused := func(fn string, args ...any) {
		t.Helper()
		if _, err := f[fn](args...); err == nil || !strings.Contains(err.Error(), "nothing in plugins may be changed") {
			t.Errorf("%s %v: %v", fn, args[0], err)
		}
	}
	refused("file_write", "plugins/a.bas", "x") // before the folder is there too
	if err := sb.WriteFile("plugins/lib/a.bas", "mine"); err != nil {
		t.Fatalf("igor itself may write: %v", err)
	}
	os.Symlink("plugins", filepath.Join(cfg.Workspace, "way"))
	os.Symlink("plugins/lib/a.bas", filepath.Join(cfg.Workspace, "link.txt"))
	for _, p := range []string{"plugins/lib/a.bas", "/plugins/b.bas", "x/../plugins/b.txt", "PLUGINS/b.bas", "way/b.bas", "link.txt", "plugins/new/b.bas"} {
		refused("file_write", p, "x")
		refused("file_append", p, "x")
	}
	refused("file_delete", "plugins/lib/a.bas")
	refused("file_delete", "plugins")
	refused("dir_create", "plugins/more")

	if got, err := f["file_read"]("plugins/lib/a.bas"); err != nil || got != "mine" {
		t.Errorf("reading: %v, %v", got, err)
	}
	for _, p := range []string{"story.txt", "plugins.txt", "pluginsx/a.bas", "notes/plugins/a.txt"} {
		if _, err := f["file_write"](p, "x"); err != nil {
			t.Errorf("%s is not in the folder: %v", p, err)
		}
	}
}
