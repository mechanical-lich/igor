package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file is about the sources in the user's config, as far as the user is asked about
// them. The plugins of a source have records like those of schedules, so approving one is
// resuming that record, with questions of its own. No tool of the model's does that.

// StartSource shows the user what they have not approved yet of a source, and has it run
// from now on. It is also for one that they had stopped, or that has given up. It runs
// none of its plugins. The records of the source have to be there; see
// tasks.Store.SyncSource.
func StartSource(ctx context.Context, opts TaskOptions, plugins *plugin.Registry, name string) (string, error) {
	src, ok := opts.Store.Source(name)
	if !ok {
		return "", fmt.Errorf("there is no source named %q", tasks.OneLine(name, 64))
	}
	wasStopped := src.Main.Stopped
	var said []string
	// The plugin that gets the events comes first. As long as that is not approved, the
	// source does not run.
	for _, sch := range []*tasks.Schedule{src.Handler, src.Main} {
		if sch == nil {
			continue
		}
		one, err := ResumeSchedule(ctx, opts, plugins, sch.ID)
		switch {
		case errors.Is(err, errNothing):
		case err != nil:
			return "", err
		default:
			said = append(said, one)
		}
	}
	if conf, ok := plugins.EventSources().Find(name); ok && conf.Rule.Do == config.DoNotify {
		more, err := approveSender(ctx, opts, plugins, conf.Rule.To)
		if err != nil {
			return "", err
		}
		if more != "" {
			said = append(said, more)
		}
	}
	if src, ok = opts.Store.Source(name); !ok {
		return "", fmt.Errorf("the source %s was taken out of the config meanwhile", name)
	}
	if waits := src.Waits(); waits != nil {
		return "", fmt.Errorf("the source %s does not run yet: %s", name, waits.PausedReason)
	}
	switch {
	case len(said) == 0:
		said = append(said, "There was nothing to approve or to start: the source "+name+" is as it should be.")
	case src.Main.Role == tasks.RoleTimer:
		said = append(said, fmt.Sprintf("The source %s runs %s, next %s.", name, src.Main.InWords(), opts.Store.NextRunText(src.Main)))
	case wasStopped:
		said = append(said, "The source "+name+" is started again.")
	default:
		said = append(said, "The source "+name+" runs for as long as igor-server does.")
	}
	said = append(said, "If you have changed it in the config since igor-server started, restart that.")
	return strings.Join(said, "\n"), nil
}

// approveSender asks the user about the plugin that sends the events, if it uses a secret
// and they have not been asked: when an event comes there is nobody to ask, and it would
// be lost.
func approveSender(ctx context.Context, opts TaskOptions, plugins *plugin.Registry, to string) (string, error) {
	name := plugins.Destinations().PluginOf(to)
	v, ok := plugin.Read(plugins.Sandbox(), name, "")
	if !ok {
		return fmt.Sprintf("But there is no plugin named %s yet, which its events are to be sent through. Until there is, they are lost.", name), nil
	}
	if len(plugins.ReadSecretUse(v).Names) == 0 {
		return "", nil
	}
	said, err := ApproveSecrets(ctx, opts, plugins, name)
	if err != nil {
		return "", fmt.Errorf("the events of the source could not be sent: %w", err)
	}
	return said, nil
}

func approvedOfSource(sch *tasks.Schedule) string {
	return fmt.Sprintf("The plugin %s is approved as it is now. If its code changes, the source %s stops until you have looked at that.", sch.Plugin, sch.Source)
}

// orDrop is what else the user can do about a plugin that does not work.
func orDrop(sch *tasks.Schedule) string {
	if sch.Source != "" {
		return "take the source " + sch.Source + " out of the config"
	}
	return "cancel the schedule"
}

// withEvent adds the event to the arguments of the plugin that gets it, for checking them.
func withEvent(args json.RawMessage) json.RawMessage {
	all := map[string]json.RawMessage{}
	_ = json.Unmarshal(args, &all)
	all[config.EventArg] = json.RawMessage("{}")
	out, _ := json.Marshal(all)
	return out
}

// sourceQuestion is resumeQuestion for a plugin of a source.
func (t *taskTools) sourceQuestion(sch *tasks.Schedule, file string, same bool) string {
	var intro string
	switch {
	case same:
		intro = "igor wants to run a source in your config. Its plugin is the version you approved, but a command that it uses is not defined as it was then:"
	case sch.Fingerprint == "" && sch.Role == tasks.RoleHandler:
		intro = "Your config gives the events of a source to a plugin that you have not approved for this yet:"
	case sch.Fingerprint == "":
		intro = "Your config has a source with a plugin that you have not approved for this yet:"
	default:
		intro = "A plugin of a source in your config is not the version you approved before:"
	}
	what := "  Source:     " + sch.Source + "\n  When:       " + sch.InWords()
	if sch.Role == tasks.RoleContinuous {
		what += ", with no limit on its time, whenever igor-server runs"
	}
	after := "It does so from now on, whenever igor-server is running, until you stop the source or take it out of the config. If the code changes, igor stops the source and asks you again."
	if conf, ok := t.plugins.EventSources().Find(sch.Source); ok {
		what += "\n  Events:     "
		if conf.Rule.Do == config.DoNotify {
			what += "the text of each is sent " + ruleTo(t.plugins.Destinations(), conf.Rule.To)
		} else {
			what += "each is given to the plugin " + conf.Rule.Plugin
		}
		what += fmt.Sprintf(", at most %d an hour", conf.MaxPerHour)
	}
	if sch.Role == tasks.RoleHandler {
		what += "\n  NOTE:       an event can hold text from outsiders, such as a line of a log. The plugin gets it as the argument " + config.EventArg + "."
	}
	used := ""
	if v, ok := plugin.Read(t.plugins.Sandbox(), sch.Plugin, file); ok && file != "" {
		used = secretLines(t.plugins, t.plugins.ReadSecretUse(v)) + commandLines(t.plugins, plugin.CommandsOf(v))
	}
	return pluginQuestion(intro, sch.Plugin, file, &sch.Work, used+what, after)
}

func ruleTo(destinations config.Destinations, to string) string {
	if d, ok := destinations.Find(to); ok {
		return "to " + destinationText(d) + ", through the notification plugin " + d.Plugin
	}
	return "through the notification plugin " + to
}

// SourceWarnings are things about the sources in the config that the user should know when
// a program starts: that there is nothing to send their events with.
func SourceWarnings(cfg config.Config, store *tasks.Store) []string {
	var out []string
	for _, src := range cfg.EventSources {
		if src.Rule.Do != config.DoNotify {
			continue
		}
		if _, is := cfg.Destinations.Find(src.Rule.To); is {
			continue // DestinationWarnings has looked at it
		}
		plugins, err := OpenNotifier(cfg, store, src.Rule.To, "", nil)
		if err != nil {
			return append(out, "the sources in the config could not be checked: "+err.Error())
		}
		if _, _, err := plugins.SendTo(src.Rule.To); err != nil {
			out = append(out, fmt.Sprintf("the events of the source %s cannot be sent: %s", src.Name, err))
		}
		plugins.Sandbox().Close()
	}
	return out
}
