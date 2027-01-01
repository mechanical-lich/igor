package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file is about naming where igor-server sends the outcome of scheduled and
// background work: a destination in the user's config, or a notification plugin.

// OpenNotifier loads a notification plugin as it is now, and no other, for sending
// to it or to a destination that it serves; name is that of either. It is for sending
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
	through := cfg.Destinations.PluginOf(name)
	plugins.ReloadOnly(func(src plugin.Source) bool { return src.MayDefine(through) && (ready == nil || ready(sb, src)) })
	return plugins, nil
}

// DestinationWarnings are things about the destinations in the config that the user
// should know when a program starts. It is not an error that a plugin is missing, as igor
// may be about to write it. To find out, the notification plugins are loaded, as they
// are when something is sent.
func DestinationWarnings(cfg config.Config, store *tasks.Store) []string {
	var out []string
	for _, d := range cfg.Destinations {
		plugins, err := OpenNotifier(cfg, store, d.Name, "", nil)
		if err != nil {
			return append(out, "the destinations in the config could not be checked: "+err.Error())
		}
		if _, _, err := plugins.SendTo(d.Name); err != nil {
			out = append(out, err.Error())
		}
		file := plugin.FileOf(d.Name)
		if _, there := plugins.Sandbox().ModTime(file); there {
			out = append(out, fmt.Sprintf("%s has the name of the destination %s in the config, so it cannot be used as a plugin. Rename one of them", file, d.Name))
		}
		plugins.Sandbox().Close()
	}
	return out
}

// SendProgressFromChat has what plugins send with notify() go to the user's
// default destination, or through the default notification plugin. There is no job behind it that could name another.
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
//
// It is about the tools that have work done later, so a role without any gets nothing.
func notifyPrompt(t told, limits config.Tasks) string {
	if !t.has(startingTools...) {
		return ""
	}
	plugins, write := t.plugins, t.write
	destinations, is := plugins.Destinations(), notifierIs
	if len(destinations) > 0 {
		is += notifierDestinations
	}
	var names []string
	for _, t := range plugins.Notifiers() {
		names = append(names, t.Name)
	}
	if len(names) == 0 {
		if !write {
			if t.role.EveryPlugin() || len(destinations) == 0 {
				return ""
			}
			// It does not have the plugin that serves them, and need not know of it.
			return "igor-server can send what scheduled and background work produces to one of the user's destinations: give its name as notify to " + t.starters() +
				". The work itself then sends nothing. There are: " + destinationNames(destinations) + "."
		}
		return "To have what scheduled or background work produces sent to a service such as Discord or Slack, write a notification plugin, which " + is +
			"; test it with run_plugin and a text, then give its name as notify when you schedule or queue the work." + destinationList(destinations)
	}
	text := "igor-server can send what scheduled and background work produces, and its failures, through a notification plugin: give its name as notify to " + t.starters() + ". The work itself then sends nothing. There are: " + strings.Join(names, ", ") + "."
	text += destinationList(destinations)
	if to := limits.NotifyThrough(""); to != "" {
		text += " Without notify, " + to + " is used."
	}
	if write {
		text += " Another one is an ordinary plugin that " + is + "."
	}
	return text
}

// notifierDestinations is what comes after that if the user has destinations.
const notifierDestinations = "; for a destination also gets args destination, its name, and to, a map of its fields"

// destinationList tells the model which destinations there are, and nothing of what is
// in them. It is empty if there are none.
func destinationList(all config.Destinations) string {
	if len(all) == 0 {
		return ""
	}
	return " notify can also be one of the user's destinations: " + destinationNames(all) + "."
}

func destinationNames(all config.Destinations) string {
	names := make([]string, len(all))
	for i, d := range all {
		names[i] = d.Name
		if about := tasks.OneLine(d.Description, 200); about != "" {
			names[i] += " (" + about + ")"
		}
	}
	return strings.Join(names, ", ")
}

// notifyNews is what the result of writing a notification plugin says about it.
func notifyNews(t *plugin.Tool, to told) string {
	if !t.Notifier || !to.has(startingTools...) {
		return ""
	}
	return ". It is a notification plugin: to have work send its results through it, give its name as notify to " + to.starters()
}

// starters names the tools that have work done later, as in "a or b".
func (t told) starters() string {
	return oneOf(slices.DeleteFunc(slices.Clone(startingTools), func(name string) bool { return !t.has(name) }))
}

// withNotify adds a parameter for the destination or notification plugin to a tool, if
// there is one to name.
func (t *taskTools) withNotify(params map[string]any) map[string]any {
	def := t.Limits.NotifyThrough("")
	destinations := t.plugins.Destinations()
	if len(t.plugins.Notifiers()) == 0 && len(destinations) == 0 && def == "" {
		return params
	}
	what := "The notification plugin to send the outcome through"
	if len(destinations) > 0 {
		what = "The destination or notification plugin to send the outcome to"
	}
	about := what + ". Leave it out to send nothing"
	if def != "" {
		about = what + ". Leave it out for the user's default, " + def + `; give "none" to send nothing`
	}
	params["properties"].(map[string]any)["notify"] = map[string]any{"type": "string", "description": about}
	return params
}

// sendTo is where the outcome of some work goes. The destination is nil if a plugin was
// named, and the plugin is nil if nothing is sent.
type sendTo struct {
	plugin      *plugin.Tool
	destination *config.Destination
}

// String is what comes after "sent".
func (to sendTo) String() string {
	if to.destination != nil {
		return "to " + to.destination.Name + " through " + to.plugin.Name
	}
	return "through " + to.plugin.Name
}

