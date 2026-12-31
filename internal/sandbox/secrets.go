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

// Caller is the plugin that is running.
type Caller struct {
	Plugin   string
	Secrets  []string // the ones it was approved for
	Commands []string // the ones named in its code
	// Pause stops the clock of its time limit, while the user is asked something,
	// until what it returns is called. It may be nil.
	Pause func() (resume func())
}

type callerKey struct{}

// ForPlugin returns a context for a call to a plugin's run function. Without one,
// as while a plugin is loaded, a script gets no secrets, runs no commands and
// cannot log.
func ForPlugin(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

func callerOf(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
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
	if !slices.Contains(c.Secrets, name) {
		return secrets.Secret{}, fmt.Errorf("the name of the secret %q has to be written out in the code, as in secret(%q), so that igor can ask the user about it before the plugin runs", name, name)
	}
	return about, nil
}

// addressUse shows how to use a secret that is a whole address.
func addressUse(name string) string {
	return fmt.Sprintf(`http_request("POST", "", body, headers, %q)`, name)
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
		about, err := s.maySecret(ctx(), name)
		if err != nil {
			return nil, err
		}
		if about.Address {
			return nil, fmt.Errorf("the secret %s is a whole web address, which no script is given. Leave the address of the request empty and igor sends it there: %s", name, addressUse(name))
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
		logged, err := s.Log(ctx(), text)
		if err != nil {
			return nil, err
		}
		return logged, nil
	})
}

// Log adds to the log of the plugin that is running. It returns false if the user has
// turned logging off.
func (s *Sandbox) Log(ctx context.Context, text string) (bool, error) {
	c, ok := callerOf(ctx)
	if !ok {
		return false, errors.New("log_write can only be used while run is running, not in manifest() or outside the functions")
	}
	if s.pluginLogs == "" {
		return false, nil
	}
	if err := pluginlog.Append(s.pluginLogs, c.Plugin, s.secrets.Blank(text), time.Now()); err != nil {
		return false, fmt.Errorf("log_write: %w", err)
	}
	return true, nil
}
