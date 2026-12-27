package plugin

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// csvQuery implements csv_query(text, options), the work behind the query_csv
// tool. It is in Go rather than in the tool's own script because the rules for
// comparing and adding cells need care and need testing, and because sorting
// and grouping a large file in a script is slow.
//
// options holds the tool's arguments; see builtin/query_csv.bas for what each
// means. The result is text for the model: a sentence or two saying how many
// rows matched and anything that could mislead, then the answer as CSV, which
// takes the fewest tokens.
//
// Cells are text, so every comparison goes by what the two texts look like:
//
//   - two numbers compare as numbers, exactly;
//   - two ISO dates or timestamps compare as moments. A day alone means its
//     start. If either has no time zone, the zone of the other is ignored;
//   - anything else compares as text, case included.
//
// A blank cell is never less or greater than anything.
func csvQuery(args ...any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("csv_query expects 2 arguments, got %d", len(args))
	}
	text, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("csv_query expects the CSV text as a string, got %T", args[0])
	}
	options, ok := args[1].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("csv_query expects the options as a map, got %T", args[1])
	}

	header, rows, err := readCSV(text, ',')
	if err != nil {
		return nil, fmt.Errorf("not a readable CSV file: %v", err)
	}
	if header == nil {
		return nil, fmt.Errorf("the file is empty; it has no header row")
	}
	t := &csvTable{header: header, rows: rows}
	for i, row := range rows {
		if len(row) > len(header) {
			t.tooLong++
		}
		for len(row) < len(header) {
			row = append(row, "")
		}
		rows[i] = row[:len(header)]
	}

	q, err := t.parseQuery(options)
	if err != nil {
		return nil, err
	}
	return t.run(q)
}

const (
	csvPreviewRows  = 5
	csvPreviewCell  = 60 // longest cell shown in a preview, in characters
	csvDefaultLimit = 20
)

type csvTable struct {
	header  []string
	rows    [][]string // each as long as header
	tooLong int        // rows that had more cells than there are columns
	notes   []string   // things the reader of the result must know
}

func (t *csvTable) note(format string, args ...any) {
	if n := fmt.Sprintf(format, args...); !slices.Contains(t.notes, n) {
		t.notes = append(t.notes, n)
	}
}

// -----------------------------------------------------------------------------
// Reading the options
// -----------------------------------------------------------------------------

type csvFilter struct {
	col   int
	op    string
	value string
}

type csvSpec struct {
	preview    bool
	where      []csvFilter
	columns    []int
	aggregates []string
	aggCol     int // -1 if none
	groupBy    []int
	sort       string // "" if none
	descending *bool
	limit      int // 0 if not given
}

var csvOptions = []string{"where", "columns", "aggregate", "aggregate_column", "group_by", "sort", "descending", "limit"}

// csvOps maps what models write for each operator to its name.
var csvOps = map[string]string{
	"=": "=", "==": "=", "eq": "=", "equals": "=",
	"!=": "!=", "<>": "!=", "ne": "!=", "neq": "!=", "not_equals": "!=",
	"<": "<", "lt": "<", "<=": "<=", "lte": "<=", "le": "<=",
	">": ">", "gt": ">", ">=": ">=", "gte": ">=", "ge": ">=",
	"contains": "contains",
	"empty":    "empty", "is_empty": "empty",
	"not_empty": "not_empty", "is_not_empty": "not_empty",
}

var csvAggregates = map[string]string{
	"count": "count", "sum": "sum", "avg": "avg", "average": "avg", "mean": "avg", "min": "min", "max": "max",
}

