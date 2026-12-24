// Package filelock provides advisory locks on files, which igor and
// igor-server use to stay out of each other's way.
//
// The operating system holds the lock for as long as the process lives, so
// one is never left behind by a crash. That is why a lock file is not simply
// created and deleted, and why it is never removed once made: deleting it
// would let two processes hold locks on two different files of the same name.
package filelock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrHeld means another process has the lock.
var ErrHeld = errors.New("the lock is held by another process")

// ErrUnsupported means igor does not know how to lock files on this system.
var ErrUnsupported = errors.New("file locking is not supported on this operating system")

// Lock is a held lock.
type Lock struct{ file *os.File }

func open(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
}

// TryAcquire takes the lock, or returns ErrHeld if another process has it.
// It keeps trying for a moment first, because Held takes the lock for an
// instant and must not be mistaken for a real owner.
func TryAcquire(path string) (*Lock, error) {
	file, err := open(path)
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		err = lock(file, true, false)
		if !errors.Is(err, ErrHeld) || attempt == 5 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return &Lock{file}, nil
}

// Acquire takes the lock, waiting for as long as another process has it.
func Acquire(path string) (*Lock, error) {
	file, err := open(path)
	if err != nil {
		return nil, err
	}
	if err := lock(file, true, true); err != nil {
		file.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return &Lock{file}, nil
}

// Release gives the lock up.
func (l *Lock) Release() error { return l.file.Close() }

// Held reports whether some process has the lock at path.
func Held(path string) bool {
	file, err := os.Open(path) // not created: no file means nobody has locked it
	if err != nil {
		return false
	}
	defer file.Close()
	// A shared lock, so that two processes asking at once do not see each other.
	return errors.Is(lock(file, false, false), ErrHeld)
}
