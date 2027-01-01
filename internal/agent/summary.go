package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file is about setting up a plugin task whose output the model puts into
// words. summarize.go has the request that does so.

// withSummaryProfile is withProfile for the summary of a plugin. The profiles
// are not described again if schedule_prompt is there, which does that.
func (t *taskTools) withSummaryProfile(params map[string]any) map[string]any {
	params = t.withProfile(params)
	if p, ok := params["properties"].(map[string]any)["profile"].(map[string]any); ok && !t.told.has("schedule_prompt") {
		p["description"] = "Only with summarize. " + p["description"].(string)
	} else if ok {
		p["description"] = "Only with summarize: which model words the summary, chosen as for schedule_prompt. Leave it out to use this chat's own, " + t.Profile.Profile
	}
	return params
}

// summaryProfile gives work the profile for its summary, if it has one. moves is
// set if the question about the schedule must say that this is on another server.
func (t *taskTools) summaryProfile(ctx context.Context, work *tasks.Work, name string) (moves bool, err error) {
	if !work.Summarized() {
		if strings.TrimSpace(name) != "" {
			return false, errors.New(`"profile" is only for the model that words a summary, and a plugin alone uses no model: leave it out, or give "summarize" too`)
		}
		return false, nil
	}
	if work.Profile, moves, err = t.chooseProfile(name); err != nil {
		return false, err
	}
	if moves && !t.Limits.ConfirmSchedules {
		return false, t.approveServer(ctx, work, "the schedule was not created: ")
	}
	return moves, nil
}

// summaryText says what the model is asked, and what it can and cannot do. The
// instruction is marked off line by line, so that nothing in it can pass for
// igor's own words.
func summaryText(work *tasks.Work, profile *config.Target) string {
	return fmt.Sprintf(`
  Summary:    each time the plugin has run, the model is called once to put what it returned into words. It gets that, its previous summary and the instruction below, and no tools, so it can only write text.%s
  Instruction:
  | %s`, modelLine(profile), strings.ReplaceAll(strings.TrimSpace(work.Summarize), "\n", "\n  | "))
}

// summaryLines is the part of a question about a plugin that says so, or "" if
// there is no summary.
func summaryLines(work *tasks.Work) string {
	if !work.Summarized() {
		return ""
	}
	return summaryText(work, work.Profile)
}

// summaryMoves is the warning for a summary that is made on another server.
const summaryMoves = "\n  NOTE:       the summary is made on another model server than this chat uses. What the plugin returns is sent there, with the instruction and the previous summary."

// summaryWithSecrets is the warning for a plugin that uses a secret and has a
// summary: the key is kept from the model, but what it fetches is not.
const summaryWithSecrets = "\n  NOTE:       what this plugin fetches with its secrets is sent to the model on every run, to be summarized. Only the keys themselves are hidden from the model."

// secretsNote returns that warning if it applies. secrets is what secretLines
// gave for the plugin.
func secretsNote(secrets string, work *tasks.Work) string {
	if secrets == "" || !work.Summarized() {
		return ""
	}
	return summaryWithSecrets
}

func summaryServerQuestion(work *tasks.Work) string {
	return fmt.Sprintf(`igor wants to have the output of a plugin summarized on another model server than this chat uses, with nobody watching:
  Purpose:  %s
  Plugin:   %s
  Server:   %s%s
What the plugin returns is sent there, with the instruction and the previous summary.`, work.Title, work.Plugin, work.Profile.BaseURL, summaryText(work, work.Profile))
}