func (t *csvTable) parseQuery(options map[string]any) (*csvSpec, error) {
	given := map[string]any{}
	for name, v := range options {
		if name == "path" {
			continue
		}
		if !slices.Contains(csvOptions, name) {
			// Ignoring it would answer a different question than was asked.
			return nil, fmt.Errorf("unknown argument %q; the arguments are path, %s", name, strings.Join(csvOptions, ", "))
		}
		v, err := fromJSONText(name, v)
		if err != nil {
			return nil, err
		}
		// Models fill in arguments they do not need with empty values.
		switch val := v.(type) {
		case nil:
			continue
		case string:
			if strings.TrimSpace(val) == "" {
				continue
			}
		case []any:
			if len(val) == 0 {
				continue
			}
		case map[string]any:
			if len(val) == 0 {
				continue
			}
		}
		given[name] = v
	}

	q := &csvSpec{aggCol: -1, preview: len(given) == 0}
	var err error
	if q.where, err = t.parseWhere(given["where"]); err != nil {
		return nil, err
	}
	if q.columns, err = t.columnList("columns", given["columns"]); err != nil {
		return nil, err
	}
	if q.groupBy, err = t.columnList("group_by", given["group_by"]); err != nil {
		return nil, err
	}

	if v, ok := given["aggregate"]; ok {
		names, err := nameList("aggregate", v)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			agg, ok := csvAggregates[strings.ToLower(strings.TrimSpace(name))]
			if !ok {
				return nil, fmt.Errorf("unknown aggregate %q; use count, sum, avg, min or max, and name the column in aggregate_column", name)
			}
			if !slices.Contains(q.aggregates, agg) {
				q.aggregates = append(q.aggregates, agg)
			}
		}
	}
	if v, ok := given["aggregate_column"]; ok {
		name, isText := v.(string)
		if !isText {
			return nil, fmt.Errorf("aggregate_column must be the name of one column")
		}
		if q.aggCol, err = t.column(name); err != nil {
			return nil, err
		}
		if len(q.aggregates) == 0 {
			return nil, fmt.Errorf("aggregate_column needs aggregate: count, sum, avg, min or max")
		}
	}
	if len(q.groupBy) > 0 && len(q.aggregates) == 0 {
		q.aggregates = []string{"count"}
	}
	if q.aggCol < 0 {
		for _, agg := range q.aggregates {
			if agg != "count" {
				return nil, fmt.Errorf("aggregate %s needs aggregate_column; the columns are %s", agg, t.names())
			}
		}
	}
	if len(q.aggregates) > 0 {
		for _, c := range q.columns {
			if c != q.aggCol && !slices.Contains(q.groupBy, c) {
				return nil, fmt.Errorf("columns lists rows and aggregate summarises them, so use one or the other; to see which row has the highest value, leave out aggregate and use sort, descending and limit 1")
			}
		}
	}

	if v, ok := given["sort"]; ok {
		name, isText := v.(string)
		if !isText {
			return nil, fmt.Errorf("sort must be the name of one column")
		}
		q.sort = strings.TrimSpace(name)
	}
	if v, ok := given["descending"]; ok {
		b, err := strconv.ParseBool(strings.ToLower(csvCell(v)))
		if err != nil {
			return nil, fmt.Errorf("descending must be true or false, not %q", csvCell(v))
		}
		q.descending = &b
		if b && q.sort == "" && len(q.aggregates) == 0 {
			return nil, fmt.Errorf("descending needs sort, the column to sort by")
		}
	}
	if v, ok := given["limit"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(csvCell(v)))
		if err != nil || n < 1 {
			return nil, fmt.Errorf("limit must be a whole number of 1 or more, not %q", csvCell(v))
		}
		q.limit = n
	}
	return q, nil
}

func (t *csvTable) parseWhere(v any) ([]csvFilter, error) {
	const shape = `each filter looks like {"column": "age", "op": ">=", "value": 18}`
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		list = []any{v} // a single filter that was not put in a list
	}
	var filters []csvFilter
	for _, item := range list {
		item, err := fromJSONText("where", item)
		if err != nil {
			return nil, err
		}
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("where must be a list of filters; %s", shape)
		}
		for key := range m {
			if key != "column" && key != "op" && key != "operator" && key != "value" {
				return nil, fmt.Errorf("unknown key %q in a filter; %s", key, shape)
			}
		}
		name, ok := m["column"].(string)
		if !ok {
			return nil, fmt.Errorf("a filter has no column; %s", shape)
		}
		var f csvFilter
		if f.col, err = t.column(name); err != nil {
			return nil, err
		}
		rawOp, ok := m["op"]
		if !ok {
			rawOp = m["operator"]
		}
		written := csvCell(rawOp)
		f.op, ok = csvOps[strings.ReplaceAll(strings.ToLower(strings.TrimSpace(written)), " ", "_")]
		if !ok {
			return nil, fmt.Errorf("unknown op %q in the filter on %s; use one of = != < <= > >= contains empty not_empty", written, name)
		}
		if f.op != "empty" && f.op != "not_empty" {
			value, present := m["value"]
			if !present || value == nil {
				return nil, fmt.Errorf("the filter on %s has no value; to look for blank cells use op empty or not_empty", name)
			}
			switch value.(type) {
			case []any, map[string]any:
				return nil, fmt.Errorf("the filter on %s must have a single value, not a list or an object", name)
			}
			f.value = csvCell(value)
			if f.op != "=" && f.op != "!=" && strings.TrimSpace(f.value) == "" {
				return nil, fmt.Errorf("the filter on %s compares with a blank value; to look for blank cells use op empty or not_empty", name)
			}
		}
		filters = append(filters, f)
	}
	return filters, nil
}

