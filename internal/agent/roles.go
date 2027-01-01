package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file is about work in a role: how a chat starts some in another role than its own,
// and what the user is told about roles.

// withRole adds a parameter for the role to a tool, if the user has defined any. They are
// described in it, like the profiles.
func (t *taskTools) withRole(params map[string]any) map[string]any {
	if len(t.Roles) < 2 {
		return params
	}
	var names, lines []string
	for _, r := range t.Roles {
		names = append(names, r.Name)
		lines = append(lines, r.Name+": "+tasks.OneLine(r.Description, 200))
	}
	params["properties"].(map[string]any)["role"] = map[string]any{
		"type": "string", "enum": names,
		"description": "Which role to do the work in, which decides how it is done and with which tools. Leave it out for your own, " + t.told.role.Name +
			". Give another only if the user asks for it, or if its description clearly fits the job better. " + strings.Join(lines, " | "),
	}
	return params
}

// chosenRole is the role for some work.
type chosenRole struct {
	config.Role
	// other is set if it is not that of the chat.
	other bool
	// asks is set if the user has to approve it even if the config says that schedules
	// need no approval: it can do something that the chat cannot.
	asks bool
}

// record is what is kept with the work.
func (r chosenRole) record() string {
	if r.Name == config.DefaultRole && !r.other {
		return ""
	}
	return r.Name
}

// chooseRole finds the role the model asked for, or that of the chat if it named none.
func (t *taskTools) chooseRole(name string) (chosenRole, error) {
	name = strings.TrimSpace(name)
	own := t.told.role
	if name == "" || name == own.Name {
		return chosenRole{Role: own}, nil
	}
	i := slices.IndexFunc(t.Roles, func(r config.Role) bool { return r.Name == name })
	if i < 0 {
		if len(t.Roles) < 2 {
			return chosenRole{}, errors.New("there are no roles to choose from; leave out role")
		}
		var names []string
		for _, r := range t.Roles {
			names = append(names, r.Name)
		}
		return chosenRole{}, fmt.Errorf("there is no role %q; there are: %s", name, strings.Join(names, ", "))
	}
	return chosenRole{t.Roles[i], true, !own.Covers(&t.Roles[i])}, nil
}

// profileFor is the name of the profile for work in a role: the one that the model asked
// for, or that of the role. It is empty for that of the chat.
func (r chosenRole) profileFor(asked string) string {
	if strings.TrimSpace(asked) == "" && r.other {
		return r.Profile
	}
	return asked
}

// roleLines is the part of a question that says what a role is and can do, or "" for igor
// as it always is, which the question describes itself.
func roleLines(r config.Role) string {
	if r.Name == config.DefaultRole && r.Whole() {
		return ""
	}
	return fmt.Sprintf("\n  Role:       %s (%s)\n  Can use:    %s", r.Name, tasks.OneLine(r.Description, 300), tasks.OneLine(r.May(), 2000))
}

// roleOf is roleLines for work that there is already, as its role is now.
func (t *taskTools) roleOf(work *tasks.Work) string {
	i := slices.IndexFunc(t.Roles, func(r config.Role) bool { return r.Name == work.InRole })
	if i < 0 {
		return ""
	}
	return roleLines(t.Roles[i])
}

// approveRole asks the user about a background task in another role than that of the chat.
func (t *taskTools) approveRole(ctx context.Context, work *tasks.Work, role chosenRole, moves bool, sent string) error {
	note := ""
	if moves {
		note = "\n  NOTE:       that is another model server than this chat uses. The prompt, your notes and whatever it reads, such as files in the workspace, are sent there."
	}
	lines := roleLines(role.Role)
	if lines == "" {
		lines = "\n  Role:       " + role.Name + "\n  Can use:    " + role.May()
	}
	text := fmt.Sprintf(`igor wants to have a prompt carried out in another role than that of this chat, in the background, with nobody watching:
  Purpose:    %s%s%s%s%s
It starts a new conversation with the model and lets it use what the role has without asking you. It sees nothing of this chat.
The whole prompt:
  | %s`, work.Title, lines, modelLine(work.Profile), note, sent, strings.ReplaceAll(work.Prompt, "\n", "\n  | "))
	confirm := t.Confirm
	if t.Ask != nil {
		confirm = func(ctx context.Context, text string) (bool, error) {
			answer, err := t.Ask(ctx, Question{AskRole, text})
			return answer == Approve, err
		}
	}
	return askForRole(ctx, confirm, text, "the task was not queued: ")
}

