package agent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/review"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// Answer is what the user says to a Question.
type Answer int

const (
	Refuse Answer = iota
	Approve
	Restore // put back the version approved before
	Show    // show the code, and ask again
)

// QuestionKind says which answers a Question has besides refusing.
type QuestionKind int

const (
	// AskChanged: approve the new version, or restore the old.
	AskChanged QuestionKind = iota
	// AskBroken: only restore, as there is nothing that could be approved.
	AskBroken
	// AskOverwrite: approve overwriting the files named.
	AskOverwrite
	// AskServer: approve sending something to another model server.
	AskServer
	// AskSecret: approve that a plugin uses a secret, or see its code first.
	AskSecret
	// AskSecretCode: the same with the code there to read.
	AskSecretCode
	// AskCommand: approve one run of a command.
	AskCommand
	// AskInstall: approve installing something, or read it first.
	AskInstall
	// AskInstallCode: the same with it there to read, or a change to what is
	// installed, where there is nothing more to see.
	AskInstallCode
	// AskThread: approve a plugin of a thread in the config, all of whose code is there to
	// read.
	AskThread
	// AskRole: approve a background task in another role than that of the chat.
	AskRole
)

// Question is one that needs more than Confirm: about a schedule whose plugin is
// not the approved version, about another model server, about a plugin that
// uses a secret, about a command, or about something to install.
type Question struct {
	Kind QuestionKind
	Text string
}

// ResumeSchedule sets a paused schedule going again, or accepts an edited
// plugin for one that is still active. If the plugin is not the version that
// was approved, the user is shown what changed and asked again, because it is
// new code that will run unattended. They may also have the approved version put
// back. The chat's tool and the igor command both use this.
//
// The plugins need not have been loaded. If they are not, no code of the new
// version is run before the user approves it.
func ResumeSchedule(ctx context.Context, opts TaskOptions, plugins *plugin.Registry, id string) (string, error) {
	t := &taskTools{TaskOptions: opts, plugins: plugins}
	sch, err := t.Store.Schedule(id)
	if err != nil {
		return "", err
	}
	if err := sch.Work.Validate(); err != nil {
		return "", fmt.Errorf("the file of schedule %s has a mistake in it: %w", id, err)
	}
	if _, err := sch.Upcoming(t.Store.Now()); err != nil {
		return "", fmt.Errorf("the file of schedule %s has a mistake in it: %w", id, err)
	}
	if sch.Kind == tasks.KindPlugin {
		return t.resumePlugin(ctx, sch)
	}
	return t.resumePrompt(ctx, sch)
}

// errNothing ends the error for a schedule that is as it should be.
var errNothing = errors.New("so there is nothing to resume")

// resumePrompt sets a scheduled prompt going again. Its prompt cannot change,
// but its model profile can, in the config, and then the user is asked.
func (t *taskTools) resumePrompt(ctx context.Context, sch *tasks.Schedule) (string, error) {
	news, seen, err := t.approveProfile(ctx, sch)
	if err != nil {
		return "", err
	}
	if !sch.Paused && !news {
		return "", fmt.Errorf("schedule %s is not paused, %w", sch.ID, errNothing)
	}
	return t.resume(sch.ID, plugin.Version{}, seen)
}

// approveProfile asks the user about the profile of a schedule if it has changed
// since they approved it, and has the schedule use it as it is now. news reports
// whether there was a change, now or accepted earlier, and seen whether nothing
// is left that the user was not shown.
func (t *taskTools) approveProfile(ctx context.Context, sch *tasks.Schedule) (news, seen bool, err error) {
	if sch.Profile == nil || t.Target == nil {
		return false, true, nil
	}
	now, err := t.Target(sch.Profile.Profile)
	if err != nil {
		return false, false, fmt.Errorf("%s%w. Give the schedule another profile first, in the Schedules view or with: igor -task %s -set-profile <name>", notResumed, err, sch.ID)
	}
	approved := *sch.Profile
	if a := sch.Profiled(); a != nil && a.Was != nil {
		approved = *a.Was
	}
	changes := now.Changes(approved)
	moves := t.MayMove == nil || !t.MayMove(approved.BaseURL, now.BaseURL)
	asked := len(changes) > 0 && (t.Limits.ConfirmSchedules || !sch.Paused || moves)
	if asked {
		if err := t.approve(ctx, t.profileQuestion(sch, now, changes), notResumed); err != nil {
			return false, false, err
		}
	}
	news, seen = len(changes) > 0 || sch.Profiled() != nil, asked || len(changes) == 0
	if news {
		_, err = t.Store.UpdateSchedule(sch.ID, func(s *tasks.Schedule) error {
			s.Profile = now
			if seen {
				s.SetProfiled(nil)
			}
			return nil
		})
	}
	return news, seen, err
}