// fromJSONText undoes a habit of some models, which send a list or an object
// as JSON text instead of the real thing.
func fromJSONText(name string, v any) (any, error) {
	text, ok := v.(string)
	if !ok {
		return v, nil
	}
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "[") && !strings.HasPrefix(text, "{") {
		return v, nil
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %v", name, err)
	}
	return normalize(out), nil
}

// nameList reads a list of names, or a single one.
func nameList(option string, v any) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	var names []string
	for _, item := range list {
		name, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s must be a list of names, such as [\"a\", \"b\"]", option)
		}
		names = append(names, name)
	}
	return names, nil
}

func (t *csvTable) columnList(option string, v any) ([]int, error) {
	if v == nil {
		return nil, nil
	}
	if text, ok := v.(string); ok {
		if _, err := t.column(text); err != nil && strings.Contains(text, ",") {
			var parts []any
			for _, part := range strings.Split(text, ",") {
				parts = append(parts, part)
			}
			v = parts
		}
	}
	names, err := nameList(option, v)
	if err != nil {
		return nil, err
	}
	var cols []int
	for _, name := range names {
		c, err := t.column(name)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(cols, c) {
			cols = append(cols, c)
		}
	}
	return cols, nil
}

// column finds a column by name. Case and outer spaces may differ, as long as
// only one column fits.
func (t *csvTable) column(name string) (int, error) {
	if i := slices.Index(t.header, name); i >= 0 {
		return i, nil
	}
	found, matches := -1, 0
	for i, h := range t.header {
		if strings.EqualFold(h, strings.TrimSpace(name)) {
			found = i
			matches++
		}
	}
	if matches != 1 {
		return -1, fmt.Errorf("no column named %q; the columns are %s", name, t.names())
	}
	return found, nil
}

func (t *csvTable) names() string { return strings.Join(t.header, ", ") }

// -----------------------------------------------------------------------------
// Cells
// -----------------------------------------------------------------------------

type cellKind int

const (
	kindNumber cellKind = iota
	kindDate
	kindText
	kindBlank
)

func (k cellKind) String() string {
	return [...]string{"a number", "a date", "text", "blank"}[k]
}

// csvValue is a cell and what it looks like.
type csvValue struct {
	kind  cellKind
	text  string
	num   *big.Rat  // exact, so that long whole numbers differ and sums of cents add up
	date  time.Time // for a date without a zone, as if it were UTC
	zoned bool
}

var (
	csvNumberRE = regexp.MustCompile(`^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?$`)
	// csvOtherDateRE matches dates such as 11/13/2026, whose order as text is
	// not their order in time.
	csvOtherDateRE = regexp.MustCompile(`^[0-9]{1,2}[/-][0-9]{1,2}[/-][0-9]{4}\b`)
)

var csvZonedLayouts = []string{time.RFC3339, "2006-01-02 15:04:05Z07:00", "2006-01-02T15:04Z07:00", "2006-01-02 15:04Z07:00"}
var csvLocalLayouts = []string{"2006-01-02", "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"}

