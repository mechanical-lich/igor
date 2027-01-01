package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// ProfileChoice is a model profile to choose.
type ProfileChoice struct {
	Name, Model, Server, Description string
	// Asks is set if moving there would ask the user first, as it is on another
	// server.
	Asks bool
}

// profileChoices lists the profiles, for something that is on server now.
func (a *App) profileChoices(server string) []ProfileChoice {
	var out []ProfileChoice
	for _, name := range a.cfg.ProfileNames() {
		p, err := a.cfg.UseProfile(name)
		if err != nil {
			continue // they were all checked when the config was read
		}
		out = append(out, ProfileChoice{name, p.Model.Name, p.Model.Server(), p.Description(), !a.cfg.MayMove(server, p.Model.BaseURL)})
	}
	return out
}

// askServer asks the user about sending something to another model server.
func (a *App) askServer(ctx context.Context, text string) error {
	if a.approver == nil {
		return errors.New("that is another model server, and there is nobody to ask. Do this in an interactive chat, or add the server to approved_servers in the config")
	}
	answer, err := a.approver.Ask(ctx, Question{Kind: AskServer, Text: text})
	if err != nil {
		return err
	}
	if answer != Approve {
		return ErrDeclined
	}
	return nil
}

// target returns where a profile leads now.
func (a *App) target(name string) (*config.Target, error) {
	cfg, err := a.cfg.UseProfile(name)
	if err != nil {
		return nil, err
	}
	return cfg.Target(), nil
}

// -----------------------------------------------------------------------------
// Tasks and schedules
// -----------------------------------------------------------------------------

// TaskProfiles returns the profiles that a task or schedule could be given, and
// the name of the one it has. It returns an error if its profile cannot be
// changed.
func (a *App) TaskProfiles(id string) (choices []ProfileChoice, current string, err error) {
	work, err := a.changeable(id)
	if err != nil {
		return nil, "", err
	}
	from := a.cfg.Model.BaseURL
	if work.Profile != nil {
		from, current = work.Profile.BaseURL, work.Profile.Profile
	}
	return a.profileChoices(from), current, nil
}

func (a *App) changeable(id string) (*tasks.Work, error) {
	if len(a.cfg.Profiles) == 0 {
		return nil, errors.New("there are no profiles in the config to choose from")
	}
	if sch, err := a.tasks.Schedule(id); err == nil {
		return &sch.Work, sch.MayChangeProfile()
	}
	t, err := a.tasks.Task(id)
	if err != nil {
		return nil, err
	}
	return &t.Work, t.MayChangeProfile()
}

// SetTaskProfile has a prompt run on another profile, and says what that means.
// The user is asked first if it is on another server than the one the prompt
// goes to now, and ErrDeclined is returned if they refuse.
func (a *App) SetTaskProfile(ctx context.Context, id, name string) (string, error) {
	work, err := a.changeable(id)
	if err != nil {
		return "", err
	}
	to, err := a.target(name)
	if err != nil {
		return "", err
	}
	from := a.cfg.Model.BaseURL
	if was := work.Profile; was != nil {
		from = was.BaseURL
		if was.Profile == to.Profile && len(to.Changes(*was)) == 0 {
			return fmt.Sprintf("%s is on the profile %s already.", id, name), nil
		}
	}
	if !a.cfg.MayMove(from, to.BaseURL) {
		what, label := "a prompt", "Prompt:"
		sent := "The prompt and your notes are sent there, and whatever it reads while it runs, such as files in the workspace."
		if work.Summarized() {
			what, label = "the summaries of a scheduled plugin", "Job:   "
			sent = "What the plugin returns is sent there, with the instruction for the summary and the previous summary."
		}
		text := fmt.Sprintf("This moves %s to another model server:\n  %s  %s\n  From:    %s\n  To:      %s, profile %s\n\n%s That happens with nobody watching.",
			what, label, tasks.OneLine(work.Name(), 100), shownServer(from), to.BaseURL, to.Describe(), sent)
		if err := a.askServer(ctx, text); err != nil {
			return "", fmt.Errorf("the profile was not changed: %w", err)
		}
	}
	note, err := a.tasks.SetProfile(id, to)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s now runs on the profile %s.%s", id, to.Describe(), note), nil
}

