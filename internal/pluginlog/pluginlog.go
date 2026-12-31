// Package pluginlog keeps the lines that plugins log, in one file for each
// plugin. They are for the user: unlike what a plugin prints, the model does not
// see them.
package pluginlog

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/filelock"
)

const (
	// maxFile is how large a log may get. The oldest lines go first.
	maxFile = 512 << 10
	// keep is how much is left when that happens, so that it does not happen
	// again on the next line.
	keep = maxFile * 3 / 4
	// maxEntry is how much of one entry is kept.
	maxEntry = 10_000
)

var nameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Path is where the log of a plugin is.
func Path(dir, plugin string) string { return filepath.Join(dir, plugin+".log") }

// Append adds an entry to a plugin's log. A chat and igor-server may do so at the
// same time.
func Append(dir, plugin, text string, now time.Time) error {
	if !nameRE.MatchString(plugin) {
		return fmt.Errorf("%q cannot have a log", plugin)
	}
	if len(text) > maxEntry {
		text = strings.ToValidUTF8(text[:maxEntry], "") + "... (cut off)"
	}
	text = strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	// Later lines are set in, so that they cannot pass for entries.
	line := now.Format(time.RFC3339) + "  " + strings.ReplaceAll(text, "\n", "\n    ") + "\n"

	lock, err := filelock.Acquire(filepath.Join(dir, ".lock"))
	if err != nil && !errors.Is(err, filelock.ErrUnsupported) {
		return hidePath(err)
	}
	if lock != nil {
		defer lock.Release()
	}
	return hidePath(add(Path(dir, plugin), line))
}

func add(path, line string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(line)
	info, statErr := f.Stat()
	if err = errors.Join(err, statErr, f.Close()); err != nil || info.Size() <= maxFile {
		return err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data = data[max(0, len(data)-keep):]
	// On to the start of an entry. One that is cut in two would have no time.
	for {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			break
		}
		data = data[end+1:]
		if len(data) == 0 || data[0] != ' ' {
			break
		}
	}
	tmp := path + ".saving"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// hidePath keeps the folders of the host from the plugin that is told of this.
func hidePath(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

// Read returns the log of a plugin, or "" if it has not logged anything.
func Read(dir, plugin string) (string, error) {
	if !nameRE.MatchString(plugin) {
		return "", fmt.Errorf("%q is not the name of a plugin", plugin)
	}
	data, err := os.ReadFile(Path(dir, plugin))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}
