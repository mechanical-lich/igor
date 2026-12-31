package commands

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"time"
)

// maxErrorOutput is how much is kept of what a program writes to standard error.
const maxErrorOutput = 4000

// Output is the beginning of what a program wrote.
type Output struct {
	Text  []byte
	Total int64 // how much it wrote in all
	max   int
}

// Cut reports whether there was more.
func (o *Output) Cut() bool { return o.Total > int64(len(o.Text)) }

// Write keeps what there is room for and drops the rest, so that the program can
// go on to its end.
func (o *Output) Write(p []byte) (int, error) {
	o.Total += int64(len(p))
	o.Text = append(o.Text, p[:min(len(p), o.max-len(o.Text))]...)
	return len(p), nil
}

// Ran is how a program did.
type Ran struct {
	Out, Err Output
	// Failure says what went wrong, or is empty.
	Failure string
}

// alwaysPassed are the environment variables that every program gets, if they are
// set. The last is what lets ssh use the keys the user has unlocked.
var alwaysPassed = []string{"PATH", "HOME", "USER", "LANG", "SSH_AUTH_SOCK"}

func (c *Command) environment() []string {
	env := []string{} // not nil, which would mean all of igor's
	for _, name := range append(append([]string{}, alwaysPassed...), c.Env...) {
		if value, set := os.LookupEnv(name); set {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// Exec runs the program with arguments from Fill, and waits for it. The error is
// for when it could not be run or was stopped from outside.
//
// It runs in a new empty folder. In the workspace, files that a plugin put there
// could change what a program does, as many read settings from the folder they are
// in. In igor's home it would be beside the secrets.
func (c *Command) Exec(ctx context.Context, args []string) (*Ran, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "igor-command-")
	if err != nil {
		return nil, fmt.Errorf("no folder could be made for the command %s to run in: %w", c.Name, withoutPath(err))
	}
	defer os.RemoveAll(dir)

	limited, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	ran := &Ran{Out: Output{max: c.MaxOutput}, Err: Output{max: maxErrorOutput}}
	cmd := exec.CommandContext(limited, c.path)
	cmd.Args = append([]string{c.run[0]}, args...)
	cmd.Env, cmd.Dir = c.environment(), dir
	cmd.Stdout, cmd.Stderr = &ran.Out, &ran.Err // and with no Stdin, nothing can be read
	// For a process that got out of the group and still holds the output open.
	cmd.WaitDelay = time.Second
	apart(cmd)

	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the command %s could not be started: %w", c.Name, withoutPath(err))
	}
	err = cmd.Wait()
	killGroup(cmd) // whatever it left running

	var exit *exec.ExitError
	switch {
	case err == nil || errors.Is(err, exec.ErrWaitDelay):
	case ctx.Err() != nil:
		return nil, fmt.Errorf("the command %s was stopped, because the call it is part of was stopped or ran out of time: %w", c.Name, ctx.Err())
	case limited.Err() != nil:
		ran.Failure = fmt.Sprintf("was stopped after %s, the limit set by its timeout_seconds", c.Timeout)
	case errors.As(err, &exit):
		ran.Failure = "failed with " + exit.String() // such as "exit status 1"
	default:
		ran.Failure = "failed: " + err.Error()
	}
	return ran, nil
}

// withoutPath keeps the folders of the host out of an error that a plugin or the
// model will see.
func withoutPath(err error) error {
	var at *fs.PathError
	if errors.As(err, &at) {
		return at.Err
	}
	return err
}
