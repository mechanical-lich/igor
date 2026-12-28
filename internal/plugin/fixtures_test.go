package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

// openWith opens a registry on a workspace that holds the evaluation's data
// and its set of existing plugins.
func openWith(t *testing.T, edit func(*config.Config)) *Registry {
	t.Helper()
	cfg := config.Default()
	cfg.Workspace = t.TempDir()
	if edit != nil {
		edit(&cfg)
	}
	eval := filepath.Join("..", "..", "eval")
	for from, to := range map[string]string{"fixtures": "", "plugins": Dir} {
		if err := os.CopyFS(filepath.Join(cfg.Workspace, to), os.DirFS(filepath.Join(eval, from))); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(cfg.Workspace, "a.md"), []byte("# One\n\ntext for ada@example.com, bob@other.org\n## Two\n"), 0o644)
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	reg, err := Open(sb, cfg)
	if err != nil {
		t.Fatal(err)
	}
	reg.Reload()
	return reg
}

func TestConfigKnowsTheBuiltinTools(t *testing.T) {
	var names []string
	for _, tool := range openWith(t, nil).Tools() {
		if tool.Builtin {
			names = append(names, tool.Name)
		}
	}
	if known := config.BuiltinTools(); !slices.Equal(names, known) {
		t.Errorf("the built-in tools are %v, but config checks disabled_tools against %v", names, known)
	}
}

func TestOpenHidesDisabledTools(t *testing.T) {
	reg := openWith(t, func(cfg *config.Config) { cfg.DisabledTools = []string{"http_get", "export_csv", "http_get"} })
	if _, ok := reg.Lookup("http_get"); ok || !reg.Disabled("http_get") || reg.Disabled("read_file") {
		t.Error("http_get should be hidden, and nothing else")
	}
	if _, err := reg.Call(context.Background(), "export_csv", `{"path": "a.csv", "rows": []}`); err == nil {
		t.Error("a disabled tool should not be callable")
	}
}

// Every plugin in eval/plugins loads without a warning and does what it says.
func TestEvaluationPluginsWork(t *testing.T) {
	reg := openWith(t, nil)
	for file, msg := range reg.Errors() {
		t.Errorf("%s does not load: %s", file, msg)
	}
	for file, warnings := range reg.NewWarnings() {
		t.Errorf("%s has warnings: %s", file, strings.Join(warnings, "\n"))
	}

	const users = "data/users.csv"
	calls := []struct {
		name string
		args map[string]any
		want string
	}{
		{"account_health", map[string]any{"source": users, "acct_ref": "calm_puffin9"}, `"health": 37`},
		{"risk_tier_count", map[string]any{"source": users, "tier_code": "t2"}, `"accounts": 31`},
		{"engaged_users", map[string]any{"source": users}, `"users": 238`},
		{"extract_cohort", map[string]any{"source": users, "cohort_code": "sleepers", "out_file": "out/s.csv"}, "out/s.csv"},
		{"cohort_value", map[string]any{"cohort_file": "out/s.csv"}, `"value": 927`},
		{"region_rollup", map[string]any{"source": users, "region_key": "tulip"}, `"logins": 16088`},
		{"loyalty_points", map[string]any{"source": users, "member": "icy_tapir14"}, `"points": 1427`},
		{"fiscal_quarter", map[string]any{"on_date": "2025-11-01T00:00:00Z"}, "FY2026 Q1"},
		{"document_ref", map[string]any{"title": "Leave", "owner_unit": "People", "issued_on": "2025-12-01"}, "PX-2512-L05"},
		{"count_by_column", map[string]any{"path": users, "column": "plan"}, `"team": 50`},
		{"column_stats", map[string]any{"path": users, "column": "login_count"}, `"max": 1178`},
		{"csv_head", map[string]any{"path": users, "count": 1}, "dusty_otter95"},
		{"csv_dedupe", map[string]any{"path": users, "key_column": "plan", "output": "plans.csv"}, "kept 4 of 500 rows"},
		{"csv_to_markdown", map[string]any{"path": "plans.csv", "columns": []string{"plan", "username"}}, "| plan | username |\n|---|---|\n| free | dusty_otter95 |"},
		{"csv_join", map[string]any{"left_path": "out/s.csv", "right_path": users, "on": "username", "output": "j.csv"}, "joined 38 rows"},
		{"inactive_users_report", map[string]any{"source": users, "as_of": "2026-12-24"}, "to reports/inactive.csv"},
		{"signup_trend", map[string]any{"source": users, "year": 2025}, `"2025-08": `},
		{"plan_mix", map[string]any{"source": users}, `"free": 57.6`},
		{"device_breakdown", map[string]any{"source": users}, `"tablet": 46`},
		{"session_buckets", map[string]any{"source": users}, `"0-15": `},
		{"word_count", map[string]any{"path": "a.md"}, "8"},
		{"line_stats", map[string]any{"path": "a.md"}, `"blank": 2`},
		{"slugify", map[string]any{"text": " Hello, big World! "}, "hello-big-world"},
		{"title_case", map[string]any{"text": "hello wORLD"}, "Hello World"},
		{"wrap_text", map[string]any{"text": "one two three", "width": 7}, "one two\nthree"},
		{"extract_emails", map[string]any{"path": "a.md", "domain": "example.com"}, "ada@example.com"},
		{"markdown_toc", map[string]any{"path": "a.md"}, "- One\n  - Two"},
		{"find_replace", map[string]any{"path": "a.md", "needle": "o", "replacement": "0", "output": "b.md"}, "in b.md"},
		{"days_between", map[string]any{"start": "2026-12-01", "finish": "2026-12-25"}, "24"},
		{"business_days", map[string]any{"start": "2026-12-21", "finish": "2026-12-27", "holidays": []string{"2026-12-25"}}, "4"},
		{"next_weekday", map[string]any{"after": "2026-12-24", "weekday": 1}, "2026-12-28"},
		{"age_in_words", map[string]any{"since": "2024-01-31", "until": "2026-03-02"}, "2 years, 1 months, "},
		{"percent_change", map[string]any{"before": 8, "after": 9}, "12.5"},
	}
	tried := map[string]bool{}
	for _, c := range calls {
		tried[c.name] = true
		args, _ := json.Marshal(c.args)
		got, err := reg.Call(context.Background(), c.name, string(args))
		if err != nil || !strings.Contains(got, c.want) {
			t.Errorf("%s(%s) = %q, %v; want %q", c.name, args, got, err, c.want)
		}
	}
	for _, tool := range reg.Tools() {
		if !tool.Builtin && !tried[tool.Name] {
			t.Errorf("%s is not tried by this test", tool.Name)
		}
	}
}
