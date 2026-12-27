package plugin

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/svgpng"
	mermaid "github.com/zkrebbekx/go-mermaid"
)

// registerDataLib adds igor's own data-format helpers to an interpreter.
// These take text and return values; they touch neither files nor network,
// so they need no sandboxing. Format helpers live here rather than in
// Mechanical Basic because they serve the work igor does, not the language.
//
// ctx is asked for the context of the tool call in progress, so the slower
// conversions stop when the call is cancelled or times out.
func registerDataLib(r sandbox.Registrar, ctx func() context.Context) {
	registerDates(r)
	r.RegisterFunc("csv_parse", csvParse)
	r.RegisterFunc("csv_stringify", csvStringify)
	r.RegisterFunc("csv_query", csvQuery)
	r.RegisterFunc("mermaid_to_svg", func(args ...any) (any, error) {
		return mermaidToSVG(ctx(), args...)
	})
	r.RegisterFunc("svg_to_png", func(args ...any) (any, error) {
		return svgToPNG(ctx(), args...)
	})
}

// csvParse implements csv_parse(text [, delimiter]).
//
// It returns an array with one map per data row, keyed by the names in the
// header row: csv_parse(text)[0]["email"]. Looking columns up by name avoids
// counting positions, and quoted fields containing commas or line breaks are
// handled, which splitting on "," gets wrong.
//
// Every value is a string; use val() to turn one into a number. A row shorter
// than the header gets "" for its missing columns, so every row has every key.
func csvParse(args ...any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("csv_parse expects 1 or 2 arguments, got %d", len(args))
	}
	text, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("csv_parse expects the CSV text as a string, got %T", args[0])
	}

	comma := ','
	if len(args) == 2 {
		delim, ok := args[1].(string)
		if !ok || len([]rune(delim)) != 1 {
			return nil, fmt.Errorf("csv_parse expects the delimiter as a single character")
		}
		comma = []rune(delim)[0]
	}
	header, records, err := readCSV(text, comma)
	if err != nil {
		return nil, fmt.Errorf("csv_parse: %v", err)
	}

	rows := make([]any, 0, len(records))
	for _, record := range records {
		row := make(map[string]any, len(header))
		for i, name := range header {
			if i < len(record) {
				row[name] = record[i]
			} else {
				row[name] = ""
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// readCSV splits CSV text into its column names and its data rows, leaving out
// blank lines. A row has as many cells as the file gives it, which may be more
// or fewer than there are columns. The header is nil if the text is empty.
func readCSV(text string, comma rune) (header []string, rows [][]string, err error) {
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "\uFEFF")))
	reader.FieldsPerRecord = -1 // rows may differ in length
	reader.LazyQuotes = true
	reader.Comma = comma
	records, err := reader.ReadAll()
	if err != nil || len(records) == 0 {
		return nil, nil, err
	}

	header = make([]string, len(records[0]))
	seen := map[string]bool{}
	for i, name := range records[0] {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			// Keep every column reachable even if the header is blank or repeated.
			name = fmt.Sprintf("column_%d", i+1)
		}
		seen[name] = true
		header[i] = name
	}
	for _, record := range records[1:] {
		if len(record) == 1 && strings.TrimSpace(record[0]) == "" {
			continue // blank line
		}
		rows = append(rows, record)
	}
	return header, rows, nil
}

