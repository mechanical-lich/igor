package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOnlyOneHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home", "server.lock")
	if Held(path) {
		t.Error("a lock nobody has taken is not held")
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("asking should not create the file")
	}

	first, err := TryAcquire(path)
	if errors.Is(err, ErrUnsupported) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !Held(path) {
		t.Error("the lock should show as held")
	}
	if _, err := TryAcquire(path); !errors.Is(err, ErrHeld) {
		t.Errorf("a second holder should be refused, got %v", err)
	}

	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	if Held(path) {
		t.Error("a released lock is not held, even though the file remains")
	}
	again, err := TryAcquire(path)
	if err != nil {
		t.Fatalf("a released lock can be taken again: %v", err)
	}
	again.Release()
}
