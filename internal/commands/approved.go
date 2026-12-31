package commands

import (
	"fmt"
	"slices"
)

// Approved is a command as it was when the user approved a schedule that uses it.
type Approved struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	// About is the definition in words, to show what is different later.
	About []string `json:"about"`
}

// Approve describes the commands with these names as they are defined now. blank
// takes secrets out of a text. Names that are not defined are left out.
func (s *Set) Approve(names []string, blank func(string) string) []Approved {
	var out []Approved
	for _, name := range names {
		if c, err := s.Get(name); err == nil {
			out = append(out, Approved{name, c.Fingerprint(), blanked(c.About(), blank)})
		}
	}
	return out
}

func blanked(lines []string, blank func(string) string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = blank(l)
	}
	return out
}

// Unusable says why work that nobody watches cannot use one of these commands, or
// is empty if it can use all of them.
func (s *Set) Unusable(names []string) string {
	for _, name := range names {
		c, err := s.Get(name)
		if err != nil {
			return fmt.Sprintf("its plugin uses the command %s, which is not in the config", oneLine(name))
		}
		if c.Confirm {
			return fmt.Sprintf(`its plugin uses the command %s, which has "confirm" in the config: it asks the user each time it is run, and nobody is there to answer when a schedule runs`, name)
		}
	}
	return ""
}

// Changed names the commands that are not defined as they were approved. With
// added, one that was not approved at all does not count.
func (s *Set) Changed(approved []Approved, names []string, added bool) (changed []string) {
	for _, name := range names {
		i := slices.IndexFunc(approved, func(a Approved) bool { return a.Name == name })
		if i < 0 {
			if !added {
				changed = append(changed, name)
			}
			continue
		}
		if c, err := s.Get(name); err != nil || c.Fingerprint() != approved[i].Fingerprint {
			changed = append(changed, name)
		}
	}
	return changed
}

// Differences shows what is different about commands that Changed named, one line
// for each part of a definition: - as it was, + as it is.
func (s *Set) Differences(approved []Approved, changed []string, blank func(string) string) string {
	text := ""
	for _, name := range changed {
		var was, now []string
		what := "was changed"
		if i := slices.IndexFunc(approved, func(a Approved) bool { return a.Name == name }); i >= 0 {
			was = approved[i].About
		} else {
			what = "was not part of what you approved"
		}
		if c, err := s.Get(name); err == nil {
			now = blanked(c.About(), blank)
		} else {
			what = "is not in the config any more"
		}
		text += "  " + oneLine(name) + " " + what + "\n"
		shown := false
		for _, l := range was {
			if !slices.Contains(now, l) {
				text, shown = text+"  - "+oneLine(l)+"\n", true
			}
		}
		for _, l := range now {
			if !slices.Contains(was, l) {
				text, shown = text+"  + "+oneLine(l)+"\n", true
			}
		}
		if !shown {
			text += "    (the difference is in a secret, or in how a text is written, and is not shown)\n"
		}
	}
	return text
}
