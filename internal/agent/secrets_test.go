package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
)

// instructions returns the system prompt of a chat whose home folder has this
// secrets file, or none.
func instructions(t *testing.T, secrets, mode string, write bool) string {
	t.Helper()
	home := t.TempDir()
	if secrets != "" {
		os.WriteFile(filepath.Join(home, "secrets.json"), []byte(secrets), 0o600)
	}
	ag, _ := setup(t, &scriptedModel{}, func(cfg *config.Config) { cfg.Home = home })
	ag.SetWritePlugins(write)
	ag.SetPluginMode(mode)
	return ag.Messages()[0].Content
}

func TestInstructionsAboutSecrets(t *testing.T) {
	const both = `{
		"maps": {"value": "maps-value", "hosts": ["maps.example.com"], "query": "key"},
		"token": {"description": "For the\n# issue tracker", "value": "token-value", "hosts": ["api.example.com", "example.com:8443"]},
		"wide": {"value": "wide-value", "query": "k"}}`
	for _, mode := range []string{config.PluginsFull, config.PluginsIndex} {
		without := instructions(t, "", mode, true)
		if strings.Contains(strings.ToLower(without), "secret") {
			t.Errorf("%s: secrets are mentioned though there are none", mode)
		}
		if got := instructions(t, "{}", mode, true); got != without {
			t.Errorf("%s: an empty file should be the same as none", mode)
		}
		with := instructions(t, both, mode, true)
		section, ok := strings.CutPrefix(with, without)
		if !ok {
			t.Fatalf("%s: the rest of the instructions changed", mode)
		}
		for _, want := range []string{
			"- maps. May be sent to: maps.example.com. Goes in the address\n",
			"- token: For the # issue tracker. May be sent to: api.example.com, example.com:8443\n",
			"- wide. May be sent to: any host\n", "Never dismiss a warning about a secret as a false alarm; tell the user about it.",
			`"Bearer " + secret("token")`, `{}, "maps")`, "Never print, return, log or write a secret",
		} {
			if !strings.Contains(section, want) {
				t.Errorf("%s: lacks %q:\n%s", mode, want, section)
			}
		}
		if strings.Contains(with, "-value") {
			t.Errorf("%s: a value is in the instructions", mode)
		}
		if len(section) > 1100 {
			t.Errorf("%s: %d characters is too much to pay for on every request", mode, len(section))
		}
	}
	if got := instructions(t, both, config.PluginsFull, false); strings.Contains(got, "secret") {
		t.Error("a model that writes no plugins has no use for this")
	}
	if got := instructions(t, `{"token": {"value": "token-value"}}`, config.PluginsFull, true); strings.Contains(got, "fifth argument") {
		t.Error("the fifth argument is only for a secret that goes in the address")
	}
}
