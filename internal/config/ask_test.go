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

const nobody = `, "allow": {}`

func TestTheRuleToAsk(t *testing.T) {
	var allow *Allow
	load := func(rule string) (*AskRule, error) {
		cfg, _, err := Load(writeConfig(t, `{`+aHelper+`"threads": {"chat": {"plugin": "p", "events": `+rule+`}}}`))
		if err != nil {
			return nil, err
		}
		if got := cfg.Threads[0].MaxWaiting; got != 5 {
			t.Errorf("%d may wait", got)
		}
		allow = cfg.Threads[0].Rules[0].Allow
		return cfg.Threads[0].Rules[0].Ask, nil
	}
	a, err := load(askRule(nobody))
	if err != nil {
		t.Fatal(err)
	}
	if a.InRole != "helper" || a.Reply != "answer" || !a.Memory || a.QuietHours != 12 || a.MaxPerSender != 10 || a.TellRefused || a.TimeoutSeconds != 300 || a.Texts != defaultAskTexts() {
		t.Errorf("%+v", a)
	}
	if allow.Allows("", "") || allow.Allows("ada", "help") || allow.Who() != "nobody, nowhere" {
		t.Errorf("an empty list allows somebody: %s", allow.Who())
	}
	if a, err = load(askRule(`, "memory": false, "quiet_hours": 1, "tell_refused": true, "texts": {"busy": "Not now."}, "allow": {"senders": ["ada", "bob"], "places": ["*"]}`)); err != nil {
		t.Fatal(err)
	}
	if a.Memory || a.Texts.Busy != "Not now." || a.Texts.Failed != defaultAskTexts().Failed || allow.Who() != "the senders ada, bob, in ANY place" {
		t.Errorf("%+v, %s", a, allow.Who())
	}
	for _, c := range []struct {
		sender, place string
		want          bool
	}{{"ada", "x", true}, {"Ada", "x", false}, {"*", "x", false}, {"", "x", false}, {"bob", "", false}} {
		if allow.Allows(c.sender, c.place) != c.want {
			t.Errorf("%+v", c)
		}
	}

	for rule, want := range map[string]string{
		`{"do": "ask", "allow": {}, "role": "helper"}`:                       `needs a "reply"`,
		`{"do": "ask", "allow": {}, "role": "nobody", "reply": "a"}`:         `there is no role "nobody" in the config; there are: igor, helper`,
		`{"do": "ask", "allow": {}, "role": "helper", "reply": "p"}`:         "which is the plugin of the thread itself",
		`{"do": "ask", "allow": {}, "role": "helper", "reply": "read_file"}`: "a tool of igor's own",
		askRule(`, "allow": {}, "to": "x"`):                                  `unknown field "to"`,
		askRule(`, "allow": {"senders": "ada"}`):                             "has two lists of texts, each in quotes",
		askRule(`, "allow": {"senders": [123]}`):                             "has two lists of texts, each in quotes",
		askRule(`, "allow": {"senders": ["*", "ada"]}`):                      "so it has to be alone",
		askRule(`, "allow": {"places": [" a"]}`):                             "has spaces around it",
		askRule(`, "allow": {"places": [""]}`):                               "is empty",
		askRule(`, "allow": {}, "quiet_hours": 0`):                           `"quiet_hours" must be from 1 to 720`,
		askRule(`, "allow": {}, "max_per_sender": 0`):                        `"max_per_sender" must be from 1`,
		askRule(`, "allow": {}, "max_waiting": 5`):                           "goes beside \"events\" and not in it",
		askRule(""):                                      `needs "allow", which says who may ask and where`,
		askRule(`, "allow": null`):                       `needs "allow"`,
		askRule(`, "allow": {"users": []}`):              `unknown field "users"`,
		askRule(`, "allow": {}, "timeout_seconds": 5`):   `"timeout_seconds" must be from 10`,
		askRule(`, "allow": {}, "texts": {"busy": " "}`): `"texts" has an empty "busy"`,
		askRule(`, "allow": {}, "texts": {"new": "` + strings.Repeat("x", 1001) + `"}`): `"new" in "texts" is longer`,
		`{"do": "notify", "to": "x", "role": "helper"}`:                                 `unknown field "role"`,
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

func TestAListOfRules(t *testing.T) {
	load := func(more, events string) (Thread, error) {
		cfg, _, err := Load(writeConfig(t, `{`+strings.Replace(aHelper, `}}, `, `}, "teller": {"description": "D"}}, `, 1)+`"threads": {"chat": {"plugin": "p"`+more+`, "events": `+events+`}}}`))
		if err != nil {
			return Thread{}, err
		}
		return cfg.Threads[0], nil
	}
	ask := func(role, senders, places string) string {
		return `{"do": "ask", "role": "` + role + `", "reply": "answer", "allow": {"senders": [` + senders + `], "places": [` + places + `]}}`
	}
	th, err := load(`, "max_waiting": 7`, `[`+ask("helper", `"ada"`, `"c1"`)+`, {"do": "run", "plugin": "x", "allow": {"senders": ["bob"], "places": ["*"]}}, `+ask("helper", `"*"`, `"c1", "c2"`)+`, {"do": "notify", "to": "ops"}]`)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ sender, place, want string }{
		{"ada", "c1", "helper"}, {"bob", "c1", "run x"}, {"bob", "c7", "run x"}, {"eve", "c1", "helper #2"}, {"ada", "c2", "helper #2"}, {"eve", "c7", "notify ops"}, {"", "", "notify ops"},
	} {
		if got := th.Match(c.sender, c.place); got == nil || got.Key != c.want || th.RuleCalled(c.want) != got {
			t.Errorf("%+v: %+v", c, got)
		}
	}
	if th.MaxWaiting != 7 || len(th.Hidden()) != 0 {
		t.Errorf("%+v, hidden %v", th, th.Hidden())
	}
	if th, err = load("", `[`+ask("helper", `"ada"`, `"c1"`)+`]`); err != nil || th.Match("ada", "c2") != nil || th.Match("", "") != nil {
		t.Errorf("%+v, %v", th, err)
	}

	// The second is covered by both before it together, the last by one. An empty one is not hidden.
	th, err = load("", `[`+strings.Join([]string{ask("helper", `"ada"`, `"*"`), ask("helper", `"bob"`, `"c1"`), ask("teller", `"ada", "bob"`, `"c1"`), ask("teller", ``, `"c1"`), ask("teller", `"*"`, `"c1"`), ask("helper", `"ada"`, `"*"`)}, ", ")+`]`)
	if err != nil || !slices.Equal(th.Hidden(), []int{3, 6}) {
		t.Errorf("hidden %v, %v", th.Hidden(), err)
	}

	notify, ok := `{"do": "notify", "to": "ops"}`, ask("helper", `"ada"`, `"c1"`)
	for events, want := range map[string]string{
		`[]`:                           "a list of 1 to 20 rules",
		`["notify"]`:                   `"events": it is not a JSON object`,
		`[` + notify + `, ` + ok + `]`: `"events": rule 1: it has no "allow", so it is for every event`,
		`[` + ok + `, {"do": "ask", "role": "helper", "reply": "a"}]`:                 `"events": rule 2: "do": "ask" needs "allow"`,
		`[` + ok + `, ` + strings.Replace(ok, `"helper"`, `"who"`, 1) + `]`:           `"events": rule 2: there is no role "who"`,
		`[` + ok + `, {"do": "shout"}]`:                                               `"events": rule 2: "do": "shout" is not`,
		`[` + ok + `, {"to": "x"}]`:                                                   `"events": rule 2: it needs a "do"`,
		`[` + ok + `, {"do": "run", "plugin": "x", "allow": {"places": ["*", "a"]}}]`: `"events": rule 2: "allow": "*" in "places" already stands for all`,
	} {
		if _, err := load("", events); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.80s: %v", events, err)
		}
	}
	if _, err := load(`, "max_waiting": 7`, notify); err == nil || !strings.Contains(err.Error(), "no rule of this thread has") {
		t.Errorf("%v", err)
	}
	if _, err := load(`, "max_waiting": 51`, ok); err == nil || !strings.Contains(err.Error(), "from 1 to 50") {
		t.Errorf("%v", err)
	}
}
