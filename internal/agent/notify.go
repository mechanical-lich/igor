package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file is about naming the notification plugin that igor-server sends the
// outcome of scheduled and background work through.

// OpenNotifier loads a notification plugin as it is now, and no other, for sending
// something with nobody to ask: if it uses a secret that is not approved, it does not
// run, and waits for approval in the inbox. ready may refuse to load a script; nil is no objection. Close
// the sandbox of what is returned.
func OpenNotifier(cfg config.Config, store *tasks.Store, name, taskID string, ready func(*sandbox.Sandbox, plugin.Source) bool) (*plugin.Registry, error) {
	sb, err := sandbox.New(cfg)
	if err != nil {
		return nil, err
	}
	plugins, err := plugin.Open(sb, cfg)
	if err != nil {
		sb.Close()
		return nil, err
	}
	ReserveTaskTools(plugins)
	GuardSecrets(plugins, TaskOptions{Store: store, Limits: cfg.Tasks}, taskID)
	plugins.ReloadOnly(func(src plugin.Source) bool { return src.MayDefine(name) && (ready == nil || ready(sb, src)) })
	return plugins, nil
}

// SendProgressFromChat has what plugins send with notify() go through the user's
// default notification plugin. There is no job behind it that could name another.
func SendProgressFromChat(plugins *plugin.Registry, cfg config.Config, store *tasks.Store) {
	run, count := 0, 0
	plugins.OnNotify(func(ctx context.Context, p plugin.Progress) error {
		if p.Run != run {
			run, count = p.Run, 0
		}
		to := cfg.Tasks.NotifyThrough("")
		if to == "" {
			return errors.New("this is not a scheduled or background run, and the user has set no default notification plugin (tasks.notify in the config)")
		}
		if count++; count > cfg.Tasks.MaxProgressMessages {
			return OverProgressLimit(cfg.Tasks)
		}
		defer p.Pause()()
		with, err := OpenNotifier(cfg, store, to, "", nil)
		if err != nil {
			return err
		}
		defer with.Sandbox().Close()
		_, err = with.Notify(ctx, to, plugin.Notice{
			Title: p.Plugin, Text: plugin.CutNotice(p.Text, plugin.MaxNotice, ""), Status: plugin.NoticeProgress, Time: store.Now(),
		})
		return err
	})
}

// OverProgressLimit is why a message is dropped that comes after the last one allowed.
func OverProgressLimit(limits config.Tasks) error {
	return fmt.Errorf("one run may send %d messages, the limit set by tasks.max_progress_messages", limits.MaxProgressMessages)
}

const notifierIs = `has "notifier": true in its manifest and no params, gets args title, text, status ("done", "failed", "paused", "progress" or "message"), id, job and time, and raises an error if sending fails`

// notifyPrompt tells the model about that. With no notification plugin it is one
// sentence, on how to write one, and nothing for a model that cannot. It is made
// when a chat starts, like the list of secrets. Of a plugin written later the model
// is told in the result of writing it.
func notifyPrompt(plugins *plugin.Registry, limits config.Tasks, write bool) string {
	var names []string
	for _, t := range plugins.Notifiers() {
		names = append(names, t.Name)
	}
	if len(names) == 0 {
		if !write {
			return ""
		}
		return "To have what scheduled or background work produces sent to a service such as Discord or Slack, write a notification plugin, which " + notifierIs +
			"; test it with run_plugin and a text, then give its name as notify when you schedule or queue the work."
	}
	text := "igor-server can send what scheduled and background work produces, and its failures, through a notification plugin: give its name as notify to schedule_plugin, schedule_prompt or start_background_task. The work itself then sends nothing. There are: " + strings.Join(names, ", ") + "."
	if to := limits.NotifyThrough(""); to != "" {
		text += " Without notify, " + to + " is used."
	}
	if write {
		text += " Another one is an ordinary plugin that " + notifierIs + "."
	}
	return text
}

// notifyNews is what the result of writing a notification plugin says about it.
func notifyNews(t *plugin.Tool) string {
	if !t.Notifier {
		return ""
	}
	return ". It is a notification plugin: to have work send its results through it, give its name as notify to schedule_plugin, schedule_prompt or start_background_task"
}