// profileQuestion asks about a scheduled prompt whose profile has changed.
func (t *taskTools) profileQuestion(sch *tasks.Schedule, now *config.Target, changes []string) string {
	next := "unknown"
	if at, err := sch.Upcoming(t.Store.Now()); err == nil {
		next = t.Store.Show(at)
	}
	lines := ""
	for _, c := range changes {
		lines += "\n  " + tasks.OneLine(c, 500)
	}
	if sch.Summarized() {
		return fmt.Sprintf(`The model profile %s has changed in the config since you approved it for the summaries of this recurring job:%s

%s
  Purpose:    %s%s`, now.Profile, lines, whenLines(sch.Timing, "Next run", next), sch.Title, summaryText(&sch.Work, now))
	}
	return fmt.Sprintf(`The model profile %s has changed in the config since you approved this recurring prompt for it:%s

%s%s
  Purpose:    %s
Each run sends the prompt, your notes and whatever it reads, such as files in the workspace, to %s, with nobody watching.
The whole prompt:
  | %s`, now.Profile, lines, whenLines(sch.Timing, "Next run", next), t.roleOf(&sch.Work)+modelLine(now), sch.Title, now.BaseURL, strings.ReplaceAll(sch.Prompt, "\n", "\n  | "))
}

// resume sets a schedule going with a version of its plugin. seen says whether
// the user was shown it.
func (t *taskTools) resume(id string, version plugin.Version, seen bool) (string, error) {
	resume := t.Store.ResumeUnseen
	if seen {
		resume = t.Store.Resume
	}
	sch, err := resume(id, t.plugins.WithCommands(version))
	if err != nil {
		return "", err
	}
	if sch.Thread != "" {
		return approvedOfThread(sch), nil
	}
	return fmt.Sprintf("Schedule %s is active. Its next run is at %s.", id, t.Store.Show(sch.NextRun)), nil
}

// resumePlugin sets a scheduled plugin going again. If it has a summary, that
// has a model profile to settle first.
func (t *taskTools) resumePlugin(ctx context.Context, sch *tasks.Schedule) (string, error) {
	if !sch.Summarized() {
		return t.resumeScript(ctx, sch)
	}
	news, _, err := t.approveProfile(ctx, sch)
	if err != nil {
		return "", err
	}
	if sch, err = t.Store.Schedule(sch.ID); err != nil { // its profile may be another now
		return "", err
	}
	said, err := t.resumeScript(ctx, sch)
	if news && errors.Is(err, errNothing) {
		return fmt.Sprintf("Schedule %s is active, with its model profile as it is now. Its next run is at %s.", sch.ID, t.Store.Show(sch.NextRun)), nil
	}
	return said, err
}

