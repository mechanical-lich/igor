package eval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
)

// Two answers from a real model, both right.
const (
	escapedAdmins = "The admin users in `data/users.csv` who do not have MFA enabled are:\n*   calm\\_puffin9\n*   keen\\_quokka19"
	escapedTop    = "1. keen\\_lynx53 (1178)\n2. icy\\_tapir14 (1177)\n3. gentle\\_otter16 (1168)"
)

func TestMarkdownCannotHideARightAnswer(t *testing.T) {
	shipped := map[string]Task{}
	for _, file := range []string{"tasks.json", "plugin-tasks.json"} {
		tasks, err := LoadTasks(filepath.Join("..", "..", "eval", file))
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			shipped[task.Name] = task
		}
	}
	for _, c := range []struct {
		task, answer string
		want         bool
	}{
		{"admins_without_mfa", escapedAdmins, true},
		{"admins_without_mfa", strings.Replace(escapedAdmins, "quokka19", "quokka1", 1), false},
		{"sorted_top_three", escapedTop, true},
		{"sorted_top_three", "1. icy\\_tapir14\n2. keen\\_lynx53\n3. gentle\\_otter16", false}, // the wrong order

		{"sorted_top_three", "keen*_*lynx53, **icy**_tapir14 and `gentle`_`otter16`", true},
		{"team_plan_count", "_50_", true},
		{"team_plan_count", "There are __50__ users.", true},
		{"team_plan_count", "**_`50`_**", true},
		{"team_plan_count", "_500_", false},
		{"team_plan_count", "**500**", false},
		{"team_plan_count", `\_50\_`, false}, // underscores the reader sees
		{"document_code", "FN\u20112603\u2011TEP21", true},
		{"document_code", `FN\-2603\-TEP21`, true},
		{"document_code", "FN\u201326\u201303\u2013TEP21", false},
		{"signup_fiscal_quarter", "The fourth\u00a0quarter of 2025", true},
		{"sum_by_plan", `4\,160`, true},
		{"sum_by_plan", "4,**160**", true},
		{"average_keeps_fraction", `307\.2`, true},
		{"average_keeps_fraction", `307\2`, false},
	} {
		task, ok := shipped[c.task]
		if !ok {
			t.Fatalf("there is no task %s", c.task)
		}
		if got := task.Check(c.answer); got != c.want {
			t.Errorf("%s: %q passed: %v, want %v", c.task, c.answer, got, c.want)
		}
	}
	// What the answer says as written always counts.
	for pattern, answer := range map[string]string{"__init__": "call `__init__`", `calm\\_puffin9`: `use calm\_puffin9`} {
		if task := (Task{Expect: []string{pattern}}); !task.Check(answer) {
			t.Errorf("%q should match %s", answer, pattern)
		}
	}
}

func TestPlainTextLeavesMeaningAlone(t *testing.T) {
	for _, same := range []string{
		`calm\puffin9 5\0 C:\new\50 end\`, "calm\\\n_puffin9", // not escapes
		"2*5*3", "2**5**3", "5*0", "5*`0`*", "2*`5`*3", "**5**0", "5`0`", // would join digits
		"5 * 0 * 3", "* one\n* two", "a_b_c", "keen_lynx53", "_start and *more", "50* and 60", // no pairs
		"*50\n60*", "~~50~~ 49", "4,160 and 4\u2013160",
	} {
		if got := plainText(same); got != same {
			t.Errorf("%q became %q", same, got)
		}
	}
	for in, want := range map[string]string{
		`\\_50`: `\_50`, `\*50\*`: "*50*", `*calm\_puffin9*`: "calm_puffin9", "***50*** x": "50 x",
		"* **50** users": "* 50 users", "_keen_lynx53_": "keen_lynx53", "4\u202f160\u20095": "4 160 5",
	} {
		if got := plainText(in); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
}

func TestAnswersAreSavedAsWritten(t *testing.T) {
	out := t.TempDir()
	results, err := Run(context.Background(), []Task{{Name: "top", Prompt: "Who?", Expect: []string{"keen_lynx53", "icy_tapir14"}}}, Options{
		Config: config.Default(), OutDir: out, Runs: 1, Timeout: time.Minute,
		NewModel: func() llm.Client { return &scripted{replies: []llm.Message{{Content: escapedTop}}} },
	})
	if err != nil || len(results) != 1 || !results[0].Passed || results[0].Answer != escapedTop {
		t.Fatalf("%+v, %v", results, err)
	}
	if err := SaveResults(out, results); err != nil {
		t.Fatal(err)
	}
	written, _ := json.Marshal(escapedTop)
	logs, _ := filepath.Glob(filepath.Join(results[0].Dir, "session-*.jsonl"))
	for _, path := range append(logs, filepath.Join(out, "results.json")) {
		if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), string(written)) {
			t.Errorf("%s does not have the answer as written: %v", filepath.Base(path), err)
		}
	}
	// The report quotes the answers that are wrong.
	results[0].Passed = false
	if report := Report(results); !strings.Contains(report, `keen\_lynx53 (1178)`) {
		t.Errorf("report:\n%s", report)
	}
}
