package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/pluginlog"
	"github.com/mechanical-lich/igor/internal/secrets"
)

// Names of the functions that a script may have one of its own for, from before
// igor had them.
const (
	SecretFunc = "secret"
	LogFunc    = "log_write"
)

// caller is the plugin that is running.
type caller struct {
	plugin  string
	secrets []string // the ones it was approved for
}

type callerKey struct{}

// ForPlugin returns a context for a call to a plugin's run function, with the
// names of the secrets it may use. Without one, as while a plugin is loaded, a
// script gets no secrets and cannot log.
func ForPlugin(ctx context.Context, plugin string, secrets []string) context.Context {
	return context.WithValue(ctx, callerKey{}, caller{plugin, secrets})
}

func callerOf(ctx context.Context) (caller, bool) {
	c, ok := ctx.Value(callerKey{}).(caller)
	return c, ok
}

// maySecret returns why the plugin that is running may not use a secret.
func (s *Sandbox) maySecret(ctx context.Context, name string) (secrets.Secret, error) {
	c, ok := callerOf(ctx)
	if !ok {
		return secrets.Secret{}, errors.New("a secret can only be used while run is running, not in manifest() or outside the functions")
	}
	about, err := s.secrets.Get(name)
	if err != nil {
		return secrets.Secret{}, err
	}
	if !slices.Contains(c.secrets, name) {
		return secrets.Secret{}, fmt.Errorf("the name of the secret %q has to be written out in the code, as in secret(%q), so that igor can ask the user about it before the plugin runs", name, name)
	}
	return about, nil
}

// addToAddress adds a secret to an address as the query parameter the user named
// for it.
func (s *Sandbox) addToAddress(ctx context.Context, u *url.URL, name string) error {
	about, err := s.maySecret(ctx, name)
	if err != nil {
		return err
	}
	if about.Query == "" {
		return fmt.Errorf("the secret %s is not one that goes in the address, as it has no \"query\" in secrets.json. Use secret(%q) in a header instead", name, name)
	}
	if len(about.Hosts) == 0 {
		return fmt.Errorf("the secret %s has no list of hosts. igor adds a secret to an address only if the user has listed where it may go, under \"hosts\" in secrets.json", name)
	}
	if !about.Allows(u) {
		return fmt.Errorf("refused, because the secret %s may not be sent to %s. It may be sent to: %s. Only the user can change that", name, secrets.Place(u), about.SentTo())
	}
	if u.Query().Has(about.Query) {
		return fmt.Errorf("the address already has the parameter %s, which igor adds itself for the secret %s; leave it out", about.Query, name)
	}
	value, err := s.secrets.Value(name)
	if err != nil {
		return err
	}
	if u.RawQuery != "" && !strings.HasSuffix(u.RawQuery, "&") {
		u.RawQuery += "&"
	}
	u.RawQuery += about.Query + "=" + url.QueryEscape(value)
	return nil
}

// mayWrite refuses to put a secret in the workspace, where the model can read it.
// The text is not altered instead, as a file that is not what the script wrote
// would be a mistake that nobody notices.
func (s *Sandbox) mayWrite(op, path, content string) error {
	if found := s.secrets.Find(path, content); !found.None() {
		return fmt.Errorf("%s: refused, because it would put the secret %s in the workspace, where it can be read. Nothing was written", op, found.Names())
	}
	return nil
}

func (s *Sandbox) registerSecrets(r Registrar, ctx func() context.Context) {
	// secret(name) -> the value
	r.RegisterFunc(SecretFunc, func(args ...any) (any, error) {
		if err := wantArgs(SecretFunc, args, 1, 1); err != nil {
			return nil, err
		}
		name, err := wantString(SecretFunc, args[0])
		if err != nil {
			return nil, err
		}
		if _, err := s.maySecret(ctx(), name); err != nil {
			return nil, err
		}
		return s.secrets.Value(name)
	})

	// log_write(text) adds a line to the plugin's log, for the user to read.
	r.RegisterFunc(LogFunc, func(args ...any) (any, error) {
		if err := wantArgs(LogFunc, args, 1, 1); err != nil {
			return nil, err
		}
		text, err := wantString(LogFunc, args[0])
		if err != nil {
			return nil, err
		}
		c, ok := callerOf(ctx())
		if !ok {
			return nil, errors.New("log_write can only be used while run is running, not in manifest() or outside the functions")
		}
		if s.pluginLogs == "" {
			return false, nil // the user has turned logging off
		}
		if err := pluginlog.Append(s.pluginLogs, c.plugin, s.secrets.Blank(text), time.Now()); err != nil {
			return nil, fmt.Errorf("log_write: %w", err)
		}
		return true, nil
	})
}
