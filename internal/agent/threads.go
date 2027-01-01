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

// This file is about the threads in the user's config, as far as the user is asked about
// them. The plugins of a thread have records like those of schedules, so approving one is
// resuming that record, with questions of its own. No tool of the model's does that.

// StartThread shows the user what they have not approved yet of a thread, and has it run
// from now on. It is also for one that they had stopped, or that has given up. It runs
// none of its plugins. The records of the thread have to be there; see
// tasks.Store.SyncThread.
func StartThread(ctx context.Context, opts TaskOptions, plugins *plugin.Registry, name string) (string, error) {
	th, ok := opts.Store.Thread(name)
	if !ok {
		return "", fmt.Errorf("there is no thread named %q", tasks.OneLine(name, 64))
	}
	wasStopped := th.Main.Stopped
	var said []string
	// The plugin that gets the events comes first. As long as that is not approved, the
	// thread does not run.
	for _, sch := range []*tasks.Schedule{th.Handler, th.Main} {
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
	if conf, ok := plugins.Threads().Find(name); ok && conf.Rule.Do == config.DoNotify {
		more, err := approveSender(ctx, opts, plugins, conf.Rule.To)
		if err != nil {
			return "", err
		}
		if more != "" {
			said = append(said, more)
		}
	}
	if th, ok = opts.Store.Thread(name); !ok {
		return "", fmt.Errorf("the thread %s was taken out of the config meanwhile", name)
	}
	if waits := th.Waits(); waits != nil {
		return "", fmt.Errorf("the thread %s does not run yet: %s", name, waits.PausedReason)
	}
	switch {
	case len(said) == 0:
		said = append(said, "There was nothing to approve or to start: the thread "+name+" is as it should be.")
	case wasStopped:
		said = append(said, "The thread "+name+" is started again.")
	default:
		said = append(said, "The thread "+name+" runs for as long as igor-server does.")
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
		return "", fmt.Errorf("the events of the thread could not be sent: %w", err)
	}
	return said, nil
}

func approvedOfThread(sch *tasks.Schedule) string {
	return fmt.Sprintf("The plugin %s is approved as it is now. If its code changes, the thread %s stops until you have looked at that.", sch.Plugin, sch.Thread)
}

// orDrop is what else the user can do about a plugin that does not work.
func orDrop(sch *tasks.Schedule) string {
	if sch.Thread != "" {
		return "take the thread " + sch.Thread + " out of the config"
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

// threadQuestion is resumeQuestion for a plugin of a thread.
func (t *taskTools) threadQuestion(sch *tasks.Schedule, file string, same bool) string {
	var intro string
	switch {
	case same:
		intro = "igor wants to run a thread in your config. Its plugin is the version you approved, but a command that it uses is not defined as it was then:"
	case sch.Fingerprint == "" && sch.Role == tasks.RoleHandler:
		intro = "Your config gives the events of a thread to a plugin that you have not approved for this yet:"
	case sch.Fingerprint == "" && sch.Role == tasks.RoleReply:
		intro = "Your config has the answers to messages sent by a plugin that you have not approved for this yet:"
	case sch.Fingerprint == "":
		intro = "Your config has a thread with a plugin that you have not approved for this yet:"
	default:
		intro = "A plugin of a thread in your config is not the version you approved before:"
	}
	what := "  Thread:     " + sch.Thread + "\n  When:       " + sch.InWords()
	if sch.Role == tasks.RoleThread {
		what += ", with no limit on its time, whenever igor-server runs"
	}
	after := "It does so from now on, whenever igor-server is running, until you stop the thread or take it out of the config. If the code changes, igor stops the thread and asks you again."
	if conf, ok := t.plugins.Threads().Find(sch.Thread); ok {
		what += "\n  Events:     "
		switch conf.Rule.Do {
		case config.DoNotify:
			what += "the text of each is sent " + ruleTo(t.plugins.Destinations(), conf.Rule.To)
		case config.DoRun:
			what += "each is given to the plugin " + conf.Rule.Plugin
		case config.DoAsk:
			what += "each is a message that the model answers in the role " + conf.Rule.Ask.InRole + ", with nobody watching"
		}
		what += fmt.Sprintf(", at most %d an hour", conf.MaxPerHour)
		if conf.Rule.Do == config.DoAsk {
			what += t.askLines(conf.Rule.Ask)
		}
	}
	if sch.Role == tasks.RoleReply {
		what += "\n  NOTE:       it sends what the model answers, and igor does not see where to. That is up to its code."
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

// askLines say who may ask, what the model may use for them, and who sends the answers.
func (t *taskTools) askLines(rule *config.AskRule) string {
	text := "\n  Allowed:    " + tasks.OneLine(rule.Who(), 2000)
	if i := slices.IndexFunc(t.Roles, func(r config.Role) bool { return r.Name == rule.InRole }); i >= 0 {
		limited, _ := t.Roles[i].ForMessages()
		text += "\n  Can use:    " + tasks.OneLine(limited.May(), 2000)
	}
	return text + "\n  Answers:    are sent by the plugin " + rule.Reply
}

func ruleTo(destinations config.Destinations, to string) string {
	if d, ok := destinations.Find(to); ok {
		return "to " + destinationText(d) + ", through the notification plugin " + d.Plugin
	}
	return "through the notification plugin " + to
}

// ThreadWarnings are things about the threads in the config that the user should know when
// a program starts: that there is nothing to send their events with.
func ThreadWarnings(cfg config.Config, store *tasks.Store) []string {
	var out []string
	for _, th := range cfg.Threads {
		if th.Rule.Do == config.DoAsk {
			out = append(out, askWarnings(cfg, th)...)
			continue
		}
		if th.Rule.Do != config.DoNotify {
			continue
		}
		if _, is := cfg.Destinations.Find(th.Rule.To); is {
			continue // DestinationWarnings has looked at it
		}
		plugins, err := OpenNotifier(cfg, store, th.Rule.To, "", nil)
		if err != nil {
			return append(out, "the threads in the config could not be checked: "+err.Error())
		}
		if _, _, err := plugins.SendTo(th.Rule.To); err != nil {
			out = append(out, fmt.Sprintf("the events of the thread %s cannot be sent: %s", th.Name, err))
		}
		plugins.Sandbox().Close()
	}
	return out
}

// askWarnings are those about a thread whose messages the model answers. The reply plugin is
// read and not run, as it may not be approved.
func askWarnings(cfg config.Config, th config.Thread) []string {
	var out []string
	rule := th.Rule.Ask
	say := func(format string, args ...any) {
		out = append(out, "the thread "+th.Name+" "+fmt.Sprintf(format, args...))
	}
	role, err := cfg.FindRole(rule.InRole)
	if err != nil {
		return []string{err.Error()}
	}
	limited, without := role.ForMessages()
	if len(without) > 0 {
		say("answers messages in the role %s, but without %s: no message from outside may use those", role.Name, strings.Join(without, ", "))
	}
	if limited.EveryPlugin() {
		say("lets those who write to it use every plugin there is, now and later, also those that send notifications, as the role %s does. A role that names its plugins is safer", role.Name)
	}
	if limited.Has(config.RunCommandTool) && len(cfg.Commands.List()) > 0 {
		say("lets those who write to it have your commands run, as the role %s has %s", role.Name, config.RunCommandTool)
	}
	if len(rule.Senders) == 0 || len(rule.Places) == 0 {
		say(`answers nobody yet: "allow" in its rule needs both "senders" and "places". What igor-server prints about a message that it refuses names both`)
	}
	if slices.Contains(rule.Senders, config.Everything) {
		say("answers ANYONE who writes, %s", strings.TrimPrefix(rule.Who(), "ANYONE, "))
	}
	sb, err := sandbox.New(cfg)
	if err != nil {
		return append(out, "the threads in the config could not be checked: "+err.Error())
	}
	defer sb.Close()
	if v, ok := plugin.Read(sb, rule.Reply, ""); !ok {
		say("has no plugin to answer with: there is none named %s yet", rule.Reply)
	} else if !strings.Contains(v.Scripts[0].Text, `"`+plugin.ReplierKey+`"`) {
		say("cannot answer: %s", plugin.NoReplier(rule.Reply))
	}
	return out
}