func shownServer(address string) string { return (&config.Model{BaseURL: address}).Server() }

// -----------------------------------------------------------------------------
// Chats
// -----------------------------------------------------------------------------

// Config returns the settings this chat uses, which are those of its profile.
func (s *Session) Config() config.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// Note is something the user should know about the profile the chat was opened
// with, or "".
func (s *Session) Note() string { return s.note }

// Profiles lists the profiles this chat could use.
func (s *Session) Profiles() []ProfileChoice {
	from := s.chat.Server
	if from == "" || !s.spoken() {
		// Nothing has been said that could go anywhere.
		from = s.Config().Model.BaseURL
	}
	out := s.app.profileChoices(from)
	if !s.spoken() {
		for i := range out {
			out[i].Asks = false
		}
	}
	return out
}

func (s *Session) spoken() bool { return len(s.agent.Messages()) > 1 }

// SetProfile has the chat carry on with another profile, and says so. If that is
// on a server the conversation has not been sent to, the user is asked first,
// and ErrDeclined is returned if they refuse. It returns ErrBusy during a turn.
func (s *Session) SetProfile(ctx context.Context, name string) (string, error) {
	if err := s.begin(); err != nil {
		return "", err
	}
	defer s.end()
	now := s.Config()
	cfg, err := now.UseProfile(name) // in the same role
	if err != nil {
		return "", err
	}
	if cfg.Profile == now.Profile {
		return "This chat is on that profile already.", nil
	}
	if err := s.carryOn(ctx, cfg); err != nil {
		return "", fmt.Errorf("the profile was not changed: %w", err)
	}
	s.picked = true
	said := "Now using " + cfg.Using() + "."
	if s.spoken() {
		said += " It reads the whole conversation again first, so the next answer may take longer to start."
	}
	return said, nil
}

// carryOn has the chat go on with the settings of cfg.
func (s *Session) carryOn(ctx context.Context, cfg config.Config) error {
	if err := s.clear(ctx, cfg); err != nil {
		return err
	}
	messages := s.agent.Messages()
	old := s.bench
	if err := s.equip(cfg); err != nil {
		return err
	}
	old.sandbox.Close()
	s.agent.Restore(messages)
	s.context.Store(int64(s.agent.ContextUse()))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note = ""
	if s.log != nil {
		s.agent.SetRecorder(s.log)
		s.log.Record("profile", map[string]any{"profile": cfg.Profile, "model": cfg.Model.Name, "base_url": cfg.Model.Server(), "plugin_mode": cfg.PluginMode, "role": cfg.Role})
	}
	s.unsaved = s.unsaved || len(messages) > 1
	return nil
}

// clear makes sure that the conversation may be sent to the server that cfg
// leads to, asking the user if it has only been to another one.
func (s *Session) clear(ctx context.Context, cfg config.Config) error {
	to := cfg.Model.BaseURL
	if !s.spoken() || s.cleared == config.ServerKey(to) {
		return nil
	}
	from := s.chat.Server
	if from == "" {
		// Saved before igor kept this. It can only have been the server of the
		// config, as far as can be known.
		from = s.app.home
	}
	if s.app.cfg.MayMove(from, to) {
		return nil
	}
	text := fmt.Sprintf("This chat moves to another model server:\n  From:  %s\n  To:    %s\n\n"+
		"Everything said in this chat so far will be sent there, with your notes and what tools have returned, which can include the contents of files.",
		shownServer(from), cfg.Using())
	if err := s.app.askServer(ctx, text); err != nil {
		return err
	}
	s.cleared = config.ServerKey(to)
	return nil
}
