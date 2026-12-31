package plugin

import (
	"errors"
	"strings"
)

// Keys of the map that a plugin can return when a summary is to be made of its
// output.
const (
	NotifyKey = "notify"
	DataKey   = "data"
)

// ToSummarize decides what the model is given of a plugin's output, and whether
// there is anything to report at all. It goes by the value that was returned and
// not by its text: a script may return a line that somebody else wrote, and that
// must not be able to pass for the signal.
//
// There is nothing to report if the plugin returned a map with "notify" set to
// false, or returned nothing, blank text or an empty list or map without
// printing anything. Of a map with "data" that is what is passed on, and
// otherwise everything is.
func ToSummarize(printed string, value any) (text string, report bool, err error) {
	report = strings.TrimSpace(printed) != "" || !empty(value)
	pass := value
	if m, ok := value.(map[string]any); ok {
		if notify, given := m[NotifyKey]; given {
			yes, ok := notify.(bool)
			if !ok {
				return "", false, errors.New(`"notify" in the map that the plugin returned must be true or false, without quotes`)
			}
			report = yes
		}
		if data, given := m[DataKey]; given && !empty(data) {
			pass = data
		}
	}
	return strings.TrimSpace(printed + toText(pass)), report, nil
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
