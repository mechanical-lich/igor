package plugin

import (
	"context"
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

// builtins returns a function that calls a built-in tool, and its workspace.
func builtins(t *testing.T) (call func(name string, args map[string]any) (string, error), dir string) {
	t.Helper()
	cfg := config.Default()
	cfg.Workspace = t.TempDir()
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	reg, err := NewRegistry(sb, cfg.Limits)
	if err != nil {
		t.Fatal(err)
	}
	return func(name string, args map[string]any) (string, error) {
		text, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		return reg.Call(context.Background(), name, string(text))
	}, cfg.Workspace
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMermaidToPNG(t *testing.T) {
	call, dir := builtins(t)

	const diagram = "graph TD\n  A[Start] --> B[(Data)]"
	if _, err := call("mermaid_to_svg", map[string]any{"diagram": "```mermaid\n" + diagram + "\n```", "output": "out/a.svg"}); err != nil {
		t.Fatal(err)
	}
	svg := readFile(t, dir, "out/a.svg")
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "Start") {
		t.Errorf("not the expected SVG: %s", svg)
	}

	// The same diagram from a file gives the same picture.
	if err := os.WriteFile(filepath.Join(dir, "a.mmd"), []byte(diagram), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := call("mermaid_to_svg", map[string]any{"input": "a.mmd", "output": "b.svg"}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, dir, "b.svg") != svg {
		t.Error("input and diagram gave different results")
	}

	out, err := call("svg_to_png", map[string]any{"input": "b.svg", "output": "b.png", "scale": 1.5})
	if err != nil || strings.Contains(out, "warning") {
		t.Fatalf("%q, %v", out, err)
	}
	if _, err := png.Decode(strings.NewReader(readFile(t, dir, "b.png"))); err != nil {
		t.Error(err)
	}
}

func TestMermaidErrors(t *testing.T) {
	call, dir := builtins(t)
	for want, args := range map[string]map[string]any{
		"either diagram or input": {},
		"and not both":            {"diagram": "graph TD", "input": "x"},
		"unknown theme":           {"diagram": "graph TD\nA-->B", "theme": "neon"},
		"unsupported":             {"diagram": "hello there"},
	} {
		args["output"] = "x.svg"
		if _, err := call("mermaid_to_svg", args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x.svg")); err == nil {
		t.Error("a failed conversion left a file behind")
	}
}

func TestSVGToPNGWarnsAboutSkippedParts(t *testing.T) {
	call, dir := builtins(t)
	if err := os.WriteFile(filepath.Join(dir, "a.svg"), []byte(`<svg viewBox="0 0 9 9"><image href="x.png"/></svg>`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := call("svg_to_png", map[string]any{"input": "a.svg", "output": "a.png"})
	if err != nil || !strings.Contains(out, "9x9") || !strings.Contains(out, "<image>") {
		t.Errorf("%q, %v", out, err)
	}
}

func TestExportCSV(t *testing.T) {
	call, dir := builtins(t)
	rows := []any{map[string]any{"name": `Otter, "B"`, "age": 3}, map[string]any{"name": "Al", "x": 1234567.5}}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"rows": rows}, "age,name,x\n3,\"Otter, \"\"B\"\"\",\n,Al,1234567.5\n"},
		{map[string]any{"rows": rows, "columns": []string{"name", "age"}}, "name,age\n\"Otter, \"\"B\"\"\",3\nAl,\n"},
		{map[string]any{"rows": `[{"a": 1}]`, "columns": `["a"]`}, "a\n1\n"},
		{map[string]any{"rows": []any{[]any{1, true}, []any{nil, []any{2}}}, "columns": []string{"p", "q"}}, "p,q\n1,true\n,[2]\n"},
	} {
		tc.args["path"] = "out.csv"
		if _, err := call("export_csv", tc.args); err != nil {
			t.Errorf("%v: %v", tc.args, err)
		} else if got := readFile(t, dir, "out.csv"); got != tc.want {
			t.Errorf("got  %q\nwant %q", got, tc.want)
		}
	}
	for want, args := range map[string]map[string]any{
		`no row has a column named "nmae"`: {"rows": rows, "columns": []string{"nmae"}},
		"must be a map or an array":        {"rows": []any{1}},
		"not a mixture":                    {"rows": []any{[]any{1}, map[string]any{"a": 1}}},
	} {
		args["path"] = "bad.csv"
		if _, err := call("export_csv", args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
}

func TestExportJSON(t *testing.T) {
	call, dir := builtins(t)
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"data": map[string]any{"b": []any{1, 2.5}, "a": "<é>"}, "compact": true}, `{"a":"<é>","b":[1,2.5]}` + "\n"},
		{map[string]any{"data": []any{map[string]any{"a": nil}}}, "[\n  {\n    \"a\": null\n  }\n]\n"},
		{map[string]any{"data": `{"a": 1}`, "compact": true}, `{"a":1}` + "\n"},
	} {
		tc.args["path"] = "out.json"
		if _, err := call("export_json", tc.args); err != nil {
			t.Errorf("%v: %v", tc.args, err)
		} else if got := readFile(t, dir, "out.json"); got != tc.want {
			t.Errorf("got  %q\nwant %q", got, tc.want)
		}
	}
}

func TestSchemaTypes(t *testing.T) {
	tool := &Tool{Params: []Param{{Name: "s", Types: []string{"string"}}, {Name: "d", Types: []string{"array", "object"}}}}
	got, err := json.Marshal(tool.Schema()["properties"])
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"d":{"items":{},"type":["array","object"]},"s":{"type":"string"}}`; string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
