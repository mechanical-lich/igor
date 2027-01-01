// Package sandbox is the only way plugins touch the outside world. It exposes
// a small set of file and HTTP functions to the BASIC interpreter and enforces
// igor's isolation rules in Go, where a script cannot get around them:
//
//   - Files: every path is resolved inside the workspace through os.Root,
//     which refuses ".." traversal and symlinks that lead outside. A file is
//     replaced in one step, so nobody reads one that is half written.
//   - Network: requests are checked against the host allowlist, and the
//     address actually dialled is checked so private and loopback addresses
//     stay unreachable even through redirects or DNS tricks. The same goes for
//     websockets. See websocket.go.
//   - Secrets: a script gets only those the user approved for its plugin, and
//     a request or file that contains one is refused unless the user allows it
//     to go there. See secrets.go.
//   - Commands: a script can run the programs that the user defined in the
//     config, and no others. This is the one way out of all of the above. See
//     commands.go.
package sandbox

import (
	"context"
	"fmt"
	"net/http"
	"os"

	"github.com/mechanical-lich/igor/internal/commands"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/secrets"
)

// Sandbox holds the workspace root and the restricted HTTP client.
type Sandbox struct {
	root         *os.Root
	client       *http.Client
	httpCfg      config.HTTP
	maxFileBytes int64
	onChange     func(changed string)
	protected    string // a folder scripts may not change; "" for none
	protectedWhy string // ends the sentence that says so
	secrets      *secrets.Store
	commands     *commands.Set
	confirm      func(ctx context.Context, run CommandRun) error
	pluginLogs   string // the folder for what plugins log; "" if that is off

	// For opening websockets, with wss and with ws; see websocket.go.
	secureSockets, plainSockets *http.Client
}

// New opens the workspace, creating it if needed.
func New(cfg config.Config) (*Sandbox, error) {
	if err := os.MkdirAll(cfg.Workspace, 0o755); err != nil {
		return nil, fmt.Errorf("create workspace: %w", err)
	}
	root, err := os.OpenRoot(cfg.Workspace)
	if err != nil {
		return nil, fmt.Errorf("open workspace: %w", err)
	}
	kept := secrets.Open(cfg.SecretsPath(), cfg.Workspace, cfg.HTTP.AllowPrivate)
	secure, plain := newSocketClients(cfg.HTTP)
	return &Sandbox{
		secureSockets: secure,
		plainSockets:  plain,

		secrets:      kept,
		commands:     cfg.Commands,
		pluginLogs:   cfg.PluginLogDir(),
		root:         root,
		client:       newHTTPClient(cfg.HTTP, kept),
		httpCfg:      cfg.HTTP,
		maxFileBytes: cfg.Limits.MaxFileBytes,
	}, nil
}

// Close releases the workspace handle.
func (s *Sandbox) Close() error { return s.root.Close() }

// Secrets are the ones that plugins can be allowed to use.
func (s *Sandbox) Secrets() *secrets.Store { return s.secrets }

// Registrar is the part of the interpreter the sandbox needs.
type Registrar interface {
	RegisterFunc(name string, function func(args ...any) (any, error))
}

// Register adds every sandboxed function to an interpreter. ctx is asked for
// the context of the tool call in progress, so a cancelled call also cancels
// its in-flight HTTP request.
func (s *Sandbox) Register(r Registrar, ctx func() context.Context) {
	s.registerFiles(r)
	s.registerHTTP(r, ctx)
	s.registerSecrets(r, ctx)
	s.registerCommands(r, ctx)
}

// -----------------------------------------------------------------------------
// Argument helpers
// -----------------------------------------------------------------------------

func wantArgs(name string, args []any, min, max int) error {
	if len(args) < min || len(args) > max {
		if min == max {
			return fmt.Errorf("%s expects %d argument(s), got %d", name, min, len(args))
		}
		return fmt.Errorf("%s expects %d to %d arguments, got %d", name, min, max, len(args))
	}
	return nil
}

func wantString(name string, arg any) (string, error) {
	s, ok := arg.(string)
	if !ok {
		return "", fmt.Errorf("%s expects a string, got %T", name, arg)
	}
	return s, nil
}
