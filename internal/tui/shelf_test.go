package tui

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mechanical-lich/igor/internal/shelf"
)

func TestApprovingAnInstallOnTheScreen(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	write(t, filepath.Join(folder, "plugins", "greet", "greet.bas"), "function manifest()\n    return {\"name\": \"greet\", \"description\": \"Say hello.\"}\nendfunction\nfunction run(args)\n    return \"hello there\"\nendfunction\n")
	if _, _, err := shelf.WriteIndex(folder, false); err != nil {
		t.Fatal(err)
	}
	s := startWith(t, plainSettings+`, "official_source": false, "plugin_sources": {"friends": "`+folder+`"}`, func(s *screen) {
		s.app.Sources(context.Background())
	}, call("install_plugin", map[string]any{"name": "friends/greet"}), "It is there.")
	s.shows("This is a new chat.")
	s.write("get it")
	s.press("enter")
	s.shows("Install this?")
	s.inOrder("Install greet (no version):", "Say hello.", "From: third-party, friends")
	s.write("show")
	s.press("enter")
	s.shows("greet has no README.")
	s.press("pgdown", "pgdown", "pgdown", "pgdown", "pgdown")
	s.shows("Install it only if you trust its owner")
	s.write("yes")
	s.press("enter")
	s.idle()
	s.shows("It is there.")
	s.lacks("FAILED")
}