func (t *taskTools) resumeScript(ctx context.Context, sch *tasks.Schedule) (string, error) {
	if tool, ok := t.plugins.Lookup(sch.Plugin); ok && tool.Builtin {
		return t.resumeBuiltin(ctx, sch, tool)
	}
	known := sch.Changes
	if sch.Accepted != nil {
		known = append(known, sch.Accepted.Changes...)
	}
	// Compared with what the user approved, which is not what the schedule runs
	// if a change was accepted automatically since.
	look := review.Look(t.Store, t.plugins.Sandbox(), sch.ID, sch.Plugin, sch.Yours(), known)
	now := look.Now()
	// A plugin of a thread is never taken without a look. With the setting off, a model
	// could otherwise have its own code run without end.
	confirm := t.Limits.ConfirmSchedules || sch.Thread != ""
	changed := !look.Same(sch.Fingerprint)
	different := !look.Same(sch.Yours())
	_, kept := look.Approved()

	used := plugin.CommandsOf(now)
	commandNews := CommandChanges(t.plugins.Sandbox(), sch.Commands, now)

	problem := t.problem(sch, now)
	if why := t.plugins.Sandbox().Commands().Unusable(used); why != "" && problem == nil {
		problem = errors.New(notResumed + why)
	}
	if problem != nil && (!different || !kept || t.Ask == nil) {
		return "", problem
	}
	// To resume a schedule that runs is to look at what was accepted. That is
	// for the user alone, so it is a question whatever the config says.
	looking := different && !changed && !sch.Paused
	asked := different && (problem != nil || looking || confirm)
	if !different && commandNews != "" && confirm {
		if err := t.approveFor(ctx, sch, t.resumeQuestion(sch, now.File(), true)+"\n\n"+strings.TrimRight(commandNews, "\n"), notResumed); err != nil {
			return "", err
		}
	}
	if asked {
		answer, err := t.askChanged(ctx, sch, look, commandNews, problem)
		if err != nil {
			return "", err
		}
		if answer == Restore {
			return t.restore(ctx, sch, look)
		}
	}
	if !sch.Paused && !changed && !different && commandNews == "" {
		return "", fmt.Errorf("schedule %s is not paused and its plugin has not changed, %w", sch.ID, errNothing)
	}
	if err := t.tryLoading(sch, now); err != nil {
		return "", fmt.Errorf("the schedule was not resumed: %w", err)
	}
	// Its runs could not ask.
	if err := t.plugins.CheckSecrets(ctx, t.loaded(sch, now)); err != nil {
		return "", fmt.Errorf("%s%w", notResumed, err)
	}
	return t.resume(sch.ID, now, asked || !different)
}

func (t *taskTools) resumeBuiltin(ctx context.Context, sch *tasks.Schedule, tool *plugin.Tool) (string, error) {
	if err := t.checkArgs(sch, tool); err != nil {
		return "", err
	}
	changed := tool.Fingerprint() != sch.Fingerprint
	if !sch.Paused && !changed {
		return "", fmt.Errorf("schedule %s is not paused and its plugin has not changed, %w", sch.ID, errNothing)
	}
	if changed && t.Limits.ConfirmSchedules {
		if err := t.approve(ctx, t.resumeQuestion(sch, "", false), notResumed); err != nil {
			return "", err
		}
	}
	return t.resume(sch.ID, tool.Version(), true)
}

const notResumed = "the schedule was not resumed: "

func (t *taskTools) checkArgs(sch *tasks.Schedule, tool *plugin.Tool) error {
	args := sch.Args
	if sch.Role == tasks.RoleReply && !tool.Replier {
		return plugin.NoReplier(tool.Name)
	}
	if sch.Role != tasks.RoleReply && tool.Replier {
		return plugin.OnlyForReplies(tool.Name)
	}
	if sch.Role == tasks.RoleHandler {
		args = withEvent(args)
	}
	if err := CheckArgs(tool, args); err != nil {
		if sch.Thread != "" {
			return fmt.Errorf("%w. The arguments are in the config, under threads", err)
		}
		return fmt.Errorf("%w. The arguments of a schedule cannot be changed, so cancel it and make a new one", err)
	}
	return nil
}

// loaded returns the schedule's plugin if this very version of it is loaded.
func (t *taskTools) loaded(sch *tasks.Schedule, v plugin.Version) *plugin.Tool {
	if tool, ok := t.plugins.Lookup(sch.Plugin); ok && tool.Fingerprint() == v.Fingerprint {
		return tool
	}
	return nil
}

// problem returns what is known to keep this version from running, without
// loading it to find out.
func (t *taskTools) problem(sch *tasks.Schedule, v plugin.Version) error {
	if v.File() == "" {
		return fmt.Errorf("the plugin %s does not exist or fails to load; put it right first, or %s", sch.Plugin, orDrop(sch))
	}
	if tool := t.loaded(sch, v); tool != nil {
		return t.checkArgs(sch, tool)
	}
	if msg, failed := t.plugins.Errors()[path.Base(v.File())]; failed {
		return fmt.Errorf("the plugin %s does not exist or fails to load; put it right first, or %s. %s: %s", sch.Plugin, orDrop(sch), v.File(), msg)
	}
	return nil
}

// tryLoading makes sure that a version works, once it may be run.
func (t *taskTools) tryLoading(sch *tasks.Schedule, v plugin.Version) error {
	if t.loaded(sch, v) == nil {
		if _, failed := t.plugins.Errors()[path.Base(v.File())]; !failed {
			t.plugins.ReloadOnly(func(src plugin.Source) bool { return src.Fingerprint == v.Fingerprint })
		}
	}
	if err := t.problem(sch, v); err != nil {
		return err
	}
	if t.loaded(sch, v) == nil {
		return fmt.Errorf("%s was changed again just now, or no longer defines a plugin called %s", v.File(), sch.Plugin)
	}
	return nil
}