func parseCell(text string) csvValue {
	v := csvValue{kind: kindText, text: text}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		v.kind = kindBlank
		return v
	}
	if csvNumberRE.MatchString(trimmed) {
		// ParseFloat turns away numbers too large to work with, and shows up
		// ones so small that they are nothing.
		f, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return v
		}
		v.kind, v.num = kindNumber, new(big.Rat)
		if f != 0 {
			v.num.SetString(trimmed)
		}
		return v
	}
	if len(trimmed) < 10 || trimmed[4] != '-' {
		return v
	}
	for _, layout := range csvLocalLayouts {
		if d, err := time.Parse(layout, trimmed); err == nil {
			v.kind, v.date = kindDate, d
			return v
		}
	}
	for _, layout := range csvZonedLayouts {
		if d, err := time.Parse(layout, trimmed); err == nil {
			v.kind, v.date, v.zoned = kindDate, d, true
			return v
		}
	}
	return v
}

// wallClock is the date and time as written, whatever its zone.
func (v csvValue) wallClock() time.Time {
	d := v.date
	return time.Date(d.Year(), d.Month(), d.Day(), d.Hour(), d.Minute(), d.Second(), d.Nanosecond(), time.UTC)
}

// compareCells orders two cells by the rules given at csvQuery.
func compareCells(a, b csvValue) int {
	if a.kind == b.kind {
		switch a.kind {
		case kindNumber:
			return a.num.Cmp(b.num)
		case kindDate:
			if a.zoned && b.zoned {
				return a.date.Compare(b.date)
			}
			return a.wallClock().Compare(b.wallClock())
		}
	}
	return strings.Compare(a.text, b.text)
}

// orderable gives an error for a date that would be put in the wrong order.
func orderable(column string, v csvValue) error {
	if v.kind == kindText && csvOtherDateRE.MatchString(strings.TrimSpace(v.text)) {
		return fmt.Errorf("%s: %q cannot be put in order, because only dates like 2026-11-30 can; write a plugin that converts the dates", column, v.text)
	}
	return nil
}

// cellOrder returns the ascending order for a column's cells, one kind after
// another. It is one rule for the whole column, zones included, as going by
// each pair of cells alone could contradict itself.
func cellOrder(values []csvValue) func(a, b csvValue) int {
	allZoned := true
	for _, v := range values {
		allZoned = allZoned && (v.kind != kindDate || v.zoned)
	}
	return func(a, b csvValue) int {
		if a.kind != b.kind {
			return int(a.kind) - int(b.kind)
		}
		if a.kind == kindBlank {
			return 0
		}
		a.zoned, b.zoned = allZoned, allZoned
		return compareCells(a, b)
	}
}

// sortCells returns the positions of values in sorted order. Numbers come
// before dates and dates before text, with blanks last, and that stays so when
// descending: otherwise a few blank or "n/a" cells would be the "highest".
func sortCells(values []csvValue, descending bool) []int {
	compare := cellOrder(values)
	order := make([]int, len(values))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := values[order[i]], values[order[j]]
		c := compare(a, b)
		if descending && a.kind == b.kind {
			return c > 0
		}
		return c < 0
	})
	return order
}

// describeOrder says how values were sorted and compared, so that the reader
// need not check, for example, that 1178 was put above 999.
func describeOrder(name string, values []csvValue, descending bool) string {
	var has [kindBlank + 1]bool
	for _, v := range values {
		has[v.kind] = true
	}
	var kinds, ways []string
	add := func(kind cellKind, as, up, down string) {
		if !has[kind] {
			return
		}
		kinds = append(kinds, as)
		if descending {
			up = down
		}
		ways = append(ways, up)
	}
	add(kindNumber, "numbers", "smallest first", "largest first")
	add(kindDate, "dates", "earliest first", "latest first")
	add(kindText, "text", "A to Z", "Z to A")

	out := "sorted by " + name
	switch len(kinds) {
	case 0:
		return out + ", which is all blank"
	case 1:
		out += " as " + kinds[0] + ", " + ways[0]
	default:
		out += ", which mixes kinds: "
		for i := range kinds {
			if i > 0 {
				out += ", then "
			}
			out += kinds[i] + " (" + ways[i] + ")"
		}
	}
	if has[kindBlank] {
		out += ", blanks last"
	}
	return out
}