// csvStringify implements csv_stringify(rows [, columns]), the reverse of
// csv_parse. Rows are either all maps, or all arrays of cell values.
//
// Maps do not remember the order of their keys, so columns gives the order,
// and also which keys to include. Without it every key found in any row is
// written, in alphabetical order. For array rows, columns is the header row;
// without it there is none.
func csvStringify(args ...any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("csv_stringify expects 1 or 2 arguments, got %d", len(args))
	}
	rows, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("csv_stringify expects an array of rows, got %T", args[0])
	}
	var columns []string
	if len(args) == 2 && args[1] != nil {
		list, ok := args[1].([]any)
		if !ok {
			return nil, fmt.Errorf("csv_stringify expects the columns as an array of names, got %T", args[1])
		}
		for _, c := range list {
			name, ok := c.(string)
			if !ok {
				return nil, fmt.Errorf("csv_stringify expects column names to be strings, got %T", c)
			}
			columns = append(columns, name)
		}
	}

	maps := 0
	keys := map[string]bool{}
	for i, row := range rows {
		switch r := row.(type) {
		case map[string]any:
			maps++
			for k := range r {
				keys[k] = true
			}
		case []any:
		default:
			return nil, fmt.Errorf("csv_stringify: row %d must be a map or an array, got %T", i, row)
		}
	}
	if maps != 0 && maps != len(rows) {
		return nil, fmt.Errorf("csv_stringify: rows must be all maps or all arrays, not a mixture")
	}
	if maps > 0 {
		if len(columns) == 0 {
			for k := range keys {
				columns = append(columns, k)
			}
			sort.Strings(columns)
		}
		for _, c := range columns {
			if !keys[c] {
				// Most likely a misspelling, which would give an empty column.
				return nil, fmt.Errorf("csv_stringify: no row has a column named %q", c)
			}
		}
	}

	var out strings.Builder
	w := csv.NewWriter(&out)
	write := func(record []string) error {
		if len(record) == 1 && record[0] == "" {
			// A lone empty cell would be a blank line, which readers skip.
			w.Flush()
			out.WriteString("\"\"\n")
			return nil
		}
		return w.Write(record)
	}
	if len(columns) > 0 {
		if err := write(columns); err != nil {
			return nil, fmt.Errorf("csv_stringify: %v", err)
		}
	}
	for _, row := range rows {
		var record []string
		switch r := row.(type) {
		case map[string]any:
			for _, c := range columns {
				record = append(record, csvCell(r[c]))
			}
		case []any:
			for _, v := range r {
				record = append(record, csvCell(v))
			}
		}
		if err := write(record); err != nil {
			return nil, fmt.Errorf("csv_stringify: %v", err)
		}
	}
	w.Flush()
	return out.String(), w.Error()
}

// csvCell renders one value. Nested arrays and maps are written as JSON.
func csvCell(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case float64:
		if !math.IsInf(val, 0) && !math.IsNaN(val) {
			return strconv.FormatFloat(val, 'f', -1, 64) // never 1.5e+06
		}
	case map[string]any, []any:
		if out, err := json.Marshal(val); err == nil {
			return string(out)
		}
	}
	return fmt.Sprint(v)
}

// mermaidToSVG implements mermaid_to_svg(text [, theme]) and returns the SVG.
func mermaidToSVG(ctx context.Context, args ...any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("mermaid_to_svg expects 1 or 2 arguments, got %d", len(args))
	}
	text, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("mermaid_to_svg expects the diagram as a string, got %T", args[0])
	}
	theme := mermaid.Default
	if len(args) == 2 {
		name, _ := args[1].(string)
		known := false
		for _, t := range mermaid.Themes() {
			known = known || t == name
		}
		if !known {
			return nil, fmt.Errorf("mermaid_to_svg: unknown theme %v; use one of %s", args[1], strings.Join(mermaid.Themes(), ", "))
		}
		theme = mermaid.Theme(name)
	}

	// The renderer cannot be interrupted, so on a timeout it is left to finish
	// in the background rather than holding up the call.
	type result struct {
		svg []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		svg, err := mermaid.Render(stripFence(text), mermaid.WithTheme(theme))
		done <- result{svg, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, r.err
		}
		return string(r.svg), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// stripFence removes the Markdown code fence models tend to put around a
// diagram.
func stripFence(text string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "```") {
		return text
	}
	_, body, _ := strings.Cut(text, "\n")
	return strings.TrimSuffix(strings.TrimSpace(body), "```")
}

// svgToPNG implements svg_to_png(svg [, scale]). It returns a map:
// "data" is the PNG file's contents, ready for file_write; "width" and
// "height" are in pixels; "skipped" lists parts of the SVG that could not be
// drawn.
func svgToPNG(ctx context.Context, args ...any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("svg_to_png expects 1 or 2 arguments, got %d", len(args))
	}
	text, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("svg_to_png expects the SVG text as a string, got %T", args[0])
	}
	scale := 1.0
	if len(args) == 2 {
		switch n := args[1].(type) {
		case int:
			scale = float64(n)
		case float64:
			scale = n
		default:
			return nil, fmt.Errorf("svg_to_png expects the scale as a number, got %T", args[1])
		}
	}

	img, err := svgpng.Convert(ctx, text, scale)
	if err != nil {
		return nil, err
	}
	skipped := make([]any, len(img.Skipped))
	for i, s := range img.Skipped {
		skipped[i] = s
	}
	return map[string]any{"data": string(img.PNG), "width": img.Width, "height": img.Height, "skipped": skipped}, nil
}
