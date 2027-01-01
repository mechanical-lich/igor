package tasks

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ParseTimeLimit reads how long a run may take, written like the gap of a schedule:
// "90s", "30m", "1h30m" or "45 minutes".
func ParseTimeLimit(text string) (time.Duration, error) {
	r := readRepeat(text)
	if r.gap < time.Second || r.explicit {
		return 0, fmt.Errorf(`%q is not a time limit; use a number and a unit, such as "30m" or "2h"`, OneLine(text, 60))
	}
	return r.gap, nil
}

// TimeText writes a length of time the short way, such as "30m" or "1h30m".
func TimeText(d time.Duration) string { return intervalText(d) }

// SetTimeLimit changes how long the runs of a scheduled plugin may take, or that of a
// one-off that has not started. Empty means what the config says. It returns what to
// tell the user besides. No tool of the model's comes here.
func (s *Store) SetTimeLimit(id, limit string) (note string, err error) {
	set := func(w *Work) error {
		if w.Kind != KindPlugin {
			return errors.New("this gives the model a prompt, whose limit is tasks.prompt_timeout_seconds in the config")
		}
		w.TimeLimit = limit
		return nil
	}
	if !strings.HasPrefix(id, "s-") {
		_, err := s.UpdateTask(id, func(t *Task) error {
			if err := t.MayChangeNotify(); err != nil { // the same goes for this
				return err
			}
			if t.Status == Running || t.AtSummary() {
				return fmt.Errorf("task %s has already started", id)
			}
			return set(&t.Work)
		})
		return "", err
	}
	_, err = s.UpdateSchedule(id, func(sch *Schedule) error {
		if sch.Role == RoleThread {
			return fmt.Errorf("the thread %s runs until it is stopped, so its plugin has no time limit", sch.Thread)
		}
		if sch.Role == RoleReply {
			return fmt.Errorf("the plugin that sends the answers of the thread %s has the time limit of a tool, limits.tool_timeout_seconds in the config", sch.Thread)
		}
		if err := set(&sch.Work); err != nil {
			return err
		}
		for _, t := range s.Tasks() {
			if t.ScheduleID != id || t.Status.Finished() {
				continue
			}
			if t.Status == Running {
				note = " A run in progress keeps the limit it started with."
				continue
			}
			if err := set(&t.Work); err != nil {
				return err
			}
			if err := s.write(t.ID, t); err != nil {
				return err
			}
		}
		return nil
	})
	return note, err
}
