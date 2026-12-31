package agent

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file is about how long a job that runs a plugin may take. The user approves it
// with the schedule, and afterwards only they can change it.

// longestJob is the most that a time limit may be.
func longestJob(limits config.Tasks) time.Duration {
	return time.Duration(limits.MaxPluginTimeoutSeconds) * time.Second
}

// chooseTimeLimit checks a time limit and returns it as it is to be kept.
func chooseTimeLimit(limits config.Tasks, given string) (string, error) {
	if strings.TrimSpace(given) == "" {
		return "", nil
	}
	limit, err := tasks.ParseTimeLimit(given)
	if err != nil {
		return "", err
	}
	if most := longestJob(limits); limit > most {
		return "", fmt.Errorf("a time limit of %s is over the longest one allowed, which is %s. Only the user can raise that, with tasks.max_plugin_timeout_seconds in the config", tasks.TimeText(limit), tasks.TimeText(most))
	}
	return tasks.TimeText(limit), nil
}

// timeLimitParam describes the argument for it.
func timeLimitParam(limits config.Tasks) map[string]any {
	usual := time.Duration(limits.PluginTimeoutSeconds) * time.Second
	return map[string]any{"type": "string", "description": fmt.Sprintf(`Only if a run may take longer than %s: when to stop it, such as "30m". %s at most`, tasks.TimeText(usual), tasks.TimeText(longestJob(limits)))}
}

// timeLimitLine is the part of a question about a plugin that says so, or "" if the
// job has no limit of its own.
func timeLimitLine(work *tasks.Work) string {
	if work.TimeLimit == "" {
		return ""
	}
	return "\n  Time limit: each run is stopped after " + work.TimeLimit + ". Only one scheduled plugin runs at a time, so the others wait while this one does."
}

// SetTimeLimit changes the time limit of a schedule or of a one-off that has not
// started, or takes it away with "default". It asks nothing, so it is only for a
// command that the user gives.
func SetTimeLimit(opts TaskOptions, id, given string) (string, error) {
	if strings.TrimSpace(given) == "" {
		return "", errors.New(`give a time, such as "30m", or "default"`)
	}
	limit, usual := "", strings.EqualFold(strings.TrimSpace(given), "default")
	if !usual {
		var err error
		if limit, err = chooseTimeLimit(opts.Limits, given); err != nil {
			return "", err
		}
	}
	note, err := opts.Store.SetTimeLimit(id, limit)
	if err != nil {
		return "", err
	}
	if usual {
		return fmt.Sprintf("%s has the usual time limit from now on, which is %s.%s", id, tasks.TimeText(time.Duration(opts.Limits.PluginTimeoutSeconds)*time.Second), note), nil
	}
	return fmt.Sprintf("%s is stopped after %s from now on. Other scheduled plugins wait while it runs.%s", id, limit, note), nil
}
