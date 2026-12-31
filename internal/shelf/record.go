package shelf

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/filelock"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// Record is what igor remembers of something it installed. The records are in one
// file in the home folder, where neither a plugin nor a tool of the model can reach
// them.
type Record struct {
	Kind    Kind   `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	// Source is the name of the source in the config that it came from, or empty if it
	// was installed from an address.
	Source     string `json:"source,omitempty"`
	Repository string `json:"repository"`
	// Indexed is false if it was installed from its folder, without a list.
	Indexed bool `json:"indexed"`
	// From is where its files were fetched.
	From string `json:"from"`
	// Files are the fingerprints as installed, by path in the workspace.
	Files     map[string]string `json:"files"`
	Installed time.Time         `json:"installed"`
}

type records struct {
	Items []Record `json:"items"`
}

func (r *records) find(kind Kind, name string) *Record {
	for i := range r.Items {
		if r.Items[i].Kind == kind && r.Items[i].Name == name {
			return &r.Items[i]
		}
	}
	return nil
}

func (r *records) without(kind Kind, name string) {
	r.Items = slices.DeleteFunc(r.Items, func(rec Record) bool { return rec.Kind == kind && rec.Name == name })
}

func (r *records) put(rec Record) {
	r.without(rec.Kind, rec.Name)
	r.Items = append(r.Items, rec)
	slices.SortFunc(r.Items, func(a, b Record) int { return strings.Compare(string(a.Kind)+a.Name, string(b.Kind)+b.Name) })
}

func (s *Shelf) recordPath() string { return filepath.Join(s.cfg.SourceDir(), "installed.json") }

func (s *Shelf) records() (*records, error) {
	var r records
	data, err := os.ReadFile(s.recordPath())
	if errors.Is(err, fs.ErrNotExist) {
		return &r, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	if err != nil {
		return nil, fmt.Errorf("the record of what was installed, %s, cannot be read: %w", s.recordPath(), err)
	}
	return &r, nil
}

func (s *Shelf) lock() (release func(), err error) {
	l, err := filelock.Acquire(filepath.Join(s.cfg.SourceDir(), ".lock"))
	if errors.Is(err, filelock.ErrUnsupported) {
		return func() {}, nil
	}
	if err != nil {
		return nil, err
	}
	return func() { l.Release() }, nil
}

// save writes a file of igor's own in one step.
func save(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetIndent("", " ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".saving-*") // only the user can read it
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data.Bytes())
	if closed := tmp.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// changedFiles lists the files of an item that are not as they were installed.
func (rec *Record) changedFiles(sb *sandbox.Sandbox) (edited, gone []string) {
	for _, path := range slices.Sorted(maps.Keys(rec.Files)) {
		text, err := sb.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			gone = append(gone, path)
		} else if err != nil || sum(text) != rec.Files[path] {
			edited = append(edited, path)
		}
	}
	return edited, gone
}

func versionText(version string) string {
	if version == "" {
		return "(no version)"
	}
	return version
}

// Installed lists what igor installed, and what has become of it.
func (s *Shelf) Installed(sb *sandbox.Sandbox) (string, error) {
	r, err := s.records()
	if err != nil {
		return "", err
	}
	if len(r.Items) == 0 {
		return "igor has not installed any plugin or library.\n", nil
	}
	var b strings.Builder
	for _, rec := range r.Items {
		fmt.Fprintf(&b, "%s %s, a %s\n    from %s, on %s\n", rec.Name, versionText(rec.Version), rec.Kind, rec.where(), rec.Installed.Local().Format("2006-01-02 15:04"))
		edited, gone := rec.changedFiles(sb)
		if len(edited) > 0 {
			b.WriteString("    EDITED since it was installed: " + strings.Join(edited, ", ") + "\n")
		}
		if len(gone) > 0 {
			b.WriteString("    REMOVED since it was installed: " + strings.Join(gone, ", ") + "\n")
		}
	}
	return b.String(), nil
}

func (rec *Record) where() string {
	if rec.Source != "" {
		return tasks.OneLine(rec.Source+", "+rec.Repository, 500)
	}
	return tasks.OneLine(rec.Repository, 500)
}
