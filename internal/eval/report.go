package eval

import (
	"fmt"
	"sort"
	"strings"
	"text/tabwriter"
)

// taskStats adds up the results for one task.
type taskStats struct {
	name                             string
	runs, passed, errored            int
	steps, writes, failures, warning int
	firstTry                         int // passed with no load failures or warnings
	seconds                          float64
}

// Report renders results as a table per task, followed by the most common
// load errors and a list of the runs that failed.
func Report(results []Result) string {
	if len(results) == 0 {
		return "No runs completed.\n"
	}

	var order []string
	byTask := map[string]*taskStats{}
	total := &taskStats{name: "ALL"}
	errorCounts := map[string]int{}

	for _, r := range results {
		st, ok := byTask[r.Task]
		if !ok {
			st = &taskStats{name: r.Task}
			byTask[r.Task] = st
			order = append(order, r.Task)
		}
		for _, s := range []*taskStats{st, total} {
			s.runs++
			if r.Passed {
				s.passed++
				if r.LoadFailures == 0 && r.Warnings == 0 {
					s.firstTry++
				}
			}
			if r.Error != "" {
				s.errored++
			}
			s.steps += r.Steps
			s.writes += r.PluginWrites
			s.failures += r.LoadFailures
			s.warning += r.Warnings
			s.seconds += r.Seconds
		}
		for _, msg := range r.LoadErrors {
			errorCounts[msg]++
		}
	}

	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TASK\tCORRECT\tCLEAN\tNO ANSWER\tAVG STEPS\tPLUGIN WRITES\tLOAD FAILURES\tWARNINGS\tAVG TIME")
	row := func(s *taskStats) {
		n := float64(s.runs)
		fmt.Fprintf(tw, "%s\t%d/%d\t%d/%d\t%d\t%.1f\t%d\t%d\t%d\t%.0fs\n",
			s.name, s.passed, s.runs, s.firstTry, s.runs, s.errored,
			float64(s.steps)/n, s.writes, s.failures, s.warning, s.seconds/n)
	}
	for _, name := range order {
		row(byTask[name])
	}
	if len(order) > 1 {
		row(total)
	}
	tw.Flush()

	b.WriteString("\nCORRECT: the final answer matched. CLEAN: correct with no plugin load failures or warnings on the way.\n")
	b.WriteString("NO ANSWER: the turn ended in an error, such as the step limit or a timeout.\n")

	if len(errorCounts) > 0 {
		type kv struct {
			msg string
			n   int
		}
		var list []kv
		for msg, n := range errorCounts {
			list = append(list, kv{msg, n})
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].n != list[j].n {
				return list[i].n > list[j].n
			}
			return list[i].msg < list[j].msg
		})
		b.WriteString("\nPlugin load errors, most common first:\n")
		for _, e := range list {
			fmt.Fprintf(&b, "  %3d  %s\n", e.n, e.msg)
		}
	}

	var failed []Result
	for _, r := range results {
		if !r.Passed {
			failed = append(failed, r)
		}
	}
	if len(failed) > 0 {
		b.WriteString("\nRuns that did not get the right answer:\n")
		for _, r := range failed {
			reason := "wrong answer: " + oneLine(r.Answer, 100)
			if r.Error != "" {
				reason = "no answer: " + oneLine(r.Error, 100)
			}
			fmt.Fprintf(&b, "  %s run %d: %s\n      %s\n", r.Task, r.Run, reason, r.Dir)
		}
	}
	return b.String()
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}