// withNotify adds a parameter for the notification plugin to a tool, if there is
// one to name.
func (t *taskTools) withNotify(params map[string]any) map[string]any {
	def := t.Limits.NotifyThrough("")
	if len(t.plugins.Notifiers()) == 0 && def == "" {
		return params
	}
	about := "The notification plugin to send the outcome through. Leave it out to send nothing"
	if def != "" {
		about = "The notification plugin to send the outcome through. Leave it out for the user's default, " + def + `; give "none" to send nothing`
	}
	params["properties"].(map[string]any)["notify"] = map[string]any{"type": "string", "description": about}
	return params
}

// chooseNotify works out where the outcome of some work goes, and makes sure that
// it can: nobody is there to ask when it is sent. named is what goes on the record.
// The plugin is nil if nothing is sent.
func chooseNotify(ctx context.Context, plugins *plugin.Registry, limits config.Tasks, given string) (named string, to *plugin.Tool, err error) {
	given = strings.TrimSpace(given)
	if strings.EqualFold(given, config.NoNotify) {
		return config.NoNotify, nil, nil
	}
	name := limits.NotifyThrough(given)
	if name == "" {
		return given, nil, nil
	}
	if to, err = plugins.Notifier(name); err != nil {
		if given == "" {
			return "", nil, fmt.Errorf(`the user's config has "notify": %q for all such work, but %w. Tell the user, or give "none" as notify to send nothing`, name, err)
		}
		return "", nil, fmt.Errorf(`%w. Leave out notify if the results need not be sent anywhere`, err)
	}
	if why := plugins.Sandbox().Commands().Unusable(to.Commands()); why != "" {
		return "", nil, fmt.Errorf("the notification plugin %s could not be used: %s", to.Name, why)
	}
	return given, to, plugins.CheckSecrets(ctx, to)
}

// notifyLines is the part of a question about work that says where its outcome is
// sent, or "" if there is nothing to say.
func (t *taskTools) notifyLines(named string, to *plugin.Tool) string {
	if to == nil {
		if named == config.NoNotify && t.Limits.NotifyThrough("") != "" {
			return "\n  Results:    in the inbox only; they are not sent anywhere"
		}
		return ""
	}
	text := "\n  Results:    sent through the notification plugin " + to.Name
	if to.File != "" {
		text += " (" + tasks.OneLine(to.File, 200) + ")"
	}
	if named == "" {
		text += ", your default"
	}
	text += ", with failures, pauses and what its plugins send with notify(). It is not asked about again if its code changes, unless it uses a secret"
	if used := secretLines(t.plugins, to.Secrets()) + commandLines(t.plugins, to.Commands()); used != "" {
		text += "\n  " + strings.ReplaceAll(strings.TrimRight(used, "\n"), "\n", "\n  ")
	}
	return text
}

// resumeNotify is the same for a schedule that is to be resumed, whose plugins may
// not be loaded.
func resumeNotify(limits config.Tasks, work *tasks.Work) string {
	to := limits.NotifyThrough(work.Notify)
	if to == "" {
		return ""
	}
	return "\n  Results:    sent through the notification plugin " + tasks.OneLine(to, 64) + ", with failures and pauses"
}

// SetNotify has the outcome of a schedule or an unfinished task sent through
// another notification plugin from now on, or nowhere with "none". "default" goes
// back to what the config says. If the plugin uses a secret that is not approved,
// the user is asked. The plugins have to be loaded.
func SetNotify(ctx context.Context, opts TaskOptions, plugins *plugin.Registry, id, name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New(`give the name of a notification plugin, "none" or "default"`)
	}
	if strings.HasPrefix(id, "s-") {
		if _, err := opts.Store.Schedule(id); err != nil {
			return "", err
		}
	} else if task, err := opts.Store.Task(id); err != nil {
		return "", err
	} else if err := task.MayChangeNotify(); err != nil {
		return "", err
	}
	if strings.EqualFold(strings.TrimSpace(name), "default") {
		name = ""
	}
	named, to, err := chooseNotify(ctx, plugins, opts.Limits, name)
	if err != nil {
		return "", fmt.Errorf("nothing was changed: %w", err)
	}
	if err := opts.Store.SetNotify(id, named); err != nil {
		return "", err
	}
	if to == nil {
		return "What comes of " + id + " is not sent anywhere from now on. The inbox still shows it.", nil
	}
	return "What comes of " + id + " is sent through " + to.Name + " from now on.", nil
}