// approveInRole is approve for work that only needs it because of its role.
func (t *taskTools) approveInRole(ctx context.Context, question, refused string) error {
	return askForRole(ctx, t.Confirm, question, refused)
}

func askForRole(ctx context.Context, confirm func(context.Context, string) (bool, error), question, refused string) error {
	approved, err := false, ErrNobodyToAsk
	if confirm != nil {
		approved, err = confirm(ctx, question)
	}
	if errors.Is(err, ErrNobodyToAsk) {
		return errors.New(refused + "work in another role needs the user's approval, and there is nobody here to give it. " +
			"Do not try again. Leave out role to have it done in your own, or tell the user to ask for this in an interactive chat")
	}
	return refusal(approved, err, refused)
}

// mayResume returns an error if a schedule does something that the role of the chat cannot
// do itself. Setting it going would be a way round the role.
func (t *taskTools) mayResume(sch *tasks.Schedule) error {
	own := t.told.role
	refused := fmt.Errorf("the schedule was not resumed: it does something that the role %s cannot. The user can resume it with: igor -unpause %s", own.Name, sch.ID)
	if sch.Kind == tasks.KindPlugin {
		if !own.HasPlugin(sch.Plugin) && !own.Has(sch.Plugin) {
			return refused
		}
		return nil
	}
	name := sch.InRole
	if name == "" {
		name = config.DefaultRole
	}
	i := slices.IndexFunc(t.Roles, func(r config.Role) bool { return r.Name == name })
	if name == own.Name || i >= 0 && own.Covers(&t.Roles[i]) || own.Whole() {
		return nil
	}
	return refused
}

// RoleWarnings are things about the roles in the config that the user should know when a
// program starts. To find out whether the plugins that a role names are there, those are
// loaded, and no others.
func RoleWarnings(cfg config.Config) []string {
	if len(cfg.Roles) == 0 {
		return nil
	}
	var out []string
	if cfg.ReplacesDefault() {
		out = append(out, "the role "+config.DefaultRole+" in the config replaces the built-in one, so it is what igor is from now on")
	}
	var named []string
	for _, r := range cfg.Roles {
		named = append(named, r.Plugins...)
	}
	var plugins *plugin.Registry
	for _, name := range cfg.RoleNames() {
		r, err := cfg.FindRole(name)
		if err != nil {
			continue
		}
		for _, tool := range r.Tools {
			switch {
			case slices.Contains(cfg.DisabledTools, tool):
				out = append(out, fmt.Sprintf("the role %s lists %s, which disabled_tools turns off for every role", name, tool))
			case tool == config.RunCommandTool && len(cfg.Commands.List()) == 0:
				out = append(out, fmt.Sprintf("the role %s lists %s, but there are no commands in the config", name, tool))
			}
		}
		if r.EveryPlugin() || len(r.Plugins) == 0 {
			continue
		}
		if plugins == nil {
			cfg.Role = "" // for a look at all of them
			sb, err := sandbox.New(cfg)
			if err != nil {
				return append(out, "the plugins of the roles could not be checked: "+err.Error())
			}
			defer sb.Close()
			if plugins, err = plugin.Open(sb, cfg); err != nil {
				return append(out, "the plugins of the roles could not be checked: "+err.Error())
			}
			ReserveTaskTools(plugins)
			plugins.ReloadOnly(func(src plugin.Source) bool { return slices.ContainsFunc(named, src.MayDefine) })
		}
		for _, one := range r.Plugins {
			if t, ok := plugins.Lookup(one); ok {
				if t.Replier {
					out = append(out, fmt.Sprintf("the role %s lists %s, which is a reply plugin. Only igor-server calls those, so the role does not have it", name, one))
				}
				continue
			}
			why := "but there is no such plugin in the workspace"
			if msg, failed := plugins.Errors()[one+".bas"]; failed {
				first, _, _ := strings.Cut(msg, "\n")
				why = "which does not load: " + first
			}
			out = append(out, fmt.Sprintf("the role %s lists the plugin %s, %s", name, one, why))
		}
	}
	return out
}
