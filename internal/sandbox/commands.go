package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mechanical-lich/igor/internal/commands"
	"github.com/mechanical-lich/igor/internal/safetext"
)

// CommandFunc is the function with which a script runs a command.
const CommandFunc = "command"

// CommandRun is a command that is about to be run, for asking the user about it.
type CommandRun struct {
	*commands.Command
	// Line is exactly what will run.
	Line string
	// Plugin is the one that runs it, or empty if the model does.
	Plugin string
}

// ConfirmCommands sets who asks the user about a command that has "confirm" in the
// config. It returns an error if it may not be run. Without it none of those may.
func (s *Sandbox) ConfirmCommands(ask func(ctx context.Context, run CommandRun) error) {
	s.confirm = ask
}

// Commands are the ones the user has defined.
func (s *Sandbox) Commands() *commands.Set { return s.commands }

// RunCommand runs a command of the user's and returns what it wrote. Both plugins
// and the model come through here, so this is where its text is made safe: what is
// returned, in the error too, can be shown in a terminal and has no secrets in it.
func (s *Sandbox) RunCommand(ctx context.Context, name string, params map[string]any) (text string, err error) {
	defer func() {
		if err == nil {
			return
		}
		if safe := s.safe(err.Error()); safe != err.Error() {
			err = errors.New(safe)
		}
	}()
	cmd, err := s.commands.Get(name)
	if err != nil {
		return "", err
	}
	args, err := cmd.Fill(params)
	if err != nil {
		return "", err
	}
	// It could go anywhere from there, whatever hosts it is meant for, and others
	// on this computer can see the arguments of a program.
	for _, param := range slices.Sorted(maps.Keys(params)) {
		if found := s.secrets.Find(fmt.Sprint(params[param])); !found.None() {
			return "", fmt.Errorf("the command %s was not run: the parameter %q contains the secret %s, and a secret cannot be given to a command", name, param, found.Names())
		}
	}

	c, _ := callerOf(ctx)
	if cmd.Confirm {
		if s.confirm == nil {
			return "", NobodyToConfirm(name)
		}
		resume := func() {}
		if c.Pause != nil {
			resume = c.Pause()
		}
		err := s.confirm(ctx, CommandRun{cmd, cmd.Line(args), c.Plugin})
		resume()
		if err != nil {
			return "", err
		}
	}
	ran, err := cmd.Exec(ctx, args)
	if err != nil {
		return "", err
	}
	if ran.Failure == "" {
		return s.output(&ran.Out, cmd.MaxOutput), nil
	}

	msg := "the command " + name + " " + ran.Failure
	if wrote := strings.TrimSpace(s.output(&ran.Err, cmd.MaxOutput)); wrote != "" {
		return "", errors.New(msg + ". It wrote this to standard error:\n" + wrote)
	}
	// Some programs say what is wrong in the other place.
	if ran.Out.Total > 0 {
		short := ran.Out
		short.Text = short.Text[:min(len(short.Text), 4000)]
		return "", errors.New(msg + ". It wrote nothing to standard error, and this to standard output:\n" + strings.TrimSpace(s.output(&short, cmd.MaxOutput)))
	}
	return "", errors.New(msg + ", and wrote nothing")
}

// NobodyToConfirm is the error for a command that has to be confirmed where there
// is no user.
func NobodyToConfirm(name string) error {
	return fmt.Errorf(`the command %s was not run: it has "confirm" in the user's config, so they are asked each time, and there is nobody here to ask. It can only be used in a chat. Trying again will not help`, name)
}

// safe makes text from outside safe to show and takes secrets out of it. It looks
// for them before and after, because one with a tab in it would not be found
// afterwards, and one with something invisible in it not before.
func (s *Sandbox) safe(text string) string {
	return s.secrets.Blank(safetext.Clean(s.secrets.Blank(text)))
}

// output is safe for what a program wrote, with a mark if that is not all of it.
func (s *Sandbox) output(o *commands.Output, max int) string {
	text := string(o.Text)
	if o.Cut() {
		// The end may be the first half of a character, or of a secret, which would
		// not be found.
		text = s.secrets.TrimPartial(strings.ToValidUTF8(text, ""))
	}
	text = s.safe(text)
	if o.Cut() {
		text = s.secrets.TrimPartial(text)
	}
	cut := o.Cut()
	if len(text) > max { // some characters take more room when made safe
		text, cut = strings.ToValidUTF8(text[:max], ""), true
	}
	if cut {
		text += fmt.Sprintf("\n... (cut here: the command wrote %d bytes, and this is only the beginning)", o.Total)
	}
	return text
}

func (s *Sandbox) registerCommands(r Registrar, ctx func() context.Context) {
	// command(name [, params]) -> what it wrote
	r.RegisterFunc(CommandFunc, func(args ...any) (any, error) {
		if err := wantArgs(CommandFunc, args, 1, 2); err != nil {
			return nil, err
		}
		name, err := wantString(CommandFunc, args[0])
		if err != nil {
			return nil, err
		}
		var params map[string]any
		if len(args) == 2 && args[1] != nil {
			var ok bool
			if params, ok = args[1].(map[string]any); !ok {
				return nil, fmt.Errorf(`command expects the parameters as a map, such as {"unit": "nginx"}, got %T`, args[1])
			}
		}
		c, ok := callerOf(ctx())
		if !ok {
			return nil, errors.New("a command can only be run while run is running, not in manifest() or outside the functions")
		}
		if _, err := s.commands.Get(name); err != nil {
			return nil, err
		}
		if !slices.Contains(c.Commands, name) {
			return nil, fmt.Errorf("the name of the command %q has to be written out in the code, as in command(%q), so that igor can tell the user which commands a plugin uses", name, name)
		}
		return s.RunCommand(ctx(), name, params)
	})
}