// tiesAfter counts the values that were cut off although they are equal to the
// last one shown.
func tiesAfter(values []csvValue, order []int, shown int) int {
	if shown == 0 {
		return 0
	}
	compare := cellOrder(values)
	n := 0
	for _, i := range order[shown:] {
		if compare(values[order[shown-1]], values[i]) != 0 {
			break
		}
		n++
	}
	return n
}

// tieNote is the sentence about ties at the cutoff, or "" if there are none.
func tieNote(n int, thing, name string) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" %s the same %s as the last one shown.", plural(n, "more "+thing+" has", "more "+thing+"s have"), name)
}

// -----------------------------------------------------------------------------
// Running the query
// -----------------------------------------------------------------------------

func (t *csvTable) run(q *csvSpec) (string, error) {
	if t.tooLong > 0 {
		t.note("%s more cells than there are columns; the extra cells were ignored, and a stray comma may have shifted the others.", plural(t.tooLong, "row has", "rows have"))
	}
	if q.preview {
		return t.preview()
	}
	rows, err := t.filter(q.where)
	if err != nil {
		return "", err
	}
	switch {
	case len(q.groupBy) > 0:
		return t.groups(q, rows)
	case len(q.aggregates) > 0:
		return t.summary(q, rows)
	}
	return t.list(q, rows)
}

func (t *csvTable) preview() (string, error) {
	shown := t.rows[:min(csvPreviewRows, len(t.rows))]
	cut := false
	out := make([][]string, len(shown))
	for i, row := range shown {
		for _, cell := range row {
			if r := []rune(cell); len(r) > csvPreviewCell {
				cell = string(r[:csvPreviewCell]) + "..."
				cut = true
			}
			out[i] = append(out[i], cell)
		}
	}
	if cut {
		t.note("Long cells are cut short here.")
	}
	first := fmt.Sprintf("%s, %s.", plural(len(t.rows), "row", "rows"), plural(len(t.header), "column", "columns"))
	if len(shown) < len(t.rows) {
		first += fmt.Sprintf(" Only the first %d rows are shown:", len(shown))
	}
	return t.result(first, t.header, out)
}

// filter returns the rows that every filter matches.
func (t *csvTable) filter(where []csvFilter) ([][]string, error) {
	rows := t.rows
	for _, f := range where {
		name := t.header[f.col]
		want := parseCell(f.value)
		ordering := strings.ContainsAny(f.op, "<>")
		if ordering {
			if want.kind == kindText && csvOtherDateRE.MatchString(strings.TrimSpace(want.text)) {
				return nil, fmt.Errorf("write the date %q as year-month-day, like 2026-11-30", f.value)
			}
		}

		var kept [][]string
		blanks, odd, oddExample := 0, 0, ""
		for _, row := range rows {
			ok := false
			switch f.op {
			case "contains":
				ok = strings.Contains(row[f.col], f.value)
			case "empty":
				ok = strings.TrimSpace(row[f.col]) == ""
			case "not_empty":
				ok = strings.TrimSpace(row[f.col]) != ""
			default:
				cell := parseCell(row[f.col])
				if ordering {
					if cell.kind == kindBlank {
						blanks++
						continue
					}
					if err := orderable(name, cell); err != nil {
						return nil, err
					}
					// A year against dates works as text: "2026" is before
					// everything in 2026.
					yearOnly := want.kind == kindNumber && cell.kind == kindDate
					if want.kind != kindText && cell.kind != want.kind && !yearOnly {
						odd++
						oddExample = cell.text
					}
				}
				c := compareCells(cell, want)
				switch f.op {
				case "=":
					ok = c == 0
				case "!=":
					ok = c != 0
				case "<":
					ok = c < 0
				case "<=":
					ok = c <= 0
				case ">":
					ok = c > 0
				case ">=":
					ok = c >= 0
				}
			}
			if ok {
				kept = append(kept, row)
			}
		}
		if blanks > 0 {
			t.note("%s blank %s and cannot match %s.", plural(blanks, "row has a", "rows have a"), name, f.op)
		}
		if odd > 0 {
			t.note("Careful: %s in %s not %s (such as %q) and compared as text, so the result may be wrong. Exclude them with another filter placed before this one.",
				plural(odd, "cell", "cells"), name, want.kind, clip(oddExample))
		}
		if len(kept) == 0 && len(rows) > 0 && (f.op == "=" || f.op == "contains") {
			// Most often a value in the wrong case or form.
			t.note("None of the %d rows checked had %s %s %q. The values there include %s.", len(rows), name, f.op, f.value, t.examples(rows, f.col))
		}
		rows = kept
	}
	return rows, nil
}

