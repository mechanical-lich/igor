package agent

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/mechanical-lich/igor/internal/tasks"
)

const (
	previousRunsTool    = "previous_runs"
	defaultPreviousRuns = 5
)

// UsePreviousRuns lets a run of a scheduled prompt look up what the runs before
// it answered, so that it can avoid repeating them or say what has changed. It
// takes no id: a run nobody is watching has no business reading other jobs.
//
// The answers come as the result of a tool call and are never put in the
// instructions, because they can hold text from the web.
func (a *Agent) UsePreviousRuns(store *tasks.Store, scheduleID string) {
	a.AddToSystemPrompt("You do not remember the earlier runs of this job. If your answer should differ from theirs or build on them, as with a new text each time or a report of what has changed, call " + previousRunsTool + " first.")
	a.AddTool(previousRunsTool,
		"Show what earlier runs of this recurring job answered, newest first, with their dates.",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"count": map[string]any{"type": "integer", "description": fmt.Sprintf("How many runs to show, %d at most. Leave out for %d. Fewer runs show more of each answer", tasks.HistoryKept, defaultPreviousRuns)},
			},
			"required": []string{},
		},
		func(_ context.Context, args string) (string, error) {
			count, err := countArg(args)
			if err != nil {
				return "", err
			}
			runs := store.PreviousRuns(scheduleID, count)
			if len(runs) == 0 {
				return "There is no earlier run of this job on record, so this is probably the first.", nil
			}
			// Every run gets the same share of what a result may hold, or one
			// long answer would push the others out. Some is left for the dates.
			share := max(100, (a.limits.MaxToolOutput-200)/len(runs)-80)
			var b strings.Builder
			// Without this a model took its last answer for a draft of this
			// one, and gave it again.
			b.WriteString("Answers the user already has from earlier runs, newest first. Give a new one, not one of these, and do not comment on them unless the job asks for a comparison.\n\n")
			for _, run := range runs {
				text := strings.TrimSpace(run.Result)
				if run.Status == tasks.Failed {
					text = "This run failed: " + run.Error
				}
				if len(text) > share { // in bytes, as the limit is
					text = strings.ToValidUTF8(text[:share], "") + " ... (cut short)"
				}
				fmt.Fprintf(&b, "--- Run of %s ---\n%s\n\n", store.Show(run.Started), text)
			}
			return strings.TrimSpace(b.String()), nil
		})
}

// countArg reads the optional count, which some models send as text.
func countArg(raw string) (int, error) {
	var args struct {
		Count any `json:"count"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return 0, err
	}
	count := 0.0
	switch given := args.Count.(type) {
	case nil:
		return defaultPreviousRuns, nil
	case float64:
		count = given
	case string:
		count, _ = strconv.ParseFloat(strings.TrimSpace(given), 64)
	}
	if !(count >= 1) {
		return 0, fmt.Errorf(`"count" must be a whole number from 1 to %d, as in {"count": 5}`, tasks.HistoryKept)
	}
	return int(min(count, tasks.HistoryKept)), nil
}
