package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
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

// NotifierKey marks a notification plugin in its manifest.
const NotifierKey = "notifier"

// What a Notice is about.
const (
	NoticeDone   = "done"   // a run finished, and the text is its result
	NoticeFailed = "failed" // a run failed, and the text is the error
	NoticePaused = "paused" // a schedule was paused, and the text is why
	// NoticeProgress is for a message that a plugin sent while its run goes on.
	NoticeProgress = "progress"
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

func (n Notice) args() (string, error) {
	type plain Notice
	data, err := json.Marshal(struct {
		plain
		Time string `json:"time"`
	}{plain(n), n.Time.Format(time.RFC3339)})
	return string(data), err
}

// messageTitle is the heading of a message that was given none.
const messageTitle = "Message from igor"

// noNotifier are words that mean something else where a notification plugin is named.
var noNotifier = []string{"none", "default"}

// makeNotifier reads the marker from a manifest and checks that igor can call the
// plugin. What it is called with by others is a text and a title, whatever the
// plugin declares of the arguments that igor gives it.
func (t *Tool) makeNotifier(manifest map[string]any) error {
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
	if slices.Contains(noNotifier, strings.ToLower(t.Name)) {
		return fmt.Errorf("a notification plugin cannot be called %q, which has another meaning where one is named", t.Name)
	}
	params := []Param{
		{Name: "text", Types: []string{"string"}, Description: "What to send", Required: true},
		{Name: "title", Types: []string{"string"}, Description: "A short heading"},
	}
	for _, p := range t.Params {
		if slices.Contains(NoticeArgs, p.Name) {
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

// asMessage fills in the arguments of a notification plugin that was called by the
// model or by a schedule of its own. What it was given for them does not count: only
// igor-server can say that something is about a run.
func asMessage(args map[string]any, now time.Time) {
	if title, _ := args["title"].(string); strings.TrimSpace(title) == "" {
		args["title"] = messageTitle
	}
	args["status"], args["id"], args["job"], args["time"] = NoticeMessage, "", "", now.Format(time.RFC3339)
}

// Notify calls a notification plugin and returns what it answered. It is an error
// if there is none with that name.
func (r *Registry) Notify(ctx context.Context, name string, n Notice) (string, error) {
	if _, err := r.Notifier(name); err != nil {
		return "", err
	}
	args, err := n.args()
	if err != nil {
		return "", err
	}
	printed, value, _, err := r.callValue(ctx, name, args, asNotice)
	if err != nil {
		return printed, err
	}
	return r.asText(printed, value), nil
}

// Notifiers returns the notification plugins that are loaded, sorted by name.
func (r *Registry) Notifiers() []*Tool {
	return slices.DeleteFunc(r.Tools(), func(t *Tool) bool { return !t.Notifier })
}

// Notifier returns the notification plugin with a name, or an error that says which
// ones there are.
func (r *Registry) Notifier(name string) (*Tool, error) {
	t, ok := r.Lookup(name)
	if ok && t.Notifier {
		return t, nil
	}
	why := fmt.Sprintf("there is no notification plugin named %q", name)
	if ok {
		why = fmt.Sprintf(`%s is not a notification plugin: its manifest has no "%s": true`, name, NotifierKey)
	}
	for file, msg := range r.errs {
		if file == name+".bas" {
			why += "; " + Dir + "/" + file + " does not load: " + msg
		}
	}
	var names []string
	for _, t := range r.Notifiers() {
		names = append(names, strconv.Quote(t.Name))
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s, and there are no others", why)
	}
	return nil, fmt.Errorf("%s. The ones there are: %s", why, strings.Join(names, ", "))
}
