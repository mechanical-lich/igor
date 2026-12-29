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

	prompts, promptTokens            int // first requests that were counted, and their tokens
	failedCalls, runPlugin, describe int
	usedSeeded, wroteOwn, lookedUp   int // runs
	seededCalls, seededFailures      int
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
			if r.FirstPrompt > 0 {
				s.prompts++
				s.promptTokens += r.FirstPrompt
			}
			s.failedCalls += r.ToolFailures
			s.runPlugin += r.RunPluginCalls
			s.describe += r.DescribeCalls
			s.seededCalls += r.SeededCalls
			s.seededFailures += r.SeededFailures
			if r.UsedSeeded {
				s.usedSeeded++
			}
			if r.PluginWrites > 0 {
				s.wroteOwn++
			}
			if r.DescribedFirst {
				s.lookedUp++
			}
		}
		for _, msg := range r.LoadErrors {
			errorCounts[msg]++
		}
	}

	var b strings.Builder
	if r := results[0]; r.Profile != "" {
		fmt.Fprintf(&b, "Profile: %s (%s).\n", r.Profile, r.Model)
	} else if r.Model != "" {
		fmt.Fprintf(&b, "Model: %s.\n", r.Model)
	}
	if mode := results[0].PluginMode; mode != "" {
		fmt.Fprintf(&b, "Plugin mode: %s. Plugins in the workspace at the start: %d.\n\n", mode, results[0].Seeded)
	}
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

	seeded := results[0].Seeded > 0
	b.WriteString("\n")
	fmt.Fprint(tw, "TASK\tFIRST PROMPT\tFAILED CALLS\tRUN_PLUGIN\tDESCRIBE_PLUGIN")
	if seeded {
		fmt.Fprint(tw, "\tUSED EXISTING\tWROTE ONE\tLOOKED UP FIRST\tEXISTING CALLS\tFAILED")
	}
	fmt.Fprintln(tw)
	usage := func(s *taskStats) {
		prompt := "-"
		if s.prompts > 0 {
			prompt = fmt.Sprint((s.promptTokens + s.prompts/2) / s.prompts)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d", s.name, prompt, s.failedCalls, s.runPlugin, s.describe)
		if seeded {
			fmt.Fprintf(tw, "\t%d/%d\t%d/%d\t%d/%d\t%d\t%d",
				s.usedSeeded, s.runs, s.wroteOwn, s.runs, s.lookedUp, s.runs, s.seededCalls, s.seededFailures)
		}
		fmt.Fprintln(tw)
	}
	for _, name := range order {
		usage(byTask[name])
	}
	if len(order) > 1 {
		usage(total)
	}
	tw.Flush()
	b.WriteString("\nFIRST PROMPT: average tokens in a run's first request, as the server counted them. FAILED CALLS: tool calls of any kind that returned an error.\n")
	b.WriteString("RUN_PLUGIN, DESCRIBE_PLUGIN: calls to those tools.\n")
	if seeded {
		b.WriteString("USED EXISTING: runs that got a result from the plugins the task is about, or from any that was there at the start if it names none.\n")
		b.WriteString("WROTE ONE: runs that wrote a plugin. LOOKED UP FIRST: runs that called describe_plugin on an existing plugin before using it.\n")
		b.WriteString("EXISTING CALLS, FAILED: calls to plugins that were there at the start, directly or through run_plugin, and how many returned an error.\n")
	}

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
