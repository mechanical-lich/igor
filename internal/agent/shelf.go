package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/mechanical-lich/igor/internal/shelf"
)

// The tools for finding and proposing plugins that others wrote.
const (
	SearchPluginsTool = "search_plugins"
	InstallPluginTool = "install_plugin"
)

const shelfPrompt = `# Plugins by others

Before you write a plugin or library for a well-known service or task, call search_plugins. If something fits, propose it with install_plugin instead of writing your own; the user decides. An installed library must then be used.`

// AskToInstall puts the questions of package shelf to the user, who can have the README
// and the code shown first.
func AskToInstall(ask func(ctx context.Context, q Question) (Answer, error)) shelf.Ask {
	if ask == nil {
		return nil
	}
	return func(ctx context.Context, q shelf.Question) (bool, error) {
		kind := AskInstall
		if q.More == nil {
			kind = AskInstallCode
		}
		answer, err := ask(ctx, Question{kind, q.Text})
		if err == nil && answer == Show && q.More != nil {
			answer, err = ask(ctx, Question{AskInstallCode, q.More() + "\n\n" + q.Text})
		}
		if errors.Is(err, ErrNobodyToAsk) {
			err = shelf.ErrNobodyToAsk
		}
		return answer == Approve, err
	}
}

// UseShelf gives the model the tools to search the sources in the config and to propose
// something from them. Without anything to propose it changes nothing, nor for a model
// that may not write plugins, as this is another way to get one. That is settled when
// the chat is opened, since both the text and the tools are at the start of the prompt.
func (a *Agent) UseShelf(s *shelf.Shelf, opts TaskOptions) {
	if a.noWriting || !a.role.Has(SearchPluginsTool) || !s.Usable() {
		return
	}
	a.AddToSystemPrompt(shelfPrompt)
	param := func(name, description string) map[string]any {
		return map[string]any{
			"type":       "object",
			"properties": map[string]any{name: map[string]any{"type": "string", "description": description}},
			"required":   []string{name},
		}
	}
	a.AddTool(SearchPluginsTool, "Search for plugins and libraries by others that could be installed.",
		param("query", `A word or two, such as "discord"`),
		func(ctx context.Context, args string) (string, error) {
			query, err := stringArg(args, "query")
			if err != nil {
				return "", err
			}
			return s.Search(ctx, query)
		})
	a.AddTool(InstallPluginTool, "Propose to the user to install one, with the libraries it needs.",
		param("name", "As search_plugins gives it, such as official/discord"),
		func(ctx context.Context, args string) (string, error) {
			name, err := stringArg(args, "name")
			if err != nil {
				return "", err
			}
			said, err := s.Propose(ctx, a.plugins, name, AskToInstall(opts.Ask))
			switch {
			case errors.Is(err, shelf.ErrNobodyToAsk):
				return "", fmt.Errorf("nothing was installed: %w. The user can do it with: igor -install %s", err, name)
			case errors.Is(err, shelf.ErrDeclined):
				return "", fmt.Errorf("%w. Do not propose it again unless they ask you to", err)
			}
			return said, err
		})
}
