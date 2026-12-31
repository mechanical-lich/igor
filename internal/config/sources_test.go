package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddresses(t *testing.T) {
	const raw = "https://raw.githubusercontent.com/"
	for text, want := range map[string]Address{
		"https://github.com/a/b":                         {Repository: "https://github.com/a/b", Base: raw + "a/b/HEAD"},
		"https://www.github.com/a/b.git/":                {Repository: "https://github.com/a/b", Base: raw + "a/b/HEAD"},
		"https://github.com/a/b/tree/v1.2":               {Repository: "https://github.com/a/b/tree/v1.2", Base: raw + "a/b/v1.2"},
		"https://github.com/a/b/tree/fix/it":             {Repository: "https://github.com/a/b/tree/fix/it", Base: raw + "a/b/fix/it"},
		"https://github.com/a/b/tree/fix/it/plugins/x-y": {Repository: "https://github.com/a/b/tree/fix/it", Base: raw + "a/b/fix/it", Folder: "plugins", Name: "x-y"},
		"https://GitHub.com/a/b/tree/main/libs/discord/": {Repository: "https://github.com/a/b/tree/main", Base: raw + "a/b/main", Folder: "libs", Name: "discord"},
		"https://shelf.example:8443/some/where/":         {Repository: "https://shelf.example:8443/some/where", Base: "https://shelf.example:8443/some/where"},
		"https://shelf.example":                          {Repository: "https://shelf.example", Base: "https://shelf.example"},
		"https://shelf.example/x/libs/words":             {Repository: "https://shelf.example/x", Base: "https://shelf.example/x", Folder: "libs", Name: "words"},
		"https://raw.githubusercontent.com/a/b/main":     {Repository: raw + "a/b/main", Base: raw + "a/b/main"},
		"/some/folder/":                                  {Repository: "/some/folder", Base: "/some/folder", Local: true},
		"../beside":                                      {Repository: "/base/beside", Base: "/base/beside", Local: true},
	} {
		if got, err := ParseAddress("/base/here", text); err != nil || got != want {
			t.Errorf("%s: %+v, %v", text, got, err)
		}
	}
	for _, text := range []string{
		"", "http://shelf.example", "file:///etc", "git://github.com/a/b", "ssh://git@github.com/a/b", "https://user:pass@shelf.example/x", "https://user@shelf.example",
		"https://shelf.example/x?token=1", "https://shelf.example/x?", "https://shelf.example/x#y", "https://shelf.example/a/../b", "https://shelf.example/a/%2e%2e/b", "https://shelf.example/a b",
		"https:///x", "https://github.com/a", "https://github.com/a/..", "https://github.com/a/b/tree", "https://github.com/a/b/tree/plugins/x", "https://github.com/a/b/blob/main/x.bas", "https://github.com/a/b/issues",
	} {
		if got, err := ParseAddress("/base", text); err == nil {
			t.Errorf("%s was accepted: %+v", text, got)
		}
	}
	for text, want := range map[string]bool{"discord": false, "official/discord": false, "libs/discord": false, "./discord": true, "../x": true, "/x": true, "~/x": true, ".": true, "https://x": true, "http://x": true} {
		if IsAddress(text) != want {
			t.Errorf("IsAddress(%q) is %v", text, !want)
		}
	}
}