// destinationText is a destination in a question for the user, with all of what the
// plugin is told of it.
func destinationText(d config.Destination) string {
	text := "the destination " + d.Name
	if about := tasks.OneLine(d.Description, 200); about != "" {
		text += " (" + about + ")"
	}
	if details := d.Details(); details != "" {
		text += ", which is " + tasks.OneLine(details, 10_000)
	}
	return text
}

// messageLine is the part of a question about a notification plugin that is itself
// scheduled which says where it will send to, if its arguments name a destination.
func messageLine(destinations config.Destinations, work *tasks.Work) string {
	var args map[string]any
	_ = json.Unmarshal(work.Args, &args)
	name, _ := args[plugin.DestinationArg].(string)
	d, ok := destinations.Find(strings.TrimSpace(name))
	if !ok || d.Plugin != work.Plugin {
		return ""
	}
	return "  Sends to:   " + destinationText(d) + "\n"
}

// chooseNotify works out where the outcome of some work goes, and makes sure that
// it can: nobody is there to ask when it is sent. named is what goes on the record.
// The plugin is nil if nothing is sent.
func chooseNotify(ctx context.Context, plugins *plugin.Registry, limits config.Tasks, given string) (named string, to sendTo, err error) {
	given = strings.TrimSpace(given)
	if strings.EqualFold(given, config.NoNotify) {
		return config.NoNotify, sendTo{}, nil
	}
	name := limits.NotifyThrough(given)
	if name == "" {
		return given, sendTo{}, nil
	}
	find := plugins.SendTo
	if given == "" { // it is the user who chose it
		find = plugins.SendToDefault
	}
	if to.plugin, to.destination, err = find(name); err != nil {
		if given == "" {
			return "", sendTo{}, fmt.Errorf(`the user's config has "notify": %q for all such work, but %w. Tell the user, or give "none" as notify to send nothing`, name, err)
		}
		return "", sendTo{}, fmt.Errorf(`%w. Leave out notify if the results need not be sent anywhere`, err)
	}
	if why := plugins.Sandbox().Commands().Unusable(to.plugin.Commands()); why != "" {
		return "", sendTo{}, fmt.Errorf("the notification plugin %s could not be used: %s", to.plugin.Name, why)
	}
	return given, to, plugins.CheckSecrets(ctx, to.plugin)
}

// notifyLines is the part of a question about work that says where its outcome is
// sent, or "" if there is nothing to say.
func (t *taskTools) notifyLines(named string, to sendTo) string {
	if to.plugin == nil {
		if named == config.NoNotify && t.Limits.NotifyThrough("") != "" {
			return "\n  Results:    in the inbox only; they are not sent anywhere"
		}
		return ""
	}
	with := to.plugin
	text := "\n  Results:    sent through the notification plugin " + with.Name
	if to.destination != nil {
		text = "\n  Results:    sent to " + destinationText(*to.destination)
		if named == "" {
			text += ", your default"
		}
		text += "\n  Through:    the notification plugin " + with.Name
	}
	if with.File != "" {
		text += " (" + tasks.OneLine(with.File, 200) + ")"
	}
	if named == "" && to.destination == nil {
		text += ", your default"
	}
	text += ", with failures, pauses and what its plugins send with notify(). It is not asked about again if its code changes, unless it uses a secret"
	if to.destination != nil {
		text += ", nor if you change the destination in the config"
	}
	if used := secretLines(t.plugins, with.Secrets()) + commandLines(t.plugins, with.Commands()); used != "" {
		text += "\n  " + strings.ReplaceAll(strings.TrimRight(used, "\n"), "\n", "\n  ")
	}
	return text
}

// resumeNotify is the same for a schedule that is to be resumed, whose plugins may
// not be loaded.
func resumeNotify(destinations config.Destinations, limits config.Tasks, work *tasks.Work) string {
	to := limits.NotifyThrough(work.Notify)
	if to == "" {
		return ""
	}
	if d, ok := destinations.Find(to); ok {
		return "\n  Results:    sent to " + destinationText(d) + ", through the notification plugin " + d.Plugin + ", with failures and pauses"
	}
	return "\n  Results:    sent through the notification plugin " + tasks.OneLine(to, 64) + ", with failures and pauses"
}

// ServerKnows is for the user, who may have changed a destination that igor, which has
// just read the config, already knows as it is now.
const ServerKnows = "igor-server is running and knows the destinations as they were in the config when it started. If you have changed them since, restart it."

// SetNotify has the outcome of a schedule or an unfinished task sent to another
// destination or through another notification plugin from now on, or nowhere with "none". "default" goes
// back to what the config says. If the plugin uses a secret that is not approved,
// the user is asked. The plugins have to be loaded.
func SetNotify(ctx context.Context, opts TaskOptions, plugins *plugin.Registry, id, name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New(`give the name of a destination or a notification plugin, "none" or "default"`)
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
	if strings.EqualFold(strings.TrimSpace(name), config.DefaultNotify) {
		name = ""
	}
	named, to, err := chooseNotify(ctx, plugins, opts.Limits, name)
	if err != nil {
		return "", fmt.Errorf("nothing was changed: %w", err)
	}
	if err := opts.Store.SetNotify(id, named); err != nil {
		return "", err
	}
	if to.plugin == nil {
		return "What comes of " + id + " is not sent anywhere from now on. The inbox still shows it.", nil
	}
	said := "What comes of " + id + " is sent " + to.String() + " from now on."
	if to.destination != nil && opts.ServerRunning != nil && opts.ServerRunning() {
		said += " " + ServerKnows
	}
	return said, nil
}
