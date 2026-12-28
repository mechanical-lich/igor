package eval

import (
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
)

var evalDir = filepath.Join("..", "..", "eval")

type user map[string]string

func (u user) num(column string) float64 {
	n, err := strconv.ParseFloat(u[column], 64)
	if err != nil {
		panic(err)
	}
	return n
}

func (u user) time(column string) time.Time {
	at, err := time.Parse(time.RFC3339, u[column])
	if err != nil {
		panic(err)
	}
	return at
}

func users(t *testing.T) (all []user, byName map[string]user) {
	t.Helper()
	f, err := os.Open(filepath.Join(evalDir, "fixtures", "data", "users.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	byName = map[string]user{}
	for _, row := range rows[1:] {
		u := user{}
		for i, column := range rows[0] {
			u[column] = row[i]
		}
		all = append(all, u)
		byName[u["username"]] = u
	}
	return all, byName
}

// The answers in plugin-tasks.json, worked out here from the CSV without the
// plugins, together with what a likely mistake gives, which must not pass.
func TestPluginTaskAnswers(t *testing.T) {
	all, byName := users(t)
	count := func(keep func(user) bool) (n int) {
		for _, u := range all {
			if keep(u) {
				n++
			}
		}
		return n
	}

	health := func(u user) int {
		score := 40 + min(int(u.num("login_count")/25), 30) - 3*int(u.num("failed_logins_30d"))
		if u["mfa_enabled"] == "true" {
			score += 20
		}
		if u["is_active"] == "false" {
			score -= 25
		}
		return score
	}
	risk := func(u user) float64 {
		points := u.num("failed_logins_30d")
		if u["mfa_enabled"] == "false" {
			points += 4
		}
		if u["is_admin"] == "true" {
			points += 6
		}
		return points
	}
	engaged := func(floor float64) int {
		return count(func(u user) bool {
			score := u.num("login_count")/10 + u.num("avg_session_minutes")
			if u["newsletter_opt_in"] == "true" {
				score += 5
			}
			if u["beta_tester"] == "true" {
				score += 15
			}
			return score >= floor
		})
	}
	tulipLogins := func(activeOnly bool) (sum int) {
		for _, u := range all {
			if (u["country"] == "DE" || u["country"] == "NL") && (!activeOnly || u["is_active"] == "true") {
				sum += int(u.num("login_count"))
			}
		}
		return sum
	}
	sleepers := 0
	cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(-45 * 24 * time.Hour)
	for _, u := range all {
		if u.num("login_count") >= 200 && !u.time("last_login_at").After(cutoff) {
			sleepers += map[string]int{"free": 0, "pro": 19, "team": 85, "enterprise": 640}[u["plan"]]
		}
	}
	tapir := byName["icy_tapir14"]
	if tapir["plan"] != "free" {
		t.Fatal("the points below are for the free plan")
	}
	points := int(tapir.num("login_count")) + 250
	signup := byName["keen_quokka19"].time("signup_at")
	fiscal := signup.AddDate(0, 2, 1-signup.Day()) // November is month one
	quarter := func(at time.Time) string { return fmt.Sprintf("FY%d Q%d", at.Year(), (int(at.Month())+2)/3) }

	answers := map[string]struct {
		right any
		wrong []any
	}{
		"health_of_account":     {health(byName["calm_puffin9"]), nil},
		"raised_risk_tier":      {count(func(u user) bool { return risk(u) >= 7 && risk(u) < 14 }), []any{count(func(u user) bool { return risk(u) >= 14 }), count(func(u user) bool { return risk(u) < 7 })}},
		"engagement_floor":      {engaged(80), []any{engaged(50)}},
		"active_region_logins":  {tulipLogins(true), []any{tulipLogins(false)}},
		"promo_points":          {points * 2, []any{points}},
		"cohort_yearly_value":   {sleepers * 10, []any{sleepers, sleepers * 12}},
		"document_code":         {fmt.Sprintf("FN-%s-%s%02d", "2603", "TEP", len("Travel Expense Policy")), nil},
		"signup_fiscal_quarter": {quarter(fiscal), []any{quarter(signup)}},
	}

	tasks, err := LoadTasks(filepath.Join(evalDir, "plugin-tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != len(answers) {
		t.Errorf("%d tasks but %d answers", len(tasks), len(answers))
	}
	for _, task := range tasks {
		answer, ok := answers[task.Name]
		if !ok {
			t.Errorf("no answer worked out for %s", task.Name)
			continue
		}
		if !task.Check(fmt.Sprintf("It is %v.", answer.right)) {
			t.Errorf("%s: the answer %v does not match %v", task.Name, answer.right, task.Expect)
		}
		for _, wrong := range answer.wrong {
			if task.Check(fmt.Sprintf("It is %v.", wrong)) {
				t.Errorf("%s: the wrong answer %v matches %v", task.Name, wrong, task.Expect)
			}
		}
		if len(task.Uses) == 0 {
			t.Errorf("%s does not say which plugin it is about", task.Name)
		}
	}
}

func run(name string, args map[string]any) llm.Message {
	return call("same id", "run_plugin", map[string]any{"name": name, "args": args})
}

const usersPath = "data/users.csv"

// Each task can be done with the existing plugins and gives the known answer.
// The script answers with whatever the last tool returned.
func TestPluginTasksCanBeSolved(t *testing.T) {
	scripts := map[string][]llm.Message{
		"health_of_account":    {run("account_health", map[string]any{"source": usersPath, "acct_ref": "calm_puffin9"})},
		"raised_risk_tier":     {call("d", "describe_plugin", map[string]any{"name": "risk_tier_count"}), run("risk_tier_count", map[string]any{"source": usersPath, "tier_code": "T2"})},
		"engagement_floor":     {run("engaged_users", map[string]any{"source": usersPath, "floor_score": 80})},
		"active_region_logins": {run("region_rollup", map[string]any{"source": usersPath, "region_key": "tulip", "active_only": true})},
		"promo_points":         {run("loyalty_points", map[string]any{"source": usersPath, "member": "icy_tapir14", "promo_factor": 2})},
		"cohort_yearly_value": {run("extract_cohort", map[string]any{"source": usersPath, "cohort_code": "sleepers", "out_file": "s.csv"}),
			run("cohort_value", map[string]any{"cohort_file": "s.csv", "billing_cycle": "yearly"})},
		"document_code":         {run("document_ref", map[string]any{"title": "Travel Expense Policy", "owner_unit": "finance", "issued_on": "2026-03-14"})},
		"signup_fiscal_quarter": {run("fiscal_quarter", map[string]any{"on_date": "2025-08-18T08:02:13Z"})},
	}
	tasks, err := LoadTasks(filepath.Join(evalDir, "plugin-tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{config.PluginsFull, config.PluginsIndex} {
		cfg := config.Default()
		cfg.PluginMode = mode
		next := 0
		results, err := Run(context.Background(), tasks, Options{
			Config: cfg, FixturesDir: filepath.Join(evalDir, "fixtures"), PluginsDir: filepath.Join(evalDir, "plugins"),
			OutDir: t.TempDir(), Runs: 1, Timeout: time.Minute,
			NewModel: func() llm.Client { next++; return &echo{replies: scripts[tasks[next-1].Name]} },
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range results {
			if !r.Passed || !r.UsedSeeded || r.PluginWrites != 0 || r.SeededFailures != 0 || r.Seeded < 30 || r.PluginMode != mode {
				t.Errorf("%s: %+v", mode, r)
			}
			// describe_plugin exists only in index mode.
			if want := mode == config.PluginsIndex && r.Task == "raised_risk_tier"; r.DescribedFirst != want {
				t.Errorf("%s: %s: described first is %v", mode, r.Task, r.DescribedFirst)
			}
		}
	}
}

// echo makes the calls it is given and then answers with the last result.
type echo struct {
	replies []llm.Message
	tools   []string
}

func (m *echo) Chat(_ context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	for _, tool := range tools {
		m.tools = append(m.tools, tool.Function.Name)
	}
	reply := llm.Message{Content: messages[len(messages)-1].Content}
	if len(m.replies) > 0 {
		reply, m.replies = m.replies[0], m.replies[1:]
	}
	reply.Role = llm.RoleAssistant
	reply.Usage = &llm.Usage{PromptTokens: 1000 * len(messages), CompletionTokens: 5}
	return reply, nil
}

func TestReportTellsHowPluginsWereUsed(t *testing.T) {
	seeds := t.TempDir()
	os.WriteFile(filepath.Join(seeds, "rows.bas"), []byte(strings.Replace(goodPlugin, `"count_rows"`, `"rows"`, 1)), 0o644)
	fixtures := t.TempDir()
	os.MkdirAll(filepath.Join(fixtures, "data"), 0o755)
	os.WriteFile(filepath.Join(fixtures, "data", "rows.csv"), []byte("id\n1\n2\n3\n"), 0o644)

	rewrite := call("w", "run_plugin", map[string]any{"name": "write_file", "args": map[string]any{"path": "plugins/rows.bas", "content": goodPlugin}})
	scripts := [][]llm.Message{
		// Looks it up, gets the call wrong once, then right.
		{call("1", "describe_plugin", map[string]any{"name": "rows"}), run("row", nil), run("rows", nil)},
		// Calls it directly, and looks it up too late.
		{call("1", "rows", nil), call("2", "describe_plugin", map[string]any{"name": "rows"}), run("rows", nil)},
		// Writes its own instead.
		{write(goodPlugin), run("count_rows", nil)},
		// Replaces it, so it is not the existing one any more.
		{rewrite, run("count_rows", nil)},
	}
	next := 0
	cfg := config.Default()
	cfg.PluginMode = config.PluginsIndex
	cfg.DisabledTools = []string{"http_get"}
	var models []*echo
	opts := Options{
		Config: cfg, FixturesDir: fixtures, PluginsDir: seeds, OutDir: t.TempDir(), Runs: 4, Timeout: time.Minute, Without: []string{"http_get", "query_csv"},
		NewModel: func() llm.Client {
			next++
			models = append(models, &echo{replies: scripts[next-1]})
			return models[next-1]
		},
	}
	results, err := Run(context.Background(), []Task{{Name: "rows", Prompt: "How many?", Uses: []string{"rows"}, Expect: []string{`\b3\b`}}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	type usage struct {
		run, describe, calls, failures, writes int
		used, first                            bool
	}
	want := []usage{
		{2, 1, 1, 0, 0, true, true},
		{1, 1, 2, 0, 0, true, false},
		{1, 0, 0, 0, 1, false, false},
		{2, 0, 0, 0, 1, false, false},
	}
	for i, r := range results {
		got := usage{r.RunPluginCalls, r.DescribeCalls, r.SeededCalls, r.SeededFailures, r.PluginWrites, r.UsedSeeded, r.DescribedFirst}
		if got != want[i] || !r.Passed || r.FirstPrompt != 2000 || r.Seeded != 1 {
			t.Errorf("run %d: %+v\nwant %+v", i+1, r, want[i])
		}
	}
	if results[0].ToolFailures != 1 {
		t.Errorf("the call to a plugin that is not there should count as failed: %+v", results[0])
	}
	if slices.Contains(models[0].tools, "http_get") || slices.Contains(models[0].tools, "query_csv") || !slices.Contains(models[0].tools, "describe_plugin") {
		t.Errorf("tools offered: %v", models[0].tools)
	}

	report := strings.Join(strings.Fields(Report(results)), " ")
	for _, want := range []string{
		"Plugin mode: index. Plugins in the workspace at the start: 1.",
		"FIRST PROMPT FAILED CALLS RUN_PLUGIN DESCRIBE_PLUGIN USED EXISTING WROTE ONE LOOKED UP FIRST EXISTING CALLS FAILED rows 2000 1 6 2 2/4 2/4 1/4 3 0",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report does not contain %q:\n%s", want, Report(results))
		}
	}
}

func TestSeedsAreCheckedBeforeAnyRun(t *testing.T) {
	broken := t.TempDir()
	os.WriteFile(filepath.Join(broken, "x.bas"), []byte("function"), 0o644)
	for _, c := range []struct{ dir, uses, want string }{
		{broken, "", "x.bas in " + broken + " does not load"},
		{t.TempDir(), "", "there are no plugins in"},
		{filepath.Join(broken, "nope"), "", "copy plugins"},
		{"", "account_health", "seed the folder that has it"},
		{filepath.Join(evalDir, "plugins"), "accountant", "about the plugin accountant"},
	} {
		task := Task{Name: "t", Prompt: "p"}
		if c.uses != "" {
			task.Uses = []string{c.uses}
		}
		_, err := Run(context.Background(), []Task{task}, Options{
			Config: config.Default(), PluginsDir: c.dir, OutDir: t.TempDir(), Runs: 1, Timeout: time.Minute,
			NewModel: func() llm.Client { t.Error("the model was asked"); return &echo{} },
		})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s, %q: got %v, want %q", c.dir, c.uses, err, c.want)
		}
	}
}
