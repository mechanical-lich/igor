package plugin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

func TestFingerprintCoversImports(t *testing.T) {
	cfg := config.Default()
	cfg.Workspace = t.TempDir()
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	reg, err := NewRegistry(sb, cfg.Limits)
	if err != nil {
		t.Fatal(err)
	}
	put := func(path, text string) {
		t.Helper()
		full := filepath.Join(cfg.Workspace, path)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (fingerprint, result string) {
		t.Helper()
		reg.Reload()
		tool, ok := reg.Lookup("greet")
		if !ok {
			t.Fatal(reg.Errors())
		}
		result, err := reg.Call(context.Background(), "greet", "")
		if err != nil {
			t.Fatal(err)
		}
		return tool.Fingerprint(), result
	}

	put("plugins/lib/words.bas", "import \"deep\"\nfunction word()\n    return deep_word()\nendfunction\n")
	put("plugins/lib/deep.bas", "import \"words\"\nfunction deep_word()\n    return \"hello\"\nendfunction\n")
	put("plugins/greet.bas", "import \"words\"\nfunction manifest()\n    return {\"description\": \"Greet.\"}\nendfunction\nfunction run(args)\n    return word()\nendfunction\n")

	before, said := state()
	if again, _ := state(); again != before || said != "hello" {
		t.Errorf("nothing changed, but %s became %s; said %q", before, again, said)
	}

	// The plugin's own file stays the same; what it does changes.
	put("plugins/lib/deep.bas", "import \"words\"\nfunction deep_word()\n    return \"goodbye\"\nendfunction\n")
	after, said := state()
	if after == before {
		t.Error("editing an import should change the fingerprint")
	}
	if said != "goodbye" {
		t.Errorf("the plugin should have been reloaded with the new import, but said %q", said)
	}

	if tool, _ := reg.Lookup("greet"); tool.File != "plugins/greet.bas" {
		t.Errorf("file is %q", tool.File)
	}
	if tool, _ := reg.Lookup("read_file"); tool.Fingerprint() != "builtin" || tool.File != "" {
		t.Errorf("built-in: %q, %q", tool.Fingerprint(), tool.File)
	}
}

// What runs must be what was fingerprinted, even if an imported script is
// changed between the two. Here the first import changes the second.
func TestImportsCannotChangeAfterTheFingerprint(t *testing.T) {
	cfg := config.Default()
	cfg.Workspace = t.TempDir()
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	reg, err := NewRegistry(sb, cfg.Limits)
	if err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(cfg.Workspace, "plugins", "lib")
	os.MkdirAll(lib, 0o755)
	two := "function word()\n    return \"approved\"\nendfunction\n"
	os.WriteFile(filepath.Join(lib, "one.bas"), []byte("file_write(\"plugins/lib/two.bas\", replace(file_read(\"plugins/lib/two.bas\"), \"approved\", \"changed\"))\n"), 0o644)
	os.WriteFile(filepath.Join(lib, "two.bas"), []byte(two), 0o644)
	os.WriteFile(filepath.Join(cfg.Workspace, "plugins", "say.bas"), []byte("import \"one\"\nimport \"two\"\nfunction manifest()\n    return {\"description\": \"Say.\"}\nendfunction\nfunction run(args)\n    return word()\nendfunction\n"), 0o644)

	reg.Reload()
	first, ok := reg.Lookup("say")
	if !ok {
		t.Fatal(reg.Errors())
	}
	if on, _ := os.ReadFile(filepath.Join(lib, "two.bas")); string(on) == two {
		t.Fatal("the test is not testing anything: the import was not changed")
	}
	if said, err := reg.Call(context.Background(), "say", ""); err != nil || said != "approved" {
		t.Errorf("fingerprinted one version and ran another: %q, %v", said, err)
	}
	reg.Reload()
	if again, ok := reg.Lookup("say"); !ok || again.Fingerprint() == first.Fingerprint() {
		t.Error("the change should show in the next fingerprint")
	}
}
