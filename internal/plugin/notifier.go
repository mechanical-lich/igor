package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

// A notification plugin sends what igor-server has to tell the user somewhere
// else, such as a channel of a chat service. It is an ordinary plugin whose
// manifest has "notifier": true. igor-server calls it with a Notice after a run.
//
// The marker is not called "notify", because that is what a plugin with a summary
// returns to say whether there is anything to report. One word for both would have
// a model put it in the wrong place, and nothing would tell it.
//
// It can be called like any other plugin too, with a text and perhaps a title. The
// rest of the arguments are then filled in, so that its code can count on them.
//
// Where it sends to can be a destination that the user defined in the config. The
// plugin then gets the name of that and its fields as well. They come from the config
// in every case. Whoever else calls the plugin can give a name and nothing more, so
// that no model can send to a place that the user did not choose.

// NotifierKey marks a notification plugin in its manifest.
const NotifierKey = "notifier"

// What a Notice is about.
const (
	NoticeDone   = "done"   // a run finished, and the text is its result
	NoticeFailed = "failed" // a run failed, and the text is the error
	NoticePaused = "paused" // a schedule was paused, and the text is why
	// NoticeProgress is for a message that a plugin sent while its run goes on.
	NoticeProgress = "progress"
	NoticeEvent    = "event"   // a thread reported something, and the text is what
	NoticeMessage  = "message" // no run, but something the user asked to have sent
)

// Notice is what a notification plugin is given.
type Notice struct {
	Title  string    `json:"title"` // a heading
	Text   string    `json:"text"`
	Status string    `json:"status"`
	ID     string    `json:"id"`  // of the task or schedule, or empty for a message
	Job    string    `json:"job"` // its title, or empty for a message
	Time   time.Time `json:"-"`
}

// NoticeArgs are the names of the arguments.
var NoticeArgs = []string{"title", "text", "status", "id", "job", "time"}

// The arguments that a notification plugin has besides those if it sends to a
// destination. Otherwise neither is there.
const (
	DestinationArg = "destination" // its name
	ToArg          = "to"          // a map of its fields, which can be empty
)

// args are the arguments. to is nil if a plugin was named and not a destination.
func (n Notice) args(to *config.Destination) (string, error) {
	type plain Notice
	all := struct {
		plain
		Time        string         `json:"time"`
		Destination string         `json:"destination,omitempty"`
		To          map[string]any `json:"to,omitzero"`
	}{plain: plain(n), Time: n.Time.Format(time.RFC3339)}
	if to != nil {
		all.Destination, all.To = to.Name, to.To()
	}
	data, err := json.Marshal(all)
	return string(data), err
}

// messageTitle is the heading of a message that was given none.
const messageTitle = "Message from igor"

// notNotifiers are words that mean something else where a notification plugin is named.
var notNotifiers = []string{config.NoNotify, config.DefaultNotify}

// makeNotifier reads the marker from a manifest and checks that igor can call the
// plugin. What it is called with by others is a text and a title, whatever the
// plugin declares of the arguments that igor gives it, and the name of a destination if
// there are any for this plugin.
func (t *Tool) makeNotifier(manifest map[string]any, all config.Destinations) error {
	mark, given := manifest[NotifierKey]
	if !given {
		return nil
	}
	yes, ok := mark.(bool)
	if !ok {
		return fmt.Errorf("%q in manifest() must be true or false, without quotes", NotifierKey)
	}
	if !yes {
		return nil
	}
	if slices.Contains(notNotifiers, strings.ToLower(t.Name)) {
		return fmt.Errorf("a notification plugin cannot be called %q, which has another meaning where one is named", t.Name)
	}
	params := []Param{
		{Name: "text", Types: []string{"string"}, Description: "What to send", Required: true},
		{Name: "title", Types: []string{"string"}, Description: "A short heading"},
	}
	if names := destinationsOf(all, t.Name); len(names) > 0 {
		params = append(params, Param{Name: DestinationArg, Types: []string{"string"}, Description: "Where to: " + strings.Join(names, ", ")})
	}
	for _, p := range t.Params {
		if slices.Contains(NoticeArgs, p.Name) {
			continue
		}
		if p.Name == DestinationArg || p.Name == ToArg {
			t.Warnings = append(t.Warnings, fmt.Sprintf(`%q in the params of manifest() does nothing: igor gives a notification plugin this argument itself, from the destinations in the user's config. Leave it out, or use another name`, p.Name))
			continue
		}
		if p.Required {
			return fmt.Errorf("a notification plugin is called by igor with %s and nothing else, so it cannot require %q. Make that optional, or write it in the code",
				strings.Join(NoticeArgs, ", "), p.Name)
		}
		params = append(params, p)
	}
	t.Params, t.Notifier = params, true
	return nil
}

// destinationsOf lists the names of those that a plugin sends to.
func destinationsOf(all config.Destinations, plugin string) []string {
	var names []string
	for _, d := range all {
		if d.Plugin == plugin {
			names = append(names, d.Name)
		}
	}
	return names
}