// examples lists a few different values of a column.
func (t *csvTable) examples(rows [][]string, col int) string {
	const most = 8
	var values []string
	for _, row := range rows {
		v := strconv.Quote(clip(row[col]))
		if slices.Contains(values, v) {
			continue
		}
		if len(values) == most {
			break
		}
		values = append(values, v)
	}
	return strings.Join(values, ", ")
}

func (t *csvTable) list(q *csvSpec, rows [][]string) (string, error) {
	shown, partly := q.cutOff(len(rows), "rows")
	first := t.matched(rows)
	cols := q.columns
	if q.sort != "" {
		col, descending, err := t.sortColumn(q)
		if err != nil {
			return "", err
		}
		name := t.header[col]
		values := make([]csvValue, len(rows))
		for i, row := range rows {
			values[i] = parseCell(row[col])
			if err := orderable(name, values[i]); err != nil {
				return "", err
			}
		}
		order := sortCells(values, descending)
		sorted := make([][]string, len(rows))
		for i, from := range order {
			sorted[i] = rows[from]
		}
		rows = sorted
		if len(rows) > 1 {
			first = strings.TrimSuffix(first, ".") + ", " + describeOrder(name, values, descending) + "."
		}
		partly += tieNote(tiesAfter(values, order, shown), "row", name)
		if len(cols) > 0 && !slices.Contains(cols, col) {
			// Without the values it was sorted by, a list invites doubt.
			cols = append(slices.Clone(cols), col)
		}
	}

	first += partly
	rows = rows[:shown]
	if len(rows) == 0 {
		return t.result(first, nil, nil)
	}
	if len(cols) == 0 {
		return t.result(first, t.header, rows)
	}
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = t.header[c]
	}
	out := make([][]string, len(rows))
	for i, row := range rows {
		for _, c := range cols {
			out[i] = append(out[i], row[c])
		}
	}
	return t.result(first, names, out)
}

// cutOff applies the limit to a list of n things. It returns how many to show
// and, if that is not all of them, a sentence that says so. A limit the model
// chose is stated without a suggestion to raise it, which would invite a
// second call that is not needed.
func (q *csvSpec) cutOff(n int, things string) (shown int, partly string) {
	switch {
	case q.limit > 0 && n > q.limit:
		return q.limit, fmt.Sprintf(" Showing only the first %d of these %d %s, as limit is %d.", q.limit, n, things, q.limit)
	case q.limit == 0 && n > csvDefaultLimit:
		return csvDefaultLimit, fmt.Sprintf(" PARTIAL LIST: only the first %d of these %d %s are shown. Set limit to see more.", csvDefaultLimit, n, things)
	}
	return n, ""
}

// sortColumn reads sort for a list of rows. "age desc" is understood too.
func (t *csvTable) sortColumn(q *csvSpec) (col int, descending bool, err error) {
	name, descending := splitDirection(q)
	if col, err = t.column(q.sort); err != nil {
		col, err = t.column(name)
	}
	return col, descending, err
}

// splitDirection takes a direction off the end of sort, for models that write
// it as in SQL. An explicit descending wins.
func splitDirection(q *csvSpec) (name string, descending bool) {
	name = q.sort
	if fields := strings.Fields(name); len(fields) > 1 {
		last := fields[len(fields)-1]
		if strings.EqualFold(last, "desc") || strings.EqualFold(last, "asc") {
			name = strings.TrimSpace(strings.TrimSuffix(name, last))
			descending = strings.EqualFold(last, "desc")
		}
	}
	if q.descending != nil {
		descending = *q.descending
	}
	return name, descending
}

