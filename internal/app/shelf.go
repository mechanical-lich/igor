package app

import (
	"context"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/shelf"
)

// InstallOptions are for Install, Update and Uninstall. The approver is asked, unless
// Yes is set.
type InstallOptions = shelf.Options

// ErrNobodyToAsk means that something needs a yes, and there is no approver.
var ErrNobodyToAsk = shelf.ErrNobodyToAsk

func (a *App) onShelf(opts InstallOptions, do func(*shelf.Shelf, *plugin.Registry, InstallOptions) (string, error)) (string, error) {
	if a.approver != nil {
		opts.Ask = agent.AskToInstall(a.approver.Ask)
	}
	if opts.Ask == nil && !opts.Yes {
		return "", ErrNobodyToAsk
	}
	w, err := a.openWorkbench(a.cfg)
	if err != nil {
		return "", err
	}
	defer w.sandbox.Close()
	return do(shelf.Open(a.cfg, a.tasks), w.plugins, opts)
}

// Install gets a plugin or library from a source, an address or a folder.
func (a *App) Install(ctx context.Context, what string, opts InstallOptions) (string, error) {
	return a.onShelf(opts, func(s *shelf.Shelf, reg *plugin.Registry, opts InstallOptions) (string, error) {
		return s.Install(ctx, reg, what, opts)
	})
}

// Update brings something that was installed up to date.
func (a *App) Update(ctx context.Context, what string, opts InstallOptions) (string, error) {
	return a.onShelf(opts, func(s *shelf.Shelf, reg *plugin.Registry, opts InstallOptions) (string, error) {
		return s.Update(ctx, reg, what, opts)
	})
}

// Uninstall removes something that was installed.
func (a *App) Uninstall(ctx context.Context, what string, opts InstallOptions) (string, error) {
	return a.onShelf(opts, func(s *shelf.Shelf, reg *plugin.Registry, opts InstallOptions) (string, error) {
		return s.Uninstall(ctx, reg, what, opts)
	})
}

// Installed lists what was installed. Like Updates it runs no plugin.
func (a *App) Installed() (string, error) {
	sb, err := sandbox.New(a.cfg)
	if err != nil {
		return "", err
	}
	defer sb.Close()
	return shelf.Open(a.cfg, a.tasks).Installed(sb)
}

// Updates lists what there is a newer version of.
func (a *App) Updates(ctx context.Context) (string, error) {
	sb, err := sandbox.New(a.cfg)
	if err != nil {
		return "", err
	}
	defer sb.Close()
	return shelf.Open(a.cfg, a.tasks).Updates(ctx, sb)
}

// Sources reads what the sources have and describes it.
func (a *App) Sources(ctx context.Context) string { return shelf.Open(a.cfg, a.tasks).Sources(ctx) }