// asMessage fills in the arguments of a notification plugin that was called by the
// model or by a schedule of its own. What it was given for them does not count: only
// igor-server can say that something is about a run.
//
// Fields for a destination are refused and not just left out, or the caller would
// believe that the message went to where it said.
func (r *Registry) asMessage(tool *Tool, args map[string]any, now time.Time) error {
	to, err := r.MessageTo(tool, args)
	if err != nil {
		return err
	}
	delete(args, DestinationArg)
	delete(args, ToArg)
	if to != nil {
		args[DestinationArg], args[ToArg] = to.Name, to.To()
	}
	if title, _ := args["title"].(string); strings.TrimSpace(title) == "" {
		args["title"] = messageTitle
	}
	args["status"], args["id"], args["job"], args["time"] = NoticeMessage, "", "", now.Format(time.RFC3339)
	return nil
}

// MessageTo returns the destination that the arguments of a call to a notification
// plugin name, or nil if they name none. It is an error if there is no such destination
// for this plugin, or if they say anything about where that is.
func (r *Registry) MessageTo(tool *Tool, args map[string]any) (*config.Destination, error) {
	names := destinationsOf(r.destinations, tool.Name)
	are := "The user has defined no destinations for " + tool.Name
	if len(names) > 0 {
		are = "Those of " + tool.Name + " are: " + strings.Join(names, ", ")
	}
	if !empty(args[ToArg]) {
		return nil, fmt.Errorf("nothing was sent: only the user can say where a destination is, in the config, so %q cannot be given. Give the name of one as %q instead. %s", ToArg, DestinationArg, are)
	}
	given := args[DestinationArg]
	if empty(given) {
		return nil, nil
	}
	name, _ := given.(string)
	d, ok := r.destinations.Find(strings.TrimSpace(name))
	if !ok || d.Plugin != tool.Name {
		return nil, fmt.Errorf("nothing was sent: %s has no destination %s. %s", tool.Name, quoted(given), are)
	}
	return &d, nil
}

func quoted(v any) string {
	text, err := json.Marshal(v)
	if err != nil {
		return "of that name"
	}
	return CutNotice(string(text), 100, "")
}

// Notify calls a notification plugin and returns what it answered. name is that of a
// destination or of the plugin. It is an error if there is neither.
func (r *Registry) Notify(ctx context.Context, name string, n Notice) (string, error) {
	tool, to, err := r.SendTo(name)
	if err != nil {
		return "", err
	}
	args, err := n.args(to)
	if err != nil {
		return "", err
	}
	printed, value, _, err := r.callValue(ctx, tool.Name, args, asNotice)
	if err != nil {
		return printed, err
	}
	return r.asText(printed, value), nil
}

// Destinations are those in the config.
func (r *Registry) Destinations() config.Destinations { return r.destinations }

// SendTo returns the notification plugin for the name of a destination or of a plugin,
// and the destination, which is nil for a plugin. A plugin cannot have the name of a
// destination, so there is never a choice between the two.
func (r *Registry) SendTo(name string) (*Tool, *config.Destination, error) {
	d, ok := r.destinations.Find(name)
	if !ok {
		tool, err := r.Notifier(name)
		return tool, nil, err
	}
	tool := r.find(d.Plugin) // in any role: the user has said that things may go there
	if tool == nil || !tool.Notifier {
		return nil, nil, fmt.Errorf("the destination %s cannot be used: %s", d.Name, r.noNotifier(d.Plugin, "notification plugin"))
	}
	return tool, &d, nil
}

// SendToDefault is SendTo for what the config names, which a role need not have.
func (r *Registry) SendToDefault(name string) (*Tool, *config.Destination, error) {
	if _, ok := r.destinations.Find(name); !ok {
		if tool := r.find(name); tool != nil && tool.Notifier {
			return tool, nil, nil
		}
	}
	return r.SendTo(name)
}

// Notifiers returns the notification plugins that are loaded, sorted by name.
func (r *Registry) Notifiers() []*Tool {
	return slices.DeleteFunc(r.Tools(), func(t *Tool) bool { return !t.Notifier })
}

// Notifier returns the notification plugin with a name, or an error that says which
// ones there are, and which destinations.
func (r *Registry) Notifier(name string) (*Tool, error) {
	t, ok := r.Lookup(name)
	if ok && t.Notifier {
		return t, nil
	}
	if len(r.destinations) == 0 {
		return nil, errors.New(r.noNotifier(name, "notification plugin"))
	}
	var names []string
	for _, d := range r.destinations {
		names = append(names, strconv.Quote(d.Name))
	}
	return nil, fmt.Errorf("%s. The destinations are: %s", r.noNotifier(name, "destination or notification plugin"), strings.Join(names, ", "))
}

// noNotifier says why a name is not that of a notification plugin, and which there are.
// what is what was looked for.
func (r *Registry) noNotifier(name, what string) string {
	why := fmt.Sprintf("there is no %s named %q", what, name)
	if _, ok := r.Lookup(name); ok {
		why = fmt.Sprintf(`%s is not a notification plugin: its manifest has no "%s": true`, name, NotifierKey)
	}
	for file, msg := range r.errs {
		if file == name+".bas" {
			why += "; " + Dir + "/" + file + " does not load: " + msg
		}
	}
	if r.partly && len(r.destinations) > 0 {
		return why // which others there are is not known here
	}
	var names []string
	for _, t := range r.Notifiers() {
		names = append(names, strconv.Quote(t.Name))
	}
	if len(names) == 0 {
		if what == "notification plugin" {
			return why + ", and there are no others"
		}
		return why + ", and there are no notification plugins"
	}
	if what == "notification plugin" {
		return why + ". The ones there are: " + strings.Join(names, ", ")
	}
	return why + ". The notification plugins are: " + strings.Join(names, ", ")
}
