package server

import (
	"errors"
	"fmt"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// profileState is how the model profile of a prompt task or a summary stands.
type profileState struct {
	// now is where the profile leads in this server's config, or nil if there
	// are no profiles.
	now *config.Target
	// changes is how that differs from when it was chosen for the task.
	changes []string
	missing string // why there is no such profile, if so
}

func sameProfile(a, b *config.Target) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Profile == b.Profile && len(a.Changes(*b)) == 0
}

// lookUpProfile returns the config to run a prompt with. A task without a
// profile was made before there were any, and gets the one in use here.
func (s *Server) lookUpProfile(chosen *config.Target) (config.Config, profileState) {
	if chosen == nil {
		return s.cfg, profileState{now: s.cfg.Target()}
	}
	cfg, err := s.cfg.UseProfile(chosen.Profile)
	if err != nil {
		return s.cfg, profileState{missing: err.Error()}
	}
	now := cfg.Target()
	return cfg, profileState{now: now, changes: now.Changes(*chosen)}
}

const restartHint = " If the config was changed since igor-server started, restart it."

// wrong says what keeps a prompt or a summary from running with its profile, or returns "".
func (p *profileState) wrong(chosen *config.Target) string {
	switch {
	case p.missing != "":
		return "its model profile cannot be used: " + p.missing + "." + restartHint
	case len(p.changes) > 0:
		return fmt.Sprintf("the model profile %s has changed since it was approved for this: %s.%s", chosen.Profile, strings.Join(p.changes, "; "), restartHint)
	}
	return ""
}

// checkProfile decides whether a run of a scheduled prompt may use its profile.
// It is called with the schedule as it is at this moment, and returns whether it
// changed it, and as checkSchedule does what is to be said about that.
func (s *Server) checkProfile(sch *tasks.Schedule, t *tasks.Task, b *bench) (notRun, paused, accepted string, changed bool) {
	p := &b.profile
	if sch.Profile == nil && t.Profile == nil {
		if p.now == nil {
			return "", "", "", false
		}
		// From before there were profiles. From now on it stays on this one,
		// whatever the server is started with next.
		sch.Profile = p.now
		return "", "", "", true
	}
	wrong := p.wrong(t.Profile)
	if wrong == "" {
		return "", "", "", false
	}
	if !sameProfile(sch.Profile, t.Profile) {
		return "the user has chosen another profile for its schedule", "", "", false
	}
	if p.missing == "" && s.cfg.Tasks.AutoApproves(config.ProfileChanges) {
		was := sch.Profile
		if a := sch.Profiled(); a != nil && a.Was != nil {
			was = a.Was
		}
		sch.Profile = p.now
		changes := p.now.Changes(*was)
		if len(changes) == 0 {
			sch.SetProfiled(nil)
			return "", "", "its model profile is as you approved it again", true
		}
		a := &tasks.Accepted{At: s.store.Now(), Was: was, ProfileChanges: changes}
		sch.SetProfiled(a)
		return "", "", s.store.AcceptedText(a), true
	}
	how := " To carry on, resume the schedule, which shows you this and asks."
	if p.missing != "" {
		how = " Give the schedule another profile, in the Schedules view or with igor -task " + sch.ID + " -set-profile <name>, and resume it."
	}
	sch.Paused, sch.PausedReason = true, wrong+how
	return wrong, sch.PausedReason, "", true
}

// settleProfile does the same for a task that is not a run of a schedule, which
// fails if its profile is not as it was. It also records the profile of a task
// from before there were any.
func (s *Server) settleProfile(t *tasks.Task, b *bench) error {
	p := &b.profile
	if t.Profile != nil && t.ScheduleID == "" {
		if wrong := p.wrong(t.Profile); wrong != "" && (p.missing != "" || !s.cfg.Tasks.AutoApproves(config.ProfileChanges)) {
			return errors.New(notDone(t) + wrong + " If it is still wanted, ask igor to do it again.")
		}
	}
	if p.now == nil || sameProfile(t.Profile, p.now) {
		return nil
	}
	var accepted *tasks.Accepted
	_, err := s.store.UpdateTask(t.ID, func(saved *tasks.Task) error {
		if !sameProfile(saved.Profile, t.Profile) {
			return nil // the user has just chosen another for the summary
		}
		if t.Profile != nil && t.ScheduleID == "" {
			accepted = &tasks.Accepted{At: s.store.Now(), Was: t.Profile, ProfileChanges: p.changes}
			if t.Kind == tasks.KindPrompt {
				saved.Accepted = accepted
			} else {
				saved.AcceptedProfile = accepted
			}
		}
		saved.Profile = p.now
		return nil
	})
	if err != nil {
		return fmt.Errorf("%sits model profile could not be recorded: %w", notDone(t), err)
	}
	if accepted != nil {
		s.sayf("%s: %s", called(t), s.store.AcceptedText(accepted))
	}
	return nil
}
