package plugin

import (
	"context"
	"errors"
	"maps"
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
	printed, value, _, err := r.callValue(ctx, name, argsJSON, asJob)
	if err != nil {
		return printed, false, err
	}
	pass, report, err := toSummarize(printed, value)
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(r.asText(printed, pass)), report, nil
}

// CallReport is Call for a run with no summary. If the plugin says with "notify"
// whether there is anything to report, text is what it reports and not the map around
// that, and quiet is set if there is nothing. silent is set if it returned nothing
// without saying so. Such a plugin can mean something else by "notify", so an odd
// value is not an error here, as it is with a summary.
func (r *Registry) CallReport(ctx context.Context, name, argsJSON string) (text string, quiet, silent bool, err error) {
	printed, value, _, err := r.callValue(ctx, name, argsJSON, asJob)
	if err != nil {
		return printed, false, false, err
	}
	m, _ := value.(map[string]any)
	if _, signal := m[NotifyKey].(bool); !signal {
		return r.asText(printed, value), false, strings.TrimSpace(printed) == "" && empty(value), nil
	}
	pass, report, err := toSummarize(printed, value)
	return r.asText(printed, pass), !report, false, err
}

// toSummarize picks what to pass on of what a plugin returned. It goes by the value that was returned and
// not by its text: a script may return a line that somebody else wrote, and that
// must not be able to pass for the signal.
//
// There is nothing to report if the plugin returned a map with "notify" set to
// false, or returned nothing, blank text or an empty list or map without
// printing anything. What is passed on of a map is what content says.
func toSummarize(printed string, value any) (pass any, report bool, err error) {
	report = strings.TrimSpace(printed) != "" || !empty(value)
	m, ok := value.(map[string]any)
	if !ok {
		return value, report, nil
	}
	if notify, given := m[NotifyKey]; given {
		if report, ok = notify.(bool); !ok {
			return nil, false, errors.New(`"notify" in the map that the plugin returned must be true or false, without quotes`)
		}
	}
	pass = content(m)
	if empty(pass) && strings.TrimSpace(printed) == "" {
		pass = value // it says to report but not what, which is better shown than lost
	}
	return pass, report, nil
}

// content is what there is to read in a map that a plugin returned: its "data", if it
// has any. Otherwise, if it has "notify", that is what is left without it, and if that
// is only a "text" or a "message", its value. Anything else keeps its name, as in
// {"failed": 4}: a 4 alone would say nothing.
func content(m map[string]any) any {
	if data := m[DataKey]; !empty(data) {
		return data
	}
	if _, signal := m[NotifyKey]; !signal {
		return m
	}
	rest := maps.Clone(m)
	delete(rest, NotifyKey)
	if len(rest) == 1 {
		for _, name := range []string{"text", "message"} {
			if only, ok := rest[name]; ok {
				return only
			}
		}
	}
	return rest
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