func (t *csvTable) summary(q *csvSpec, rows [][]string) (string, error) {
	if q.sort != "" || q.limit > 0 {
		t.note("sort and limit do not apply here: the aggregate covers every matching row.")
	}
	first := t.matched(rows)
	if len(q.aggregates) == 1 && q.aggregates[0] == "count" && q.aggCol < 0 {
		return t.result(first, nil, nil)
	}
	results, skipped, err := t.aggregate(q, rows)
	if err != nil {
		return "", err
	}
	t.noteSkipped(q, skipped)
	for i, agg := range q.aggregates {
		value := results[i].text
		if results[i].kind == kindBlank {
			value = "none, as there are no values"
		}
		first += fmt.Sprintf("\n%s = %s", t.label(q, agg), value)
	}
	return t.result(first, nil, nil)
}

func (t *csvTable) groups(q *csvSpec, rows [][]string) (string, error) {
	type group struct {
		key  []string
		rows [][]string
	}
	var groups []*group
	byKey := map[string]*group{}
	for _, row := range rows {
		key := make([]string, len(q.groupBy))
		id := ""
		for i, c := range q.groupBy {
			key[i] = row[c]
			id += strconv.Itoa(len(row[c])) + ":" + row[c]
		}
		g := byKey[id]
		if g == nil {
			g = &group{key: key}
			byKey[id] = g
			groups = append(groups, g)
		}
		g.rows = append(g.rows, row)
	}

	var names []string
	for _, c := range q.groupBy {
		names = append(names, t.header[c])
	}
	for _, agg := range q.aggregates {
		names = append(names, t.label(q, agg))
	}

	// Which column of the result to sort by.
	by, descending := len(q.groupBy), true
	if q.descending != nil {
		descending = *q.descending
	}
	if q.sort != "" {
		var name string
		name, descending = splitDirection(q)
		if by = t.groupSortColumn(q, names, name); by < 0 {
			return "", fmt.Errorf("cannot sort groups by %q; use one of %s", q.sort, strings.Join(names, ", "))
		}
	}

	table := make([][]csvValue, len(groups))
	skipped := 0
	for i, g := range groups {
		for _, k := range g.key {
			table[i] = append(table[i], parseCell(k))
		}
		results, n, err := t.aggregate(q, g.rows)
		if err != nil {
			return "", err
		}
		skipped += n
		table[i] = append(table[i], results...)
	}
	t.noteSkipped(q, skipped)

	keys := make([]csvValue, len(table))
	for i, row := range table {
		keys[i] = row[by]
		if by < len(q.groupBy) && q.sort != "" {
			if err := orderable(names[by], keys[i]); err != nil {
				return "", err
			}
		}
	}

	order := sortCells(keys, descending)
	first := t.matched(rows) + " They form " + plural(len(groups), "group", "groups")
	if len(groups) > 1 {
		first += ", " + describeOrder(names[by], keys, descending)
	}
	shown, partly := q.cutOff(len(order), "groups")
	first += "." + partly + tieNote(tiesAfter(keys, order, shown), "group", names[by])
	order = order[:shown]
	if len(order) == 0 {
		return t.result(t.matched(rows), nil, nil)
	}
	out := make([][]string, len(order))
	for i, from := range order {
		for _, v := range table[from] {
			out[i] = append(out[i], v.text)
		}
	}
	return t.result(first, names, out)
}

// groupSortColumn finds the column of a grouped result that sort means: a
// group column, an aggregate as labelled or by its bare name, or the
// aggregated column if that leaves no doubt. It returns -1 if there is none.
func (t *csvTable) groupSortColumn(q *csvSpec, names []string, sort string) int {
	for i, name := range names {
		if strings.EqualFold(name, sort) {
			return i
		}
	}
	if i := slices.Index(q.aggregates, csvAggregates[strings.ToLower(sort)]); i >= 0 {
		return len(q.groupBy) + i
	}
	if q.aggCol >= 0 && len(q.aggregates) == 1 && strings.EqualFold(t.header[q.aggCol], sort) {
		return len(q.groupBy)
	}
	return -1
}

func (t *csvTable) label(q *csvSpec, agg string) string {
	if agg == "count" {
		return "count" // of rows, whatever the column
	}
	return agg + "(" + t.header[q.aggCol] + ")"
}

