package notes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddListRemove(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home", "notes.md")
	store := Open(path)

	if notes, err := store.List(); err != nil || len(notes) != 0 || store.Prompt() != "" {
		t.Fatalf("no file should mean no notes: %v, %v", notes, err)
	}

	if err := store.Add("Reports go in\n the reports/ folder"); err != nil {
		t.Fatal(err)
	}
	if err := store.Add("The sales CSV uses semicolons"); err != nil {
		t.Fatal(err)
	}
	notes, _ := store.List()
	if len(notes) != 2 || !strings.HasPrefix(notes[0], "Reports go in the reports/ folder (noted 20") {
		t.Fatalf("unexpected notes: %q", notes)
	}

	prompt := store.Prompt()
	if !strings.Contains(prompt, "Reports go in the reports/ folder") || !strings.Contains(prompt, "semicolons") {
		t.Errorf("notes missing from the prompt section: %s", prompt)
	}

	// The file is readable by a person and private.
	data, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(data), "# Notes") || strings.Count(string(data), "\n- ") != 2 {
		t.Errorf("unexpected file contents:\n%s", data)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("notes file mode is %o, want 600", info.Mode().Perm())
	}

	removed, err := store.Remove("SEMICOLONS")
	if err != nil || !strings.Contains(removed, "sales CSV") {
		t.Fatalf("Remove: %q, %v", removed, err)
	}
	if notes, _ := store.List(); len(notes) != 1 || !strings.Contains(notes[0], "Reports") {
		t.Errorf("after removing one note: %q", notes)
	}
}

func TestRemoveNeedsExactlyOneMatch(t *testing.T) {
	store := Open(filepath.Join(t.TempDir(), "notes.md"))
	store.Add("The weekly report is due Friday")
	store.Add("The monthly report is due on the 1st")

	if _, err := store.Remove("report"); err == nil || !strings.Contains(err.Error(), "2 notes contain") {
		t.Errorf("an ambiguous match should be refused and list the candidates, got %v", err)
	}
	if _, err := store.Remove("yearly"); err == nil || !strings.Contains(err.Error(), "no note contains") {
		t.Errorf("no match should be reported, got %v", err)
	}
	if _, err := store.Remove("  "); err == nil {
		t.Error("an empty search should be refused")
	}
	if notes, _ := store.List(); len(notes) != 2 {
		t.Errorf("nothing should have been removed, have %d notes", len(notes))
	}
}

func TestLimitsAndHandEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.md")
	store := Open(path)

	if err := store.Add("   "); err == nil {
		t.Error("an empty note should be refused")
	}
	if err := store.Add(strings.Repeat("x", MaxNote+1)); err == nil {
		t.Error("an over-long note should be refused")
	}
	for i := 0; ; i++ {
		if err := store.Add(strings.Repeat("y", MaxNote-20)); err != nil {
			if !strings.Contains(err.Error(), "full") {
				t.Fatalf("unexpected error: %v", err)
			}
			break
		}
		if i > 100 {
			t.Fatal("the total size limit was never enforced")
		}
	}

	// A file the user edited by hand, with stray text, still reads sensibly.
	os.WriteFile(path, []byte("# Notes\n\nsome prose\n- keep me\n\n-  and me  \n-\nnot a note\n"), 0o600)
	notes, err := store.List()
	if err != nil || len(notes) != 2 || notes[0] != "keep me" || notes[1] != "and me" {
		t.Errorf("hand-edited file read as %q, %v", notes, err)
	}
}
