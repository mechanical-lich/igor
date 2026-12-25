package tasks

import (
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/safetext"
)

const (
	// maxKeptOutput is how much of its latest output a schedule keeps, in
	// characters. Schedules are read every second, so it is not much.
	maxKeptOutput = 2000

	excerptLines = 6
	excerptWidth = 200
)

// Output is what a run of a schedule produced.
type Output struct {
	TaskID string    `json:"task_id"`
	At     time.Time `json:"at"`
	Text   string    `json:"text"`
	// Cut is set if Text is only the start of it.
	Cut bool `json:"cut,omitempty"`
}

// KeepOutput records what a successful run produced, in place of the run
// before. The schedule has its own copy because the records of its runs are
// deleted in time.
func (s *Schedule) KeepOutput(taskID string, at time.Time, text string) {
	text = strings.TrimSpace(text)
	s.LastOutput = &Output{TaskID: taskID, At: at, Text: text}
	if r := []rune(text); len(r) > maxKeptOutput {
		s.LastOutput.Text, s.LastOutput.Cut = string(r[:maxKeptOutput]), true
	}
}

// Excerpt returns the first few lines that are not blank, made safe to show in
// a terminal, and whether that left anything out.
func (o *Output) Excerpt() (lines []string, more bool) {
	more = o.Cut
	for _, line := range strings.Split(safetext.Clean(o.Text), "\n") {
		line = strings.TrimRight(line, " ")
		if line == "" {
			continue
		}
		if len(lines) == excerptLines {
			return lines, true
		}
		if r := []rune(line); len(r) > excerptWidth {
			line, more = string(r[:excerptWidth])+"...", true
		}
		lines = append(lines, line)
	}
	return lines, more
}
