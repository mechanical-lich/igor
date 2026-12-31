package plugin

import (
	"context"
	"errors"
	"strings"
)

// Keys of the map that a plugin can return when a summary is to be made of its
// output.
const (
	NotifyKey = "notify"
	DataKey   = "data"
)

// Collect is Call for a plugin whose output the model is to summarize. text is
// what the model is given of it, and report whether there is anything to report at
// all. If the plugin fails, text is what it printed.
func (r *Registry) Collect(ctx context.Context, name, argsJSON string) (text string, report bool, err error) {
	printed, value, err := r.CallValue(ctx, name, argsJSON)
	if err != nil {
		return printed, false, err
	}
	pass, report, err := toSummarize(printed, value)
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(r.asText(printed, pass)), report, nil
}

// CallReport is Call for a run whose result may be sent to the user. text is the
// result. say is what of it to send, or "" if there is nothing to report, which the
// plugin says in the same way as one with a summary does. Without a summary a plugin
// can mean something else by "notify", so an odd value is not an error here.
func (r *Registry) CallReport(ctx context.Context, name, argsJSON string) (text, say string, err error) {
	printed, value, err := r.CallValue(ctx, name, argsJSON)
	if err != nil {
		return printed, "", err
	}
	text = r.asText(printed, value)
	m, _ := value.(map[string]any)
	if _, signal := m[NotifyKey].(bool); !signal {
		if strings.TrimSpace(printed) == "" && empty(value) {
			return text, "", nil
		}
		return text, text, nil
	}
	pass, report, err := toSummarize(printed, value)
	if err != nil || !report {
		return text, "", err
	}
	return text, r.asText(printed, pass), nil
}

// toSummarize picks what to pass on of what a plugin returned. It goes by the value that was returned and
// not by its text: a script may return a line that somebody else wrote, and that
// must not be able to pass for the signal.
//
// There is nothing to report if the plugin returned a map with "notify" set to
// false, or returned nothing, blank text or an empty list or map without
// printing anything. Of a map with "data" that is what is passed on, and
// otherwise everything is.
func toSummarize(printed string, value any) (pass any, report bool, err error) {
	report = strings.TrimSpace(printed) != "" || !empty(value)
	pass = value
	if m, ok := value.(map[string]any); ok {
		if notify, given := m[NotifyKey]; given {
			yes, ok := notify.(bool)
			if !ok {
				return nil, false, errors.New(`"notify" in the map that the plugin returned must be true or false, without quotes`)
			}
			report = yes
		}
		if data, given := m[DataKey]; given && !empty(data) {
			pass = data
		}
	}
	return pass, report, nil
}

func empty(value any) bool {
	switch v := value.(type) {
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return strings.TrimSpace(toText(value)) == ""
}
