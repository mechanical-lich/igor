package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/review"
	"github.com/mechanical-lich/igor/internal/secrets"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// GuardSecrets has plugins run only once the user has approved the secrets they
// use. Every program that runs plugins for the user calls it. taskID is the task
// the plugins run in, or empty. In opts only Store, Limits and Ask matter; with
// no Ask there is nobody to ask, and the plugin is not run.
func GuardSecrets(plugins *plugin.Registry, opts TaskOptions, taskID string) {
	g := &secretGuard{opts, plugins, taskID}
	plugins.GuardSecrets(func(ctx context.Context, name string, v plugin.Version, use plugin.SecretUse) error {
		_, err := g.check(ctx, name, v, use)
		return err
	})
}

// ApproveSecrets asks the user about a plugin that uses secrets, without running
// it or any other. It says what came of it.
func ApproveSecrets(ctx context.Context, opts TaskOptions, plugins *plugin.Registry, name string) (string, error) {
	if tool, ok := plugins.Lookup(name); ok && tool.Builtin {
		return "", fmt.Errorf("%s is a tool built into igor, and those use no secrets", name)
	}
	v, ok := plugin.Read(plugins.Sandbox(), name, "")
	if !ok {
		_ = opts.Store.StopWaiting(name)
		return "", fmt.Errorf("there is no plugin named %q", name)
	}
	if err := plugins.CheckLibraries(v); err != nil {
		return "", fmt.Errorf("the plugin %s does not load, so there is nothing to approve yet: %w", name, err)
	}
	use := plugins.ReadSecretUse(v)
	if len(use.Names) == 0 {
		_ = opts.Store.StopWaiting(name)
		return "", fmt.Errorf("the plugin %s uses no secrets, so there is nothing to approve", name)
	}
	for _, secret := range use.Names {
		if _, err := plugins.Sandbox().Secrets().Get(secret); err != nil {
			return "", err
		}
	}
	g := &secretGuard{opts, plugins, ""}
	already, err := g.check(ctx, name, v, use)
	switch {
	case err != nil:
		return "", err
	case already:
		return fmt.Sprintf("The plugin %s may already use %s, as it is now.", name, strings.Join(use.Names, ", ")), nil
	}
	return fmt.Sprintf("The plugin %s may now use %s. If it is changed, you are asked again.", name, strings.Join(use.Names, ", ")), nil
}

type secretGuard struct {
	TaskOptions
	plugins *plugin.Registry
	taskID  string
}

// check returns nil if a version of a plugin may use its secrets, after asking
// the user if need be. already is set if that was settled before.
func (g *secretGuard) check(ctx context.Context, name string, v plugin.Version, use plugin.SecretUse) (already bool, err error) {
	if already, err = g.Store.MayUseSecrets(v.Fingerprint, use.Names); already || err != nil {
		return already, err
	}
	names := "the secret " + strings.Join(use.Names, ", ")
	if len(use.Names) > 1 {
		names = "the secrets " + strings.Join(use.Names, ", ")
	}
	if g.Limits.AutoApproves(config.SecretUse) && len(use.Warnings) == 0 {
		return false, g.Store.ApproveSecrets(name, v, use.Names, true)
	}

	answer, err := Refuse, ErrNobodyToAsk
	if g.Ask != nil {
		answer, err = g.Ask(ctx, Question{AskSecret, g.question(name, v, use, false)})
		if err == nil && answer == Show {
			answer, err = g.Ask(ctx, Question{AskSecretCode, g.question(name, v, use, true)})
		}
	}
	switch {
	case errors.Is(err, ErrNobodyToAsk):
		if err := g.Store.WaitForApproval(name, v.Fingerprint, use.Names, g.taskID); err != nil {
			return false, fmt.Errorf("the plugin %s was not run: it needs the user's approval to use %s, and that could not be recorded: %w", name, names, err)
		}
		return false, fmt.Errorf("the plugin %s was not run: it uses %s, which the user has not approved for this version of it, and there is nobody here to ask. "+
			"The user can approve it with: igor -approve %s. Trying again before that will not help", name, names, name)
	case err != nil:
		return false, err
	case ctx.Err() != nil:
		return false, ctx.Err() // stopped, which is not an answer
	case answer != Approve:
		if err := g.Store.StopWaiting(name); err != nil {
			return false, err
		}
		return false, fmt.Errorf("the plugin %s was not run, because it uses %s: %w. Do not try again unless they ask you to", name, names, ErrDeclined)
	}
	return false, g.Store.ApproveSecrets(name, v, use.Names, false)
}

