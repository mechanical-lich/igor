package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const peopleCSV = `name,plan,age,spent,seen,note
Ada,pro,9,1.10,2026-11-13T22:08:38Z,"likes tea, not coffee"
Bob,free,10,2.20,2026-08-31T23:59:59Z,
Cy,pro,100,,2026-09-01T00:00:00Z,"said ""hi"""
Di,Free,,3.30,,TEA
Ed,team,25,-1,2025-12-01T08:00:00Z,n/a
`

// filter is one entry of where; an op without a value has two arguments.
func filter(column, op string, value ...any) map[string]any {
	f := map[string]any{"column": column, "op": op}
	if len(value) > 0 {
		f["value"] = value[0]
	}
	return f
}

type args = map[string]any

// queryer returns a function that runs query_csv on the given CSV text.
func queryer(t *testing.T, text string) func(args) (string, error) {
	t.Helper()
	call, dir := builtins(t)
	if err := os.WriteFile(filepath.Join(dir, "a.csv"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return func(a args) (string, error) {
		if a["path"] == nil {
			a["path"] = "a.csv"
		}
		return call("query_csv", a)
	}
}

func TestQueryCSVPreview(t *testing.T) {
	query := queryer(t, peopleCSV+"Flo,pro,1,1,,"+strings.Repeat("é", 70)+"\n")
	got, err := query(args{})
	want := "6 rows, 6 columns. Only the first 5 rows are shown:\n" + strings.TrimSpace(peopleCSV)
	if err != nil || got != want {
		t.Errorf("got %q, %v\nwant %q", got, err, want)
	}

	// Empty options are the same as none.
	if again, err := query(args{"where": []any{}, "columns": "", "limit": nil, "sort": ""}); err != nil || again != got {
		t.Errorf("empty options gave %q, %v", again, err)
	}

	got, err = queryer(t, "a\n"+strings.Repeat("é", 70)+"\n")(args{})
	if want := "1 row, 1 column.\nLong cells are cut short here.\na\n" + strings.Repeat("é", 60) + "..."; err != nil || got != want {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err = queryer(t, "a,b\n")(args{}); err != nil || got != "0 rows, 2 columns.\na,b" {
		t.Errorf("header only: %q, %v", got, err)
	}
}

func TestQueryCSVOperators(t *testing.T) {
	query := queryer(t, peopleCSV)
	for _, tc := range []struct {
		where any
		want  string
	}{
		{[]any{filter("plan", "=", "pro")}, "Ada Cy"},
		{[]any{filter("plan", "==", "free")}, "Bob"}, // case matters
		{[]any{filter("plan", "!=", "pro")}, "Bob Di Ed"},
		{[]any{filter("age", "=", "9.0")}, "Ada"},
		{[]any{filter("age", ">", 9)}, "Bob Cy Ed"}, // as text "10" < "9"
		{[]any{filter("age", ">=", "10")}, "Bob Cy Ed"},
		{[]any{filter("age", "<", 25)}, "Ada Bob"}, // not the blank one
		{[]any{filter("age", "lte", 25)}, "Ada Bob Ed"},
		{[]any{filter("note", "contains", "tea")}, "Ada"},
		{[]any{filter("note", "contains", ", not")}, "Ada"},
		{[]any{filter("note", "=", `said "hi"`)}, "Cy"},
		{[]any{filter("note", "empty")}, "Bob"},
		{[]any{filter("age", "is not empty")}, "Ada Bob Cy Ed"},
		{[]any{filter("seen", "<", "2026-09-01")}, "Bob Ed"},
		{[]any{filter("seen", ">=", "2026-09-01")}, "Ada Cy"},
		{[]any{filter("seen", ">", "2026-09-01")}, "Ada"},
		{[]any{filter("seen", "<=", "2026-08-31T23:59:59Z")}, "Bob Ed"},
		{[]any{filter("seen", "<", 2026)}, "Ed"},
		{[]any{filter("seen", ">=", "2026-09")}, "Ada Cy"},
		{[]any{filter("plan", "=", "pro"), filter("age", ">", 50)}, "Cy"},
		// Shapes models send.
		{`[{"column": "age", "op": ">", "value": 50}]`, "Cy"},
		{[]any{`{"column": "age", "op": ">", "value": 50}`}, "Cy"},
		{filter("age", ">", 50), "Cy"},
		{[]any{args{"column": "AGE", "operator": ">", "value": 50}}, "Cy"},
	} {
		got, err := query(args{"where": tc.where, "columns": []any{"name"}})
		if err != nil {
			t.Errorf("%v: %v", tc.where, err)
			continue
		}
		_, names, _ := strings.Cut(got, "\nname\n")
		if names = strings.ReplaceAll(names, "\n", " "); names != tc.want {
			t.Errorf("%v gave %q, want %q", tc.where, got, tc.want)
		}
		if want := fmt.Sprintf("%d of 5 rows matched.", len(strings.Fields(tc.want))); !strings.HasPrefix(got, want) {
			t.Errorf("%v gave %q, want it to start with %q", tc.where, got, want)
		}
	}
}

func TestCompareCells(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"99", "1178", -1},
		{" 7 ", "7.0", 0},
		{"-2", "1e1", -1},
		{"5.", ".5", 1},
		{"9007199254740993", "9007199254740992", 1}, // the same as a float64
		{"1e999999999", "5", -1},                    // too large, so text
		{"1e-999999999", "0", 0},
		{"0x10", "9", -1}, // not a number, so text
		{"2026-11-13T22:08:38Z", "2026-09-01", 1},
		{"2026-09-01", "2026-09-01T00:00:00Z", 0},
		{"2026-09-01 10:00:00", "2026-09-01T09:59:59Z", 1},
		{"2026-01-01T10:00:00.5Z", "2026-01-01T10:00:00Z", 1},     // as text it is less
		{"2026-01-01T01:00:00+05:00", "2025-12-31T21:00:00Z", -1}, // both have a zone
		{"2025-12-31T23:00:00-05:00", "2026-01-01", -1},           // only one has
		{"B", "a", -1},
	} {
		if got := compareCells(parseCell(tc.a), parseCell(tc.b)); got != tc.want {
			t.Errorf("compare %q with %q = %d, want %d", tc.a, tc.b, got, tc.want)
		}
		if got := compareCells(parseCell(tc.b), parseCell(tc.a)); got != -tc.want {
			t.Errorf("compare %q with %q = %d, want %d", tc.b, tc.a, got, -tc.want)
		}
	}
}

func TestQueryCSVAggregates(t *testing.T) {
	query := queryer(t, peopleCSV)
	pro := []any{filter("plan", "=", "pro")}
	for _, tc := range []struct {
		args args
		want string
	}{
		{args{"aggregate": "count"}, "5 of 5 rows matched."},
		{args{"aggregate": "count", "where": pro}, "2 of 5 rows matched."},
		{args{"aggregate": "count", "aggregate_column": "age"}, "5 of 5 rows matched.\ncount = 5\ncount is of rows, including 1 with a blank age."},
		{args{"aggregate": "sum", "aggregate_column": "age"}, "5 of 5 rows matched.\nsum(age) = 144\n1 blank age cell was skipped."},
		// 5.6 exactly, which adding floats does not give.
		{args{"aggregate": "sum", "aggregate_column": "spent"}, "5 of 5 rows matched.\nsum(spent) = 5.6\n1 blank spent cell was skipped."},
		{args{"aggregate": "avg", "aggregate_column": "age", "where": pro}, "2 of 5 rows matched.\navg(age) = 54.5"},
		{args{"aggregate": "average", "aggregate_column": "age", "where": []any{filter("age", "<", 26)}}, "3 of 5 rows matched.\navg(age) = 14.666667\n1 row has a blank age and cannot match <."},
		{args{"aggregate": "min", "aggregate_column": "age", "where": []any{filter("age", "not_empty")}}, "4 of 5 rows matched.\nmin(age) = 9"},
		{args{"aggregate": "max", "aggregate_column": "age", "where": pro}, "2 of 5 rows matched.\nmax(age) = 100"},
		{args{"aggregate": "max", "aggregate_column": "seen", "where": pro}, "2 of 5 rows matched.\nmax(seen) = 2026-11-13T22:08:38Z"},
		{args{"aggregate": "min", "aggregate_column": "name"}, "5 of 5 rows matched.\nmin(name) = Ada"},
		{args{"aggregate": `["min", "max"]`, "aggregate_column": "age", "where": pro}, "2 of 5 rows matched.\nmin(age) = 9\nmax(age) = 100"},
		// Nothing to add up is not 0.
		{args{"aggregate": "sum", "aggregate_column": "age", "where": []any{filter("age", "empty")}}, "1 of 5 rows matched.\nsum(age) = none, as there are no values\n1 blank age cell was skipped."},
		{args{"aggregate": "sum", "aggregate_column": "age", "limit": 2, "where": pro}, "2 of 5 rows matched.\nsum(age) = 109\nsort and limit do not apply here: the aggregate covers every matching row."},
	} {
		if got, err := query(tc.args); err != nil || got != tc.want {
			t.Errorf("%v\ngot  %q, %v\nwant %q", tc.args, got, err, tc.want)
		}
	}
}

func TestQueryCSVGroups(t *testing.T) {
	query := queryer(t, "team,kind,n\nred,a,2\nblue,a,10\nred,b,3\ngreen,b,\nblue,b,1\nred,a,\n")
	for _, tc := range []struct {
		args args
		want string
	}{
		{args{"group_by": "team"}, "6 of 6 rows matched. They form 3 groups, sorted by count as numbers, largest first.\nteam,count\nred,3\nblue,2\ngreen,1"},
		{args{"group_by": []any{"team"}, "aggregate": "count", "limit": "1"}, "6 of 6 rows matched. They form 3 groups, sorted by count as numbers, largest first. Showing only the first 1 of these 3 groups, as limit is 1.\nteam,count\nred,3"},
		{args{"group_by": []any{"team"}, "sort": "team"}, "6 of 6 rows matched. They form 3 groups, sorted by team as text, A to Z.\nteam,count\nblue,2\ngreen,1\nred,3"},
		// Numeric order, and the group without a value last either way.
		{args{"group_by": []any{"team"}, "aggregate": "sum", "aggregate_column": "n"}, "6 of 6 rows matched. They form 3 groups, sorted by sum(n) as numbers, largest first, blanks last.\n2 blank n cells were skipped.\nteam,sum(n)\nblue,11\nred,5\ngreen,"},
		{args{"group_by": []any{"team"}, "aggregate": "sum", "aggregate_column": "n", "sort": "sum"}, "6 of 6 rows matched. They form 3 groups, sorted by sum(n) as numbers, smallest first, blanks last.\n2 blank n cells were skipped.\nteam,sum(n)\nred,5\nblue,11\ngreen,"},
		{args{"group_by": []any{"team"}, "aggregate": "avg", "aggregate_column": "n", "sort": "n", "descending": true, "where": []any{filter("n", "not_empty")}}, "4 of 6 rows matched. They form 2 groups, sorted by avg(n) as numbers, largest first.\nteam,avg(n)\nblue,5.5\nred,2.5"},
		{args{"group_by": `["team", "kind"]`, "limit": 2}, "6 of 6 rows matched. They form 5 groups, sorted by count as numbers, largest first. Showing only the first 2 of these 5 groups, as limit is 2. 3 more groups have the same count as the last one shown.\nteam,kind,count\nred,a,2\nblue,a,1"},
		{args{"group_by": "kind", "where": []any{filter("n", ">", 99)}}, "0 of 6 rows matched.\n2 rows have a blank n and cannot match >."},
	} {
		if got, err := query(tc.args); err != nil || got != tc.want {
			t.Errorf("%v\ngot  %q, %v\nwant %q", tc.args, got, err, tc.want)
		}
	}
}

func TestQueryCSVSortAndLimit(t *testing.T) {
	query := queryer(t, "k,n\na,99\nb,1178\nc,\nd,n/a\ne,5\n")
	for _, tc := range []struct {
		args args
		want string
	}{
		{args{"sort": "n"}, "e a b d c"},
		{args{"sort": "n", "descending": true}, "b a e d c"},
		{args{"sort": "n desc"}, "b a e d c"},
		{args{"sort": "k", "descending": "true"}, "e d c b a"},
	} {
		got, err := query(tc.args)
		_, table, _ := strings.Cut(got, "\nk,n\n")
		var keys []string
		for _, line := range strings.Split(table, "\n") {
			keys = append(keys, line[:min(1, len(line))])
		}
		if err != nil || strings.Join(keys, " ") != tc.want {
			t.Errorf("%v gave %q, %v; want %q", tc.args, got, err, tc.want)
		}
	}

	got, err := query(args{"sort": "n", "descending": true, "limit": 2, "columns": "k, n"})
	if want := "5 of 5 rows matched, sorted by n, which mixes kinds: numbers (largest first), then text (Z to A), blanks last. Showing only the first 2 of these 5 rows, as limit is 2.\nk,n\nb,1178\na,99"; err != nil || got != want {
		t.Errorf("got %q, %v", got, err)
	}
	// A limit that cuts nothing off is not mentioned.
	if got, err := query(args{"limit": 5}); err != nil || strings.Contains(got, "only") {
		t.Errorf("got %q, %v", got, err)
	}

	many := "n\n" + strings.Repeat("1\n", 21)
	if got, err := queryer(t, many)(args{"columns": "n"}); err != nil || !strings.Contains(got, "PARTIAL LIST: only the first 20 of these 21 rows") || strings.Count(got, "\n1") != 20 {
		t.Errorf("default limit: %q, %v", got, err)
	}
}

func TestQueryCSVShowsTheSortColumn(t *testing.T) {
	query := queryer(t, "k,x,n\na,p,9\nb,q,10\n")
	for _, tc := range []struct {
		columns any
		want    string
	}{
		{"k", "k,n\nb,10\na,9"},
		{[]any{"x", "k"}, "x,k,n\nq,b,10\np,a,9"},
		{[]any{"n", "k"}, "n,k\n10,b\n9,a"}, // where it was asked for, and once
		{nil, "k,x,n\nb,q,10\na,p,9"},
	} {
		got, err := query(args{"columns": tc.columns, "sort": "N", "descending": true})
		if want := "2 of 2 rows matched, sorted by n as numbers, largest first.\n" + tc.want; err != nil || got != want {
			t.Errorf("columns %v\ngot  %q, %v\nwant %q", tc.columns, got, err, want)
		}
	}
	if got, err := query(args{"columns": "k"}); err != nil || got != "2 of 2 rows matched.\nk\na\nb" {
		t.Errorf("unsorted: %q, %v", got, err)
	}
}

func TestQueryCSVSaysHowItSorted(t *testing.T) {
	for _, tc := range []struct{ cells, up, down string }{
		{"999,1178", "as numbers, smallest first", "as numbers, largest first"},
		{"2026-01-02,2025-01-01T10:00:00Z", "as dates, earliest first", "as dates, latest first"},
		{"b,a", "as text, A to Z", "as text, Z to A"},
		{"5,,7", "as numbers, smallest first, blanks last", "as numbers, largest first, blanks last"},
		{"5,n/a", "mixes kinds: numbers (smallest first), then text (A to Z)", "mixes kinds: numbers (largest first), then text (Z to A)"},
		{"x,2026-01-02,5,", "mixes kinds: numbers (smallest first), then dates (earliest first), then text (A to Z), blanks last",
			"mixes kinds: numbers (largest first), then dates (latest first), then text (Z to A), blanks last"},
		{",", "is all blank", "is all blank"},
	} {
		query := queryer(t, "k,n\nk,"+strings.ReplaceAll(tc.cells, ",", "\nk,")+"\n")
		for descending, want := range map[bool]string{false: tc.up, true: tc.down} {
			sep := " "
			if !strings.HasPrefix(want, "as ") {
				sep = ", which "
			}
			got, err := query(args{"sort": "n", "descending": descending})
			first, _, _ := strings.Cut(got, "\n")
			if err != nil || !strings.HasSuffix(first, "matched, sorted by n"+sep+want+".") {
				t.Errorf("%q, descending %v: %q, %v; want %q", tc.cells, descending, first, err, want)
			}
		}
	}
}

func TestQueryCSVTiesAtTheCutoff(t *testing.T) {
	query := queryer(t, "k,n\na,7\nb,9\nc,7.0\nd,7\ne,5\ne,\nd, \n")
	for _, tc := range []struct {
		args args
		want string // "" for no message
	}{
		{args{"sort": "n", "descending": true, "limit": 2}, "2 more rows have the same n as the last one shown."},
		{args{"sort": "n", "descending": true, "limit": 3}, "1 more row has the same n as the last one shown."},
		{args{"sort": "n", "descending": true, "limit": 1}, ""},
		{args{"sort": "n", "descending": true, "limit": 4}, ""},                             // a tie, but all of it shown
		{args{"sort": "n", "limit": 6}, "1 more row has the same n as the last one shown."}, // both blank
		{args{"sort": "n", "limit": 7}, ""},
		{args{"limit": 1}, ""},
		{args{"group_by": "k", "limit": 1}, "1 more group has the same count as the last one shown."},
		{args{"group_by": "k", "limit": 3}, "2 more groups have the same count as the last one shown."},
		{args{"group_by": "k", "limit": 2}, ""},
		{args{"group_by": "k"}, ""},
	} {
		got, err := query(tc.args)
		first, _, _ := strings.Cut(got, "\n")
		if err != nil || strings.Contains(first, "the same") != (tc.want != "") || !strings.HasSuffix(first, tc.want) {
			t.Errorf("%v: %q, %v; want %q", tc.args, first, err, tc.want)
		}
	}
}

func TestQueryCSVNotes(t *testing.T) {
	query := queryer(t, peopleCSV)
	got, err := query(args{"where": []any{filter("plan", "=", "Pro")}})
	if want := "0 of 5 rows matched.\nNone of the 5 rows checked had plan = \"Pro\". The values there include \"pro\", \"free\", \"Free\", \"team\"."; err != nil || got != want {
		t.Errorf("got %q, %v", got, err)
	}

	mixed := queryer(t, "n\n5\nn/a\n20\n")
	if got, err := mixed(args{"where": []any{filter("n", ">", 9)}, "aggregate": "count"}); err != nil || !strings.Contains(got, `1 cell in n not a number (such as "n/a")`) {
		t.Errorf("got %q, %v", got, err)
	}

	stray := queryer(t, "a,b\n1,200,x\n2\n")
	if got, err := stray(args{"columns": "b"}); err != nil || !strings.Contains(got, "1 row has more cells") || !strings.HasSuffix(got, "b\n200\n\"\"") {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestQueryCSVErrors(t *testing.T) {
	query := queryer(t, peopleCSV)
	const columns = "the columns are name, plan, age, spent, seen, note"
	for _, tc := range []struct {
		args args
		want string
	}{
		{args{"path": "none.csv"}, `"none.csv": no such file`},
		{args{"path": "../a.csv", "aggregate": "count"}, "path escapes"},
		{args{"path": "../../etc/passwd"}, "path escapes"},
		{args{"path": "."}, "is a directory"},
		{args{"where": []any{filter("agee", "=", 1)}}, `no column named "agee"; ` + columns},
		{args{"columns": []any{"x"}}, columns},
		{args{"group_by": "x"}, columns},
		{args{"sort": "x"}, columns},
		{args{"aggregate": "sum", "aggregate_column": "x"}, columns},
		{args{"aggregate": "sum"}, "needs aggregate_column; " + columns},
		{args{"where": []any{filter("age", "like", 1)}}, "unknown op \"like\" in the filter on age; use one of = != < <= > >= contains empty not_empty"},
		{args{"where": []any{args{"column": "age", "value": 1}}}, "use one of = !="},
		{args{"where": []any{args{"age": 1}}}, `unknown key "age"`},
		{args{"where": "age > 5"}, "must be a list of filters"},
		{args{"where": "[{"}, "where is not valid JSON"},
		{args{"where": []any{filter("age", ">")}}, "has no value"},
		{args{"where": []any{filter("age", ">", "")}}, "use op empty"},
		{args{"where": []any{filter("plan", "=", []any{"a", "b"})}}, "single value"},
		{args{"aggregate": "median", "aggregate_column": "age"}, "use count, sum, avg, min or max"},
		{args{"aggregate": "sum", "aggregate_column": "note"}, `cannot sum note: 4 cells are not a number, such as "likes tea, not coffee"`},
		{args{"aggregate_column": "age"}, "needs aggregate"},
		{args{"aggregate": "max", "aggregate_column": "age", "columns": "name"}, "limit 1"},
		{args{"group_by": "plan", "sort": "age"}, "use one of plan, count"},
		{args{"limit": 0}, "1 or more"},
		{args{"limit": "all"}, "whole number"},
		{args{"descending": true}, "needs sort"},
		{args{"filter": []any{}}, `unknown argument "filter"; the arguments are path, where`},
	} {
		if got, err := query(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v\ngot  %q, %v\nwant an error with %q", tc.args, got, err, tc.want)
		}
	}

	if _, err := queryer(t, "")(args{}); err == nil || !strings.Contains(err.Error(), "file is empty") {
		t.Errorf("empty file: %v", err)
	}
	if _, err := queryer(t, "n\n5\nx\n")(args{"aggregate": "max", "aggregate_column": "n"}); err == nil || !strings.Contains(err.Error(), "mixes") {
		t.Errorf("max of numbers and text: %v", err)
	}

	// Dates whose text does not sort by time.
	us := queryer(t, "d\n11/13/2026\n02/01/2027\n")
	for _, a := range []args{
		{"sort": "d"},
		{"aggregate": "max", "aggregate_column": "d"},
		{"where": []any{filter("d", "<", "2026-12-01")}},
		{"where": []any{filter("d", "<", "12/01/2026")}},
	} {
		if got, err := us(a); err == nil || !strings.Contains(err.Error(), "like 2026-11-30") {
			t.Errorf("%v: %q, %v", a, got, err)
		}
	}
}

// Reading goes through file_read, so its limits hold here too.
func TestQueryCSVStaysInTheSandbox(t *testing.T) {
	call, dir := builtins(t)
	outside := filepath.Join(t.TempDir(), "secret.csv")
	if err := os.WriteFile(outside, []byte("secret\n1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.csv")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "big.csv"), make([]byte, 1<<20+1), 0o644); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"link.csv": "path escapes", outside: "no such file", "big.csv": "over the 1048576 byte limit"} {
		if got, err := call("query_csv", args{"path": path}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %q, %v", path, got, err)
		}
	}
}

// Every CSV task of the evaluation can be answered with one call.
func TestQueryCSVAnswersEvalTasks(t *testing.T) {
	data, err := os.ReadFile("../../eval/fixtures/data/users.csv")
	if err != nil {
		t.Fatal(err)
	}
	query := queryer(t, string(data))
	raw, err := os.ReadFile("../../eval/tasks.json")
	if err != nil {
		t.Fatal(err)
	}
	var tasks []struct {
		Name, Prompt string
		Expect       []string
	}
	if err := json.Unmarshal(raw, &tasks); err != nil {
		t.Fatal(err)
	}

	calls := map[string]args{
		"team_plan_count":        {"where": []any{filter("plan", "=", "team")}, "aggregate": "count"},
		"admins_without_mfa":     {"where": []any{filter("is_admin", "=", true), filter("mfa_enabled", "=", false)}, "columns": []any{"username"}},
		"failed_logins":          {"where": []any{filter("failed_logins_30d", ">=", 15)}, "aggregate": "count"},
		"top_country":            {"group_by": []any{"country"}, "aggregate": "count", "limit": 1},
		"two_flag_filter":        {"where": []any{filter("beta_tester", "=", true), filter("newsletter_opt_in", "=", true)}, "aggregate": "count"},
		"sum_by_plan":            {"where": []any{filter("plan", "=", "enterprise")}, "aggregate": "sum", "aggregate_column": "login_count"},
		"average_keeps_fraction": {"aggregate": "avg", "aggregate_column": "login_count"},
		"sorted_top_three":       {"sort": "login_count", "descending": true, "limit": 3, "columns": []any{"username", "login_count"}},
		"date_filter":            {"where": []any{filter("last_login_at", "<", "2026-09-01")}, "aggregate": "count"},
	}
	for _, task := range tasks {
		a, ok := calls[task.Name]
		if !ok {
			if strings.Contains(task.Prompt, ".csv") {
				t.Errorf("no call for task %s", task.Name)
			}
			continue
		}
		delete(calls, task.Name)
		got, err := query(a)
		if err != nil {
			t.Errorf("%s: %v", task.Name, err)
			continue
		}
		t.Logf("%s:\n%s", task.Name, got)
		for _, pattern := range task.Expect {
			if !regexp.MustCompile("(?i)" + pattern).MatchString(got) {
				t.Errorf("%s: %q does not match %s", task.Name, got, pattern)
			}
		}
	}
	for name := range calls {
		t.Errorf("no task named %s", name)
	}
}