func writeConfig(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "igor.json")
	if err := os.WriteFile(file, []byte(text), 0o640); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestSourcesInTheConfig(t *testing.T) {
	names := func(cfg Config) string {
		var out []string
		for _, s := range cfg.AllSources() {
			out = append(out, s.Name)
		}
		return strings.Join(out, " ")
	}
	cfg, _, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || names(cfg) != "official" {
		t.Errorf("with no config: %q, %v", names(cfg), err)
	}
	cfg, _, err = Load(writeConfig(t, `{"plugin_sources": {"zoo": "https://zoo.example", "ant": "../shelf"}}`))
	if err != nil || names(cfg) != "official zoo ant" {
		t.Errorf("the order is lost: %q, %v", names(cfg), err)
	}
	if at := cfg.AllSources()[2].Place; !at.Local || !strings.HasSuffix(at.Base, "/shelf") {
		t.Errorf("a folder is not taken from that of the config: %+v", at)
	}
	cfg, _, err = Load(writeConfig(t, `{"official_source": false, "model": {"name": "m"}, "profiles": {"a": {}}, "profile": "a", "plugin_sources": {"zoo": "https://zoo.example"}}`))
	if err != nil || names(cfg) != "zoo" {
		t.Errorf("turned off: %q, %v", names(cfg), err)
	}
	for text, want := range map[string]string{
		`{"plugin_sources": {"official": "https://x.example"}}`:                                  "built in",
		`{"plugin_sources": {"libs": "https://x.example"}}`:                                      "folder in every repository",
		`{"plugin_sources": {"A b": "https://x.example"}}`:                                       "cannot be the name",
		`{"plugin_sources": {"a": "http://x.example"}}`:                                          "only https",
		`{"plugin_sources": {"a": 1}}`:                                                           "text in quotes",
		`{"plugin_sources": ["a"]}`:                                                              "an object of names",
		`{"plugin_sources": {"a": "https://x.example", "a": "https://y.example"}}`:               "twice",
		`{"plugin_sources": {"a": "https://x.example/plugins/y"}}`:                               "a whole repository",
		`{"plugin_sources": {"a": "igor-home/workspace/shelf"}}`:                                 "inside the workspace",
		`{"workspace": "igor-home/sources"}`:                                                     "overlaps the folder",
		`{"home": "../h", "workspace": ".", "plugin_sources": {"a": "https://x.example/shelf"}}`: "config file inside the workspace",
	} {
		if _, _, err := Load(writeConfig(t, text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestChangingSourcesKeepsTheRestOfTheFile(t *testing.T) {
	const a, b = "https://a.example", "https://b.example/x"
	for name, c := range map[string]struct{ before, one, two string }{
		"laid out by hand": {
			"{\n    \"home\":   \"./h\",\n\n    \"limits\": {\"max_steps\":5}, \"tasks\": {}\n}\n",
			"{\n    \"home\":   \"./h\",\n\n    \"limits\": {\"max_steps\":5}, \"tasks\": {},\n    \"plugin_sources\": {\n        \"a\": \"https://a.example\"\n    }\n}\n",
			"{\n    \"home\":   \"./h\",\n\n    \"limits\": {\"max_steps\":5}, \"tasks\": {},\n    \"plugin_sources\": {\n        \"a\": \"https://a.example\",\n        \"b\": \"https://b.example/x\"\n    }\n}\n",
		},
		"empty": {
			"{}\n", "{\n  \"plugin_sources\": {\n    \"a\": \"https://a.example\"\n  }\n}\n",
			"{\n  \"plugin_sources\": {\n    \"a\": \"https://a.example\",\n    \"b\": \"https://b.example/x\"\n  }\n}\n",
		},
		"on one line": {
			`{"home": "h"}`, `{"home": "h","plugin_sources": {"a": "https://a.example"}}`, `{"home": "h","plugin_sources": {"a": "https://a.example","b": "https://b.example/x"}}`,
		},
		"empty sources in the middle": {
			"{\n  \"plugin_sources\": {},\n  \"home\": \"h\"\n}\n",
			"{\n  \"plugin_sources\": {\n    \"a\": \"https://a.example\"\n  },\n  \"home\": \"h\"\n}\n",
			"{\n  \"plugin_sources\": {\n    \"a\": \"https://a.example\",\n    \"b\": \"https://b.example/x\"\n  },\n  \"home\": \"h\"\n}\n",
		},
	} {
		file := writeConfig(t, c.before)
		is := func(when, want string) {
			t.Helper()
			if got, _ := os.ReadFile(file); string(got) != want {
				t.Errorf("%s, %s:\n%s\nwant:\n%s", name, when, got, want)
			}
		}
		if err := AddSource(file, "a", a); err != nil {
			t.Fatal(name, err)
		}
		is("one added", c.one)
		if err := AddSource(file, "b", b); err != nil {
			t.Fatal(name, err)
		}
		is("two added", c.two)
		if err := AddSource(file, "b", a); err == nil || !strings.Contains(err.Error(), "already") {
			t.Errorf("%s: a name was taken twice: %v", name, err)
		}
		if err := RemoveSource(file, "b"); err != nil {
			t.Fatal(name, err)
		}
		is("the last removed", c.one)
		if AddSource(file, "b", b) != nil || RemoveSource(file, "a") != nil {
			t.Fatal(name)
		}
		if cfg, _, err := Load(file); err != nil || len(cfg.PluginSources) != 1 || cfg.PluginSources[0].Address != b {
			t.Errorf("%s: after removing the first: %+v, %v", name, cfg.PluginSources, err)
		}
		if err := RemoveSource(file, "b"); err != nil {
			t.Fatal(name, err)
		}
		if cfg, _, err := Load(file); err != nil || len(cfg.PluginSources) != 0 {
			t.Errorf("%s: after removing all: %+v, %v", name, cfg.PluginSources, err)
		}
		if info, _ := os.Stat(file); info.Mode().Perm() != 0o640 {
			t.Errorf("%s: the file has mode %v", name, info.Mode())
		}
		if all, _ := filepath.Glob(filepath.Join(filepath.Dir(file), ".igor*")); len(all) > 0 {
			t.Errorf("left behind: %v", all)
		}
	}
}

func TestChangingSourcesRefuses(t *testing.T) {
	for _, c := range []struct{ text, name, address, want string }{
		{`{"home": "h"}`, "official", "https://a.example", "built in"},
		{`{"home": "h"}`, "a", "http://a.example", "only https"},
		{`{"home": "h", "nonsense": 1}`, "a", "https://a.example", "put right first"},
		{`{"home": "h"`, "a", "https://a.example", "put right first"},
		{`{"plugin_sources": {}, "Plugin_Sources": {}}`, "a", "https://a.example", "twice"},
	} {
		file := writeConfig(t, c.text)
		err := AddSource(file, c.name, c.address)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), ".igor-config-") {
			t.Errorf("%s: %v", c.text, err)
		}
		if now, _ := os.ReadFile(file); string(now) != c.text {
			t.Errorf("%s became %s", c.text, now)
		}
	}
	file := writeConfig(t, `{}`)
	if err := RemoveSource(file, "a"); err == nil || !strings.Contains(err.Error(), "no source called") {
		t.Error(err)
	}
	if err := RemoveSource(file, "official"); err == nil || !strings.Contains(err.Error(), `"official_source": false`) {
		t.Error(err)
	}

	// A config that is a link stays one, and one that is not there is made.
	link := filepath.Join(filepath.Dir(file), "link.json")
	if err := os.Symlink(file, link); err != nil {
		t.Skip(err)
	}
	if err := AddSource(link, "a", "https://a.example"); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Lstat(link); info.Mode()&os.ModeSymlink == 0 {
		t.Error("the link was replaced")
	}
	made := filepath.Join(t.TempDir(), "igor.json")
	if err := AddSource(made, "a", "https://a.example"); err != nil {
		t.Fatal(err)
	}
	if cfg, found, err := Load(made); err != nil || !found || len(cfg.PluginSources) != 1 {
		t.Errorf("%+v, %v", cfg.PluginSources, err)
	}
}