// resumeQuestion asks about a schedule whose plugin was changed or, if same is
// set, only the definition of a command it uses.
func (t *taskTools) resumeQuestion(sch *tasks.Schedule, file string, same bool) string {
	intro := "igor wants to resume a recurring job. Its plugin is not the version you approved before:"
	if sch.Fingerprint == "" {
		intro = "igor wants to resume a recurring job. Its file was written by hand, and no version of its plugin has been approved yet:"
	}
	if sch.Accepted != nil {
		intro = "The plugin of a recurring job was changed, and the new version was accepted automatically on " + t.Store.Show(sch.Accepted.At) + ". You can approve it yourself, or put back the version you approved before:"
	}
	if same {
		intro = "igor wants to resume a recurring job. Its plugin is the version you approved, but a command that it uses is not defined as it was then:"
	}
	if sch.Thread != "" {
		return t.threadQuestion(sch, file, same)
	}
	next, err := sch.Upcoming(t.Store.Now())
	when := "unknown"
	if err == nil {
		when = t.Store.Show(next)
	}
	secrets, commands := "", ""
	if v, ok := plugin.Read(t.plugins.Sandbox(), sch.Plugin, file); ok && file != "" {
		secrets = secretLines(t.plugins, t.plugins.ReadSecretUse(v))
		commands = commandLines(t.plugins, plugin.CommandsOf(v))
	}
	return pluginQuestion(intro, sch.Plugin, file, &sch.Work, messageLine(t.plugins.Destinations(), &sch.Work)+secrets+commands+whenLines(sch.Timing, "Next run", when)+secretsNote(secrets, &sch.Work)+resumeNotify(t.plugins.Destinations(), t.Limits, &sch.Work), keepsRunning)
}

// approveFor is approve for the record of a schedule or of a thread.
func (t *taskTools) approveFor(ctx context.Context, sch *tasks.Schedule, text, refused string) error {
	if sch.Thread == "" || t.Ask == nil {
		return t.approve(ctx, text, refused)
	}
	answer, err := t.Ask(ctx, Question{AskThread, text})
	return refusal(answer == Approve, err, refused)
}

// askChanged shows the user what changed. It returns Approve or Restore, or an
// error if they refuse. problem is set if the plugin could not be approved.
func (t *taskTools) askChanged(ctx context.Context, sch *tasks.Schedule, look *review.Review, commandNews string, problem error) (Answer, error) {
	differs := look.Text(review.QuestionLines)
	if sch.Thread != "" && sch.Fingerprint == "" {
		// There is nothing to compare it with, so commandNews has nothing to say either.
		commandNews, differs = "", "This is all of it:\n\n"+review.Code(look.Now())
	}
	text := t.resumeQuestion(sch, look.Now().File(), false) + "\n\n" + strings.TrimRight(commandNews+differs, "\n")
	if _, kept := look.Approved(); !kept || t.Ask == nil {
		return Approve, t.approveFor(ctx, sch, text, notResumed)
	}
	q := Question{AskChanged, text}
	if problem != nil {
		q = Question{AskBroken, text + "\n\nIt cannot be approved as it is: " + tasks.OneLine(problem.Error(), 500)}
	}
	answer, err := t.Ask(ctx, q)
	if err == nil && answer == Approve && problem != nil {
		answer = Refuse
	}
	return answer, refusal(answer != Refuse, err, notResumed)
}

