package config

import (
	"slices"
	"strings"
	"testing"
)

const aHelper = `"roles": {"helper": {"description": "D", "tools": ["*"], "plugins": ["lookup"]}}, `

func askRule(more string) string {
	return `{"do": "ask", "role": "helper", "reply": "answer"` + more + `}`
}

func TestTheRuleToAsk(t *testing.T) {
	load := func(rule string) (*AskRule, error) {
		cfg, _, err := Load(writeConfig(t, `{`+aHelper+`"threads": {"chat": {"plugin": "p", "events": `+rule+`}}}`))
		if err != nil {
			return nil, err
		}
		return cfg.Threads[0].Rule.Ask, nil
	}
	a, err := load(askRule(""))
	if err != nil {
		t.Fatal(err)
	}
	if a.InRole != "helper" || a.Reply != "answer" || !a.Memory || a.QuietHours != 12 || a.MaxPerSender != 10 || a.MaxWaiting != 5 || a.TellRefused || a.TimeoutSeconds != 300 || a.Texts != defaultAskTexts() {
		t.Errorf("%+v", a)
	}
	if a.Allows("", "") || a.Allows("ada", "help") || a.Who() != "nobody, nowhere" {
		t.Errorf("an empty list allows somebody: %s", a.Who())
	}
	if a, err = load(askRule(`, "memory": false, "quiet_hours": 1, "tell_refused": true, "texts": {"busy": "Not now."}, "allow": {"senders": ["ada", "bob"], "places": ["*"]}`)); err != nil {
		t.Fatal(err)
	}
	if a.Memory || a.Texts.Busy != "Not now." || a.Texts.Failed != defaultAskTexts().Failed || a.Who() != "the senders ada, bob, in ANY place" {
		t.Errorf("%+v, %s", a, a.Who())
	}
	for _, c := range []struct {
		sender, place string
		want          bool
	}{{"ada", "x", true}, {"Ada", "x", false}, {"*", "x", false}, {"", "x", false}, {"bob", "", true}} {
		if a.Allows(c.sender, c.place) != c.want {
			t.Errorf("%+v", c)
		}
	}

	for rule, want := range map[string]string{
		`{"do": "ask", "role": "helper"}`:                                  `needs a "reply"`,
		`{"do": "ask", "role": "nobody", "reply": "a"}`:                    `there is no role "nobody" in the config; there are: igor, helper`,
		`{"do": "ask", "role": "helper", "reply": "p"}`:                    "which is the plugin of the thread itself",
		`{"do": "ask", "role": "helper", "reply": "read_file"}`:            "a tool of igor's own",
		askRule(`, "to": "x"`):                                             `unknown field "to"`,
		askRule(`, "allow": {"senders": "ada"}`):                           "are lists of texts, each in quotes",
		askRule(`, "allow": {"senders": [123]}`):                           "are lists of texts, each in quotes",
		askRule(`, "allow": {"senders": ["*", "ada"]}`):                    "so it has to be alone",
		askRule(`, "allow": {"places": [" a"]}`):                           "has spaces around it",
		askRule(`, "allow": {"places": [""]}`):                             "is empty",
		askRule(`, "quiet_hours": 0`):                                      `"quiet_hours" must be from 1 to 720`,
		askRule(`, "max_per_sender": 0`):                                   `"max_per_sender" must be from 1`,
		askRule(`, "max_waiting": 51`):                                     `"max_waiting" must be from 1 to 50`,
		askRule(`, "timeout_seconds": 5`):                                  `"timeout_seconds" must be from 10`,
		askRule(`, "texts": {"busy": " "}`):                                `"texts" has an empty "busy"`,
		askRule(`, "texts": {"new": "` + strings.Repeat("x", 1001) + `"}`): `"new" in "texts" is longer`,
		`{"do": "notify", "to": "x", "role": "helper"}`:                    `unknown field "role"`,
	} {
		if _, err := load(rule); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.100s: %v", rule, err)
		}
	}
}

// A tool that is added later has to be looked at: may a message from outside use it?
func TestEveryToolIsAllowedForMessagesOrNot(t *testing.T) {
	for _, name := range HostTools() {
		if slices.Contains(withheld, name) == slices.Contains(allowedForMessages, name) {
			t.Errorf("%s has to be either in withheld or in allowedForMessages", name)
		}
	}
}

func TestARoleForMessages(t *testing.T) {
	cfg := Default()
	out, err := cfg.UseRoleForMessages(DefaultRole)
	if err != nil {
		t.Fatal(err)
	}
	r := out.RoleInUse()
	for _, name := range withheld {
		if r.Has(name) {
			t.Errorf("it has %s", name)
		}
	}
	if out.WritePlugins || r.WritePlugins || !r.Has("read_file") || !r.Has(RunCommandTool) || !r.EveryPlugin() || r.Whole() {
		t.Errorf("%+v", r)
	}
	if before := cfg.RoleInUse(); len(cfg.Roles) != 0 || !before.Whole() {
		t.Error("the config itself was changed")
	}
	_, without := (Role{Tools: []string{"read_file", "remember"}, WritePlugins: true}).ForMessages()
	if !slices.Equal(without, []string{"remember", "write_plugins"}) {
		t.Errorf("%q", without)
	}
}
