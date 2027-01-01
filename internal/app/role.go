package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/mechanical-lich/igor/internal/config"
)

// SetRole has new chats be in a role, and the next chat to be opened even if it is a saved
// one. Saved chats that are opened after that have their own.
func (a *App) SetRole(name string) error {
	r, err := a.cfg.FindRole(name)
	if err != nil {
		return err
	}
	a.role, a.roleAsked = r.Name, true
	return nil
}

// RoleInfo is a role to show to the user.
type RoleInfo struct {
	config.Role
	// Builtin is set for the one that igor has by itself, and Replaces for one in the
	// config that is there instead and does something else.
	Builtin, Replaces bool
}

// Roles lists the roles there are, the default first.
func (a *App) Roles() []RoleInfo {
	var out []RoleInfo
	for _, name := range a.cfg.RoleNames() {
		r, err := a.cfg.FindRole(name)
		if err != nil {
			continue
		}
		isDefault, replaces := name == config.DefaultRole, a.cfg.ReplacesDefault()
		out = append(out, RoleInfo{r, isDefault && !replaces, isDefault && replaces})
	}
	return out
}

// chatConfig is the config for a chat in a role. profile is the one chosen for the chat,
// or empty if that is for the role to say, and then for the config.
func (a *App) chatConfig(role, profile string) (config.Config, error) {
	cfg, err := a.cfg.UseRole(role)
	if err != nil {
		return cfg, err
	}
	if profile == "" {
		profile = a.usualProfile(cfg.RoleInUse())
	}
	if profile == "" || profile == cfg.Profile {
		return cfg, nil
	}
	return cfg.UseProfile(profile)
}

// usualProfile is the profile for a role if nothing more specific names one. The user can
// name one for all chats when they start igor.
func (a *App) usualProfile(r config.Role) string {
	if r.Profile != "" && !a.asked {
		return r.Profile
	}
	return a.cfg.Profile
}

// Role is the name of the role this chat is in.
func (s *Session) Role() string { return s.Config().Role }

// SetRole has the chat carry on in another role, and says what that means. The profile
// changes with it, unless the user chose the one the chat is on. If the other is on a
// server the conversation has not been sent to, the user is asked first, and ErrDeclined
// is returned if they refuse. It returns ErrBusy during a turn.
func (s *Session) SetRole(ctx context.Context, name string) (string, error) {
	if err := s.begin(); err != nil {
		return "", err
	}
	defer s.end()
	if name == "" {
		return "", errors.New("give the name of a role")
	}
	was := s.Config()
	profile := ""
	if s.picked {
		profile = was.Profile
	}
	cfg, err := s.app.chatConfig(name, profile)
	if err != nil {
		return "", err
	}
	if cfg.Role == was.Role {
		return "This chat is in that role already.", nil
	}
	if err := s.carryOn(ctx, cfg); err != nil {
		return "", fmt.Errorf("the role was not changed: %w", err)
	}
	said := "Now in the role " + cfg.Role + "."
	if cfg.Profile != was.Profile {
		said += " It uses " + cfg.Using() + "."
	}
	if s.spoken() {
		said += " " + afterRoleChange(was.Role)
	}
	return said, nil
}

// afterRoleChange says what becomes of a conversation that was begun in another role.
func afterRoleChange(was string) string {
	return "What was said so far, in the role " + was + ", stays in the conversation, with what tools returned. From now on only the instructions and tools of the new role count. " +
		"The model reads the whole conversation again first, so the next answer may take longer to start. For a clean start, begin a new chat."
}

// Told is what the model gets in this chat before anything is said.
type Told struct {
	Instructions string
	Tools        []string
	// ToolSize is how many characters the definitions of the tools are.
	ToolSize int
}

// Told returns the instructions and the tools that the next message would be sent with. It
// sends nothing.
func (s *Session) Told() (Told, error) {
	if err := s.begin(); err != nil {
		return Told{}, err
	}
	defer s.end()
	instructions, tools := s.agent.Preview()
	out := Told{Instructions: instructions}
	for _, t := range tools {
		out.Tools = append(out.Tools, t.Function.Name)
	}
	if text, err := json.Marshal(tools); err == nil && len(tools) > 0 {
		out.ToolSize = len(text)
	}
	return out, nil
}