// question asks about a plugin. Names, code and warnings come from a script that
// the model wrote, so each is kept to its own line.
func (g *secretGuard) question(name string, v plugin.Version, use plugin.SecretUse, code bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The plugin %s wants to use a secret of yours:\n", name)
	if len(use.Names) > 1 {
		b.Reset()
		fmt.Fprintf(&b, "The plugin %s wants to use %d secrets of yours:\n", name, len(use.Names))
	}
	for _, s := range known(g.plugins, use) {
		b.WriteString("  " + s.Name)
		if s.Description != "" {
			b.WriteString(": " + tasks.OneLine(s.Description, 300))
		}
		b.WriteString("\n    may be sent to: " + tasks.OneLine(s.SentTo(), 1000) + "\n")
	}
	if len(use.Warnings) > 0 {
		b.WriteString("\nWARNING: it looks as if this plugin lets a secret, or something worked out from it, be read by the model or by others:\n")
		for _, w := range use.Warnings {
			b.WriteString("  - " + tasks.OneLine(w, 600) + "\n")
		}
		b.WriteString("If in doubt, refuse, and ask igor to change the plugin.\n")
	}

	last, before := g.Store.LastSecretUse(name)
	before = before && last.Fingerprint != v.Fingerprint
	if before {
		fmt.Fprintf(&b, "\nYou approved another version of it on %s, for %s. It has been changed since.\n", g.Store.Show(last.Approved), tasks.OneLine(strings.Join(last.Secrets, ", "), 300))
	}
	fmt.Fprintf(&b, "\nIts code is in %s in the workspace.", tasks.OneLine(v.File(), 200))
	if !code {
		b.WriteString(" Answer show to read it here first.")
	}
	b.WriteString("\nIf you approve, this version may use what is listed above every time it runs, also when nobody is watching. If its code changes, you are asked again.")
	if !code {
		return b.String()
	}
	if before {
		if look := review.LookAt(g.Store, g.plugins.Sandbox(), name, v, last.Fingerprint, nil); look != nil {
			if _, kept := look.Approved(); kept {
				b.WriteString("\n\n" + strings.TrimRight(look.Text(review.AllLines), "\n"))
			}
		}
	}
	b.WriteString("\n\nAll of its code:\n\n" + strings.TrimRight(review.Code(v), "\n"))
	return b.String()
}

// known returns what there is to say about the secrets a plugin uses.
func known(plugins *plugin.Registry, use plugin.SecretUse) []secrets.Secret {
	var out []secrets.Secret
	for _, name := range use.Names {
		s, err := plugins.Sandbox().Secrets().Get(name)
		if err != nil {
			s = secrets.Secret{Name: tasks.OneLine(name, 100), Description: "there is no such secret"}
		}
		out = append(out, s)
	}
	return out
}

// secretLines is the part of a question about a schedule that says which secrets
// its plugin uses, or "" if it uses none.
func secretLines(plugins *plugin.Registry, use plugin.SecretUse) string {
	text := ""
	for _, s := range known(plugins, use) {
		text += "\n  Uses secret: " + s.Name
		if s.Description != "" {
			text += " (" + tasks.OneLine(s.Description, 200) + ")"
		}
		text += ", which may be sent to: " + tasks.OneLine(s.SentTo(), 500)
	}
	if text == "" {
		return ""
	}
	return strings.TrimPrefix(text, "\n") + "\n"
}