// restore puts back the version the user approved, over whatever is there now,
// and resumes the schedule. Only the user can choose this, in answer to a
// question; no tool does it.
func (t *taskTools) restore(ctx context.Context, sch *tasks.Schedule, look *review.Review) (string, error) {
	sb := t.plugins.Sandbox()
	approved, _ := look.Approved()
	if why := sb.Commands().Unusable(plugin.CommandsOf(approved)); why != "" {
		return "", errors.New(notResumed + "for the version you approved, " + why)
	}

	type target struct {
		plugin.Script
		sum    string // of what is there now
		remove bool
	}
	var targets []target
	var lines, libs []string
	removes := false
	for _, s := range approved.Scripts {
		sum := review.SumOf(sb, s.Path)
		if manifest, ok := plugin.ManifestOf(s.Path); ok {
			// One that was added since is a part of what the plugin is made of now.
			_, had := approved.Text(manifest)
			if now := review.SumOf(sb, manifest); !had && now != tasks.Deleted {
				targets = append(targets, target{plugin.Script{Path: manifest}, now, true})
				lines, removes = append(lines, "  delete     "+tasks.OneLine(manifest, 200)+", which was not there then"), true
				if sum == plugin.Sum(s.Text) { // otherwise it is added below
					libs = append(libs, tasks.OneLine(s.Path, 200))
				}
			}
		}
		if sum == plugin.Sum(s.Text) {
			continue
		}
		targets = append(targets, target{s, sum, false})
		shown := tasks.OneLine(s.Path, 200)
		if sum == tasks.Deleted {
			lines = append(lines, "  create     "+shown+", which does not exist now")
			continue
		}
		by := ""
		for _, c := range look.Changes {
			if who := t.Store.By(c); c.Path == s.Path && who != "" {
				by = ", changed " + who
			}
		}
		lines = append(lines, "  overwrite  "+shown+by)
		if strings.HasPrefix(s.Path, plugin.LibDir+"/") {
			libs = append(libs, shown)
		}
	}

	// Checked before asking, to save the user the question, and again after it.
	check := func() error {
		if !t.ServerRunning() {
			return nil // nothing is running, whatever a record says
		}
		for _, task := range t.Store.Unfinished() {
			for _, wrote := range task.Wrote {
				for _, to := range targets {
					if task.Status == tasks.Running && wrote.Sum == "" && sb.Same(wrote.Path, to.Path) {
						return fmt.Errorf("%sthe approved version was not put back, because task %s (%s) is changing %s at this moment. Try again when it has ended, or cancel it first",
							notResumed, task.ID, tasks.OneLine(task.Name(), 60), to.Path)
					}
				}
			}
		}
		return nil
	}
	if err := check(); err != nil {
		return "", err
	}

	text := fmt.Sprintf("igor will put back the version of %s that you approved. In the workspace it will:\n%s\n\n", sch.Plugin, strings.Join(lines, "\n"))
	if removes {
		text += "What the files it overwrites or deletes hold now will be lost. igor keeps no copy of that."
	} else {
		text += "What the files it overwrites hold now will be lost. igor keeps no copy of that."
	}
	if len(libs) > 0 {
		text += " Every other plugin that imports " + strings.Join(libs, " or ") + " will get the old version of it too."
	}
	if sch.Thread != "" {
		text += "\n\nThe thread " + sch.Thread + " then carries on with the version you approved."
	} else {
		text += "\n\nThe schedule then carries on with the version you approved."
	}
	if news := CommandChanges(sb, sch.Commands, approved); news != "" {
		text += "\n\n" + strings.TrimRight(news, "\n")
	}
	answer, err := t.Ask(ctx, Question{AskOverwrite, text})
	if err := refusal(answer == Approve, err, notResumed+"nothing was overwritten: "); err != nil {
		return "", err
	}

	if err := check(); err != nil {
		return "", err
	}
	for _, to := range targets {
		if review.SumOf(sb, to.Path) != to.sum {
			return "", fmt.Errorf("%s%s was changed while you were being asked, so nothing was overwritten. Look at it again", notResumed, to.Path)
		}
	}
	// The plugin itself last: until then it is not the approved version, and
	// nothing will run it.
	var done []string
	for i := len(targets) - 1; i >= 0; i-- {
		to := targets[i]
		put := func() error { return sb.WriteFile(to.Path, to.Text) }
		if to.remove {
			put = func() error { return sb.RemoveFile(to.Path) }
		}
		if err := put(); err != nil {
			so := "Nothing was overwritten."
			if len(done) > 0 {
				so = "Already put back: " + strings.Join(done, ", ") + "."
			}
			return "", fmt.Errorf("%s%w. %s", notResumed, err, so)
		}
		done = append(done, to.Path)
	}
	if now, _ := plugin.Read(sb, sch.Plugin, approved.File()); now.Fingerprint != approved.Fingerprint {
		return "", errors.New(notResumed + "the files were put back, but something changed them again at once. Look at them again")
	}
	said, err := t.resume(sch.ID, approved, true)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Put back the approved version of %s, as the user chose (%s). %s", sch.Plugin, strings.Join(done, ", "), said), nil
}
