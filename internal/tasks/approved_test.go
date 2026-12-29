package tasks

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/plugin"
)

// code is a version of a plugin with one script.
func code(text string) plugin.Version {
	scripts := []plugin.Script{{Path: "plugins/p.bas", Text: text}}
	return plugin.Version{Fingerprint: plugin.FingerprintOf(scripts), Scripts: scripts}
}

func copies(t *testing.T, s *Store) int {
	t.Helper()
	entries, err := os.ReadDir(s.approvedDir())
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return len(entries)
}

func TestApprovedCodeIsKeptAsLongAsItIsNeeded(t *testing.T) {
	s := Open(t.TempDir())
	one, two := code("one \xff not text\n"), code("two\n")
	sch, err := s.AddSchedule(pluginWork("p", ""), Timing{Every: "1h"}, one, 5)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Approved(one.Fingerprint); !ok || got.File() != "plugins/p.bas" || got.Scripts[0].Text != one.Scripts[0].Text {
		t.Fatalf("kept %+v, %v", got, ok)
	}
	other, _ := s.AddSchedule(pluginWork("p", ""), Timing{Every: "2h"}, one, 5)

	// Approving another version replaces it, but not under a schedule that
	// still needs it.
	s.Resume(sch.ID, two)
	if copies(t, s) != 2 {
		t.Errorf("%d copies for two versions in use", copies(t, s))
	}
	s.Resume(other.ID, two)
	if _, ok := s.Approved(one.Fingerprint); ok || copies(t, s) != 1 {
		t.Error("a version nobody uses was kept")
	}
	s.Cancel(sch.ID)
	if copies(t, s) != 1 {
		t.Error("the other schedule still needs it")
	}
	s.Cancel(other.ID)
	if copies(t, s) != 0 {
		t.Error("kept after the last schedule was removed")
	}

	// A one-off keeps its copy if it fails, until its record goes.
	once, _ := s.AddOnce(pluginWork("p", ""), time.Now(), one, 5)
	setStatus(t, s, once.ID, Failed)
	s.Prune(10)
	if copies(t, s) != 1 {
		t.Error("the copy of a one-off that failed should stay")
	}
	setStatus(t, s, once.ID, Done)
	s.Prune(10)
	if copies(t, s) != 0 {
		t.Error("the copy of a one-off that succeeded is not needed")
	}
}

func TestACopyThatDoesNotMatchIsNotUsed(t *testing.T) {
	s := Open(t.TempDir())
	v := code("one\n")
	sch, _ := s.AddSchedule(pluginWork("p", ""), Timing{Every: "1h"}, v, 5)
	path := s.ApprovedPath(v.Fingerprint)
	good, _ := os.ReadFile(path)
	for _, bad := range []string{"", "{", "{}", strings.Replace(string(good), "b25lCg==", "dHdvCg==", 1)} {
		os.WriteFile(path, []byte(bad), 0o600)
		if got, ok := s.Approved(v.Fingerprint); ok {
			t.Errorf("%q was taken for the approved version: %+v", bad, got)
		}
	}
	// Approving it again puts that right, as would be needed had the server
	// stopped in the middle.
	s.Resume(sch.ID, v)
	if _, ok := s.Approved(v.Fingerprint); !ok {
		t.Error("a damaged copy was not replaced")
	}

	// A fingerprint edited by hand cannot lead anywhere else.
	for _, name := range []string{"", "builtin", "../schedules/" + sch.ID, "0123"} {
		if _, ok := s.Approved(name); ok {
			t.Errorf("found something for %q", name)
		}
	}
	// Too large to keep, or not what it says: approved all the same.
	big := code(strings.Repeat("x", maxCopy+1))
	wrong := plugin.Version{Fingerprint: "0123456789abcdef", Scripts: v.Scripts}
	for _, v := range []plugin.Version{big, wrong} {
		sch, err := s.AddSchedule(pluginWork("p", ""), Timing{Every: "1h"}, v, 5)
		if _, ok := s.Approved(v.Fingerprint); err != nil || ok || sch.Fingerprint != v.Fingerprint {
			t.Errorf("%v, copy %v", err, ok)
		}
	}
}
