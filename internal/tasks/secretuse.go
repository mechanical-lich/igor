package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/plugin"
)

// SecretUse is one version of a plugin and what the user has said about it using
// secrets. The records are in one file, which can be read and edited by hand: to
// take an approval back, delete its entry.
type SecretUse struct {
	Plugin      string   `json:"plugin"`
	Fingerprint string   `json:"fingerprint"` // of the version
	Secrets     []string `json:"secrets"`
	// Approved is when that was allowed. It is zero if a run was refused because
	// there was nobody to ask, and that has not been dealt with yet.
	Approved time.Time `json:"approved,omitzero"`
	// Automatic is set if that was because of tasks.auto_approve.
	Automatic bool `json:"automatic,omitempty"`
	// Refused is when the latest such run was refused, and TaskID the task it
	// was in, if it was in one.
	Refused time.Time `json:"refused,omitzero"`
	TaskID  string    `json:"task_id,omitempty"`
}

func (s *Store) secretUsesPath() string { return filepath.Join(s.dir, "secret-uses.json") }

func (s *Store) secretUses() ([]SecretUse, error) {
	data, err := os.ReadFile(s.secretUsesPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var all []SecretUse
	if err == nil {
		err = json.Unmarshal(data, &all)
	}
	if err != nil {
		return nil, fmt.Errorf("the record of which plugins may use secrets cannot be read: %w", err)
	}
	return all, nil
}

func (s *Store) changeSecretUses(change func(all []SecretUse) []SecretUse) error {
	release, err := s.lock()
	if err != nil {
		return err
	}
	defer release()
	all, err := s.secretUses()
	if err != nil {
		return err
	}
	if err := writeFile(s.secretUsesPath(), change(all)); err != nil {
		return err
	}
	s.dropCopies()
	return nil
}

// MayUseSecrets reports whether a version of a plugin has been approved for these
// secrets.
func (s *Store) MayUseSecrets(fingerprint string, names []string) (bool, error) {
	all, err := s.secretUses()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(all, func(u SecretUse) bool {
		return u.Fingerprint == fingerprint && !u.Approved.IsZero() &&
			!slices.ContainsFunc(names, func(name string) bool { return !slices.Contains(u.Secrets, name) })
	}), nil
}

// ApproveSecrets records that a version of a plugin may use these secrets, and
// keeps a copy of it, to show what is different when it changes.
func (s *Store) ApproveSecrets(name string, v plugin.Version, secrets []string, automatic bool) error {
	return s.changeSecretUses(func(all []SecretUse) []SecretUse {
		_ = s.KeepApproved(v) // without one there is less to show later, and that is all
		all = without(all, name, v.Fingerprint)
		return append(all, SecretUse{Plugin: name, Fingerprint: v.Fingerprint, Secrets: secrets, Approved: s.now(), Automatic: automatic})
	})
}

// WaitForApproval records that a plugin could not run because nobody was there to
// approve that it uses secrets. The inbox tells the user.
func (s *Store) WaitForApproval(name, fingerprint string, secrets []string, taskID string) error {
	return s.changeSecretUses(func(all []SecretUse) []SecretUse {
		all = without(all, name, fingerprint)
		return append(all, SecretUse{Plugin: name, Fingerprint: fingerprint, Secrets: secrets, Refused: s.now(), TaskID: taskID})
	})
}

// StopWaiting forgets that a plugin waits for approval, once the user has said no
// or it is gone.
func (s *Store) StopWaiting(name string) error {
	if all, err := s.secretUses(); err != nil || len(without(all, name, "")) == len(all) {
		return err
	}
	return s.changeSecretUses(func(all []SecretUse) []SecretUse { return without(all, name, "") })
}

// without leaves out what is known of one version, and any version of the plugin
// that is still waiting: only the latest matters. Versions approved earlier stay,
// as one of them may be put back.
func without(all []SecretUse, name, fingerprint string) []SecretUse {
	return slices.DeleteFunc(slices.Clone(all), func(u SecretUse) bool {
		return u.Fingerprint == fingerprint || u.Plugin == name && u.Approved.IsZero()
	})
}

// LastSecretUse returns the version of a plugin that the user approved last.
// Those that were accepted automatically do not count: the user has not seen them.
func (s *Store) LastSecretUse(name string) (last SecretUse, ok bool) {
	all, _ := s.secretUses()
	for _, u := range all {
		if u.Plugin == name && !u.Automatic && !u.Approved.IsZero() && !u.Approved.Before(last.Approved) {
			last, ok = u, true
		}
	}
	return last, ok
}

// latestSecretUses returns the fingerprints of which a copy is wanted.
func (s *Store) latestSecretUses() []string {
	all, _ := s.secretUses()
	var out []string
	for _, u := range all {
		if last, ok := s.LastSecretUse(u.Plugin); ok {
			out = append(out, last.Fingerprint)
		}
	}
	return out
}

// secretNews is the part of the inbox about plugins that use secrets.
func (s *Store) secretNews(since Seen, in *Inbox) (allowed, waiting []Entry) {
	all, err := s.secretUses()
	if err != nil {
		return nil, []Entry{{Heading: "A file that needs attention:", ID: "secret uses", Text: OneLine(err.Error(), 300)}}
	}
	for _, u := range all {
		name, names := OneLine(u.Plugin, 64), OneLine(strings.Join(u.Secrets, ", "), 200)
		switch {
		case u.Approved.IsZero():
			in.Unapproved++
			if u.Refused.After(since.At) {
				in.News++
				in.NewUnapproved++
			}
			run := "a run"
			if u.TaskID != "" {
				run = "a run in task " + OneLine(u.TaskID, 40)
			}
			waiting = append(waiting, Entry{
				Heading: "Plugins that need your approval to use a secret, and will not run until then:",
				ID:      "secret " + u.Plugin, About: u.TaskID, Approve: u.Plugin,
				Text: fmt.Sprintf("%s: uses %s; %s was refused on %s\n  To look at it and decide: igor -approve %s, or press Enter on this in the Inbox view", name, names, run, s.Show(u.Refused), name),
			})
		case u.Automatic && u.Approved.After(since.At):
			in.News++
			allowed = append(allowed, Entry{
				Heading: "Plugins that were allowed to use a secret automatically:",
				ID:      "allowed " + u.Fingerprint,
				Text:    fmt.Sprintf("%s: may use %s since %s", name, names, s.Show(u.Approved)),
			})
		}
	}
	return allowed, waiting
}