func (t *csvTable) noteSkipped(q *csvSpec, skipped int) {
	if skipped == 0 {
		return
	}
	name := t.header[q.aggCol]
	if !slices.Equal(q.aggregates, []string{"count"}) {
		t.note("%s skipped.", plural(skipped, "blank "+name+" cell was", "blank "+name+" cells were"))
	}
	if slices.Contains(q.aggregates, "count") {
		t.note("count is of rows, including %d with a blank %s.", skipped, name)
	}
}

// aggregate works out every aggregate of q over rows, leaving out blank cells
// and returning how many there were. A result is blank if there was nothing to
// work with, rather than a 0 that looks like an answer.
func (t *csvTable) aggregate(q *csvSpec, rows [][]string) (results []csvValue, skipped int, err error) {
	var values []csvValue
	if q.aggCol >= 0 {
		for _, row := range rows {
			if v := parseCell(row[q.aggCol]); v.kind == kindBlank {
				skipped++
			} else {
				values = append(values, v)
			}
		}
	}

	for _, agg := range q.aggregates {
		switch {
		case agg == "count":
			results = append(results, parseCell(strconv.Itoa(len(rows))))
			continue
		case len(values) == 0:
			results = append(results, csvValue{kind: kindBlank})
			continue
		}
		name := t.header[q.aggCol]

		switch agg {
		case "sum", "avg":
			total := new(big.Rat)
			bad, example := 0, ""
			for _, v := range values {
				if v.kind != kindNumber {
					if bad++; bad == 1 {
						example = v.text
					}
					continue
				}
				total.Add(total, v.num)
			}
			if bad > 0 {
				return nil, 0, fmt.Errorf("cannot %s %s: %s not a number, such as %q; exclude them with a filter if they should not count, or write a plugin that converts them",
					agg, name, plural(bad, "cell is", "cells are"), clip(example))
			}
			if agg == "avg" {
				total.Quo(total, big.NewRat(int64(len(values)), 1))
			}
			results = append(results, csvValue{kind: kindNumber, num: total, text: formatRat(total)})

		case "min", "max":
			for _, v := range values {
				if v.kind != values[0].kind {
					return nil, 0, fmt.Errorf("cannot take the %s of %s: it mixes kinds of values, such as %q and %q; exclude one kind with a filter",
						agg, name, clip(values[0].text), clip(v.text))
				}
				if err := orderable(name, v); err != nil {
					return nil, 0, err
				}
			}
			results = append(results, values[sortCells(values, agg == "max")[0]])
		}
	}
	return results, skipped, nil
}

// formatRat writes a number without an exponent: whole numbers in full, others
// to 6 decimal places, or to 6 significant digits if smaller than 1.
func formatRat(r *big.Rat) string {
	if r.IsInt() {
		return r.Num().String()
	}
	if r.Num().CmpAbs(r.Denom()) < 0 {
		f, _ := r.Float64()
		f, _ = strconv.ParseFloat(strconv.FormatFloat(f, 'g', 6, 64), 64)
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return strings.TrimRight(strings.TrimRight(r.FloatString(6), "0"), ".")
}

func (t *csvTable) matched(rows [][]string) string {
	return fmt.Sprintf("%d of %s matched.", len(rows), plural(len(t.rows), "row", "rows"))
}

// result puts the pieces of an answer together. What could mislead goes before
// the data, where it is read first and cannot be cut off.
func (t *csvTable) result(first string, columns []string, rows [][]string) (string, error) {
	out := strings.Join(append([]string{first}, t.notes...), "\n")
	if columns == nil {
		return out, nil
	}
	names := make([]any, len(columns))
	for i, c := range columns {
		names[i] = c
	}
	records := make([]any, len(rows))
	for i, row := range rows {
		record := make([]any, len(row))
		for j, cell := range row {
			record[j] = cell
		}
		records[i] = record
	}
	table, err := csvStringify(records, names)
	if err != nil {
		return "", err
	}
	return out + "\n" + strings.TrimSuffix(table.(string), "\n"), nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// clip shortens a cell quoted in a message.
func clip(s string) string {
	if r := []rune(s); len(r) > 40 {
		return string(r[:40]) + "..."
	}
	return s
}
