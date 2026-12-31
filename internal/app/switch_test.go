package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const threeProfiles = `"profile": "one", "model": {"base_url": "http://near:1/v1"}, "profiles": {
	"one": {"model": {"name": "m1"}},
	"two": {"model": {"name": "m2"}, "description": "Stories.", "write_plugins": false, "limits": {"max_steps": 7}},
	"far": {"model": {"name": "m3", "base_url": "https://far.example/v1"}}}`

// models answers with the name of the model that was asked, and remembers what
// each was sent.
type models struct {
	sent map[string][][]llm.Message
	next []llm.Message // replies to give instead, in turn
}

type oneModel struct {
	all  *models
	name string
}

func (m oneModel) Chat(_ context.Context, messages []llm.Message, _ []llm.ToolDef) (llm.Message, error) {
	m.all.sent[m.name] = append(m.all.sent[m.name], messages)
	if len(m.all.next) > 0 {
		reply := m.all.next[0]
		m.all.next = m.all.next[1:]
		reply.Role = llm.RoleAssistant
		return reply, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: "from " + m.name}, nil
}

func openWith(t *testing.T, path, settings, profile string, m *models, u *user) *App {
	t.Helper()
	if err := os.WriteFile(path, []byte(`{"home": "home", `+settings+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := OpenProfile(path, profile)
	if err != nil {
		t.Fatal(err)
	}
	a.newModel = func(cfg config.Config) llm.Client { return oneModel{m, cfg.Model.Name} }
	if u != nil {
		a.SetApprover(u)
	}
	return a
}

func newModels() *models { return &models{sent: map[string][][]llm.Message{}} }

func answerTo(t *testing.T, s *Session, text string) string {
	t.Helper()
	answer, err := s.Send(context.Background(), text, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestSwitchingProfileInAChat(t *testing.T) {
	m, u := newModels(), &user{}
	path := filepath.Join(t.TempDir(), "igor.json")
	a := openWith(t, path, threeProfiles, "", m, u)
	s := newChat(t, a)
	if got := answerTo(t, s, "hello"); got != "from m1" {
		t.Fatal(got)
	}

	// On the same server there is nothing to ask.
	said, err := s.SetProfile(context.Background(), "two")
	if err != nil || !strings.Contains(said, "profile two, model m2") || len(u.asked) != 0 {
		t.Fatalf("%q, %v, asked %q", said, err, u.asked)
	}
	if got := answerTo(t, s, "again"); got != "from m2" {
		t.Error(got)
	}
	last := m.sent["m2"][0]
	if len(last) != 4 || last[1].Content != "hello" || last[2].Content != "from m1" || !strings.Contains(last[0].Content, "you cannot write, change or delete") {
		t.Errorf("the conversation and the profile's own instructions should be sent: %+v", last)
	}
	if cfg := s.Config(); cfg.Profile != "two" || cfg.Limits.MaxSteps != 7 {
		t.Errorf("config: %+v", cfg)
	}

	// To another server it asks, naming it, and a no changes nothing.
	if _, err := s.SetProfile(context.Background(), "far"); !errors.Is(err, ErrDeclined) || s.Config().Profile != "two" || len(u.asked) != 1 {
		t.Errorf("declined: %v", err)
	}
	if !strings.Contains(u.asked[0], "From:  http://near:1/v1") || !strings.Contains(u.asked[0], "https://far.example/v1") || !strings.Contains(u.asked[0], "Everything said in this chat") {
		t.Errorf("asked %q", u.asked[0])
	}
	u.yes = true
	if _, err := s.SetProfile(context.Background(), "far"); err != nil {
		t.Fatal(err)
	}
	if got := answerTo(t, s, "more"); got != "from m3" || len(u.asked) != 2 {
		t.Errorf("%q after asking %d times", got, len(u.asked))
	}
	// And again each time it moves.
	if _, err := s.SetProfile(context.Background(), "one"); err != nil || len(u.asked) != 3 {
		t.Errorf("back: %v, asked %d times", err, len(u.asked))
	}
	if _, err := s.SetProfile(context.Background(), "none"); err == nil || !strings.Contains(err.Error(), "there are: far, one, two") {
		t.Errorf("unknown: %v", err)
	}
}

func TestAnApprovedServerIsNotAskedAbout(t *testing.T) {
	m, u := newModels(), &user{}
	a := openWith(t, filepath.Join(t.TempDir(), "igor.json"), `"approved_servers": ["https://far.example"], `+threeProfiles, "", m, u)
	s := newChat(t, a)
	answerTo(t, s, "hello")
	if _, err := s.SetProfile(context.Background(), "far"); err != nil || len(u.asked) != 0 {
		t.Errorf("%v, asked %q", err, u.asked)
	}
	// Before anything has been said, there is nothing to ask about either.
	b := openWith(t, filepath.Join(t.TempDir(), "igor.json"), threeProfiles, "", m, u)
	if _, err := newChat(t, b).SetProfile(context.Background(), "far"); err != nil || len(u.asked) != 0 {
		t.Errorf("an empty chat: %v, asked %q", err, u.asked)
	}
}

func TestAChatRemembersItsProfile(t *testing.T) {
	m, u := newModels(), &user{yes: true}
	path := filepath.Join(t.TempDir(), "igor.json")
	a := openWith(t, path, threeProfiles, "", m, u)
	s := newChat(t, a)
	answerTo(t, s, "hello")
	s.SetProfile(context.Background(), "far")
	answerTo(t, s, "there")
	id := s.ID()
	s.Close()
	u.asked, u.yes = nil, false

	reopen := func(settings, profile string) *Session {
		t.Helper()
		s, err := openWith(t, path, settings, profile, m, u).OpenChat(id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	// It has been to that server, so going on there is not a move.
	s = reopen(threeProfiles, "")
	if s.Config().Profile != "far" || !strings.Contains(s.Note(), "another server than your usual one") {
		t.Errorf("profile %s, note %q", s.Config().Profile, s.Note())
	}
	if got := answerTo(t, s, "still there?"); got != "from m3" || len(u.asked) != 0 {
		t.Errorf("%q, asked %q", got, u.asked)
	}

	// Asked for by name, another profile wins, and that is a move. Without a
	// yes nothing is sent.
	s = reopen(threeProfiles, "one")
	before := len(m.sent["m1"])
	_, err := s.Send(context.Background(), "secret", func(Event) {})
	if !errors.Is(err, ErrDeclined) || len(u.asked) != 1 || len(m.sent["m1"]) != before {
		t.Errorf("%v, asked %d times, sent %d", err, len(u.asked), len(m.sent["m1"])-before)
	}
	// The profile now leads elsewhere: the config was edited.
	s = reopen(strings.Replace(threeProfiles, "far.example", "farther.example", 1), "")
	if _, err := s.Send(context.Background(), "secret", func(Event) {}); !errors.Is(err, ErrDeclined) || !strings.Contains(u.asked[1], "farther.example") {
		t.Errorf("%v, asked %q", err, u.asked)
	}
	// Or it is gone.
	s = reopen(strings.Replace(threeProfiles, `"far":`, `"other":`, 1), "")
	if s.Config().Profile != "one" || !strings.Contains(s.Note(), "far, is no longer in the config") {
		t.Errorf("profile %s, note %q", s.Config().Profile, s.Note())
	}
	// With -p there is nobody to ask, so the answer is no.
	s = reopen(threeProfiles, "one")
	s.app.SetApprover(nil)
	if _, err := s.Send(context.Background(), "secret", func(Event) {}); err == nil || !strings.Contains(err.Error(), "approved_servers") {
		t.Errorf("nobody: %v", err)
	}
	if len(m.sent["m1"]) != before {
		t.Error("something was sent without a yes")
	}
}

func TestOldChatsBelongToTheUsualServer(t *testing.T) {
	m, u := newModels(), &user{}
	path := filepath.Join(t.TempDir(), "igor.json")
	a := openWith(t, path, `"model": {"base_url": "http://near:1/v1", "name": "m1"}`, "", m, u)
	s := newChat(t, a)
	answerTo(t, s, "hello")
	s.chat.Server, s.chat.Profile = "", "" // as saved before igor kept them
	s.unsaved = true
	s.Save()
	s.Close()
	s, _ = openWith(t, path, threeProfiles, "", m, u).OpenChat(s.ID())
	if answerTo(t, s, "hi"); len(u.asked) != 0 {
		t.Errorf("asked %q", u.asked)
	}
	s.chat.Server = ""
	s.unsaved = true
	s.Save()
	s.Close()
	s, _ = openWith(t, path, threeProfiles, "far", m, u).OpenChat(s.ID())
	if _, err := s.Send(context.Background(), "hi", func(Event) {}); !errors.Is(err, ErrDeclined) {
		t.Errorf("moving an old chat: %v", err)
	}
}

func TestTasksTakeTheProfileOfTheirChat(t *testing.T) {
	m, u := newModels(), &user{yes: true}
	a := openWith(t, filepath.Join(t.TempDir(), "igor.json"), threeProfiles, "", m, u)
	s := newChat(t, a)
	if _, err := s.SetProfile(context.Background(), "two"); err != nil {
		t.Fatal(err)
	}
	m.next = []llm.Message{
		call("start_background_task", map[string]any{"prompt": "x", "title": "Job"}),
		call("schedule_prompt", map[string]any{"prompt": "y", "every": "1h", "title": "Haiku"}),
		call("schedule_prompt", map[string]any{"prompt": "z", "once": "in 2 hours", "title": "Later"}),
		call("schedule_plugin", map[string]any{"plugin": "list_files", "every": "1h", "title": "List"}),
	}
	answerTo(t, s, "go")
	all, schedules := a.tasks.Tasks(), a.tasks.Schedules()
	if len(all) != 2 || len(schedules) != 2 {
		t.Fatalf("%d tasks, %d schedules", len(all), len(schedules))
	}
	for _, w := range []tasks.Work{all[0].Work, all[1].Work, schedules[0].Work} {
		if w.Profile == nil || w.Profile.Profile != "two" || w.Profile.Model != "m2" {
			t.Errorf("%s: %+v", w.Title, w.Profile)
		}
	}
	if schedules[1].Profile != nil {
		t.Error("a plugin has no use for a profile")
	}
	if !strings.Contains(u.asked[0], "Model:      profile two (m2 at http://near:1/v1)") {
		t.Errorf("the question does not name the model:\n%s", u.asked[0])
	}
	if list := a.TaskListing(); !strings.Contains(list, "prompt (two)") {
		t.Errorf("listing:\n%s", list)
	}
}

func TestChangingTheProfileOfATask(t *testing.T) {
	m, u := newModels(), &user{}
	a := openWith(t, filepath.Join(t.TempDir(), "igor.json"), threeProfiles, "", m, u)
	work := tasks.Work{Kind: tasks.KindPrompt, Title: "Haiku", Prompt: "x", Profile: a.cfg.Target()}
	sch, err := a.tasks.AddSchedule(work, tasks.Timing{Every: "1h"}, version(""), 5)
	if err != nil {
		t.Fatal(err)
	}
	waiting, _ := a.tasks.Enqueue(work, sch.ID)
	set := func(id, name string) (string, error) { return a.SetTaskProfile(context.Background(), id, name) }
	profile := func() string { s, _ := a.tasks.Schedule(sch.ID); return s.Profile.Profile }

	choices, current, err := a.TaskProfiles(sch.ID)
	if err != nil || current != "one" || len(choices) != 3 || !choices[0].Asks || choices[2].Asks || choices[2].Description != "Stories." {
		t.Errorf("choices: %+v, now %s, %v", choices, current, err)
	}
	if said, err := set(sch.ID, "two"); err != nil || !strings.Contains(said, "two (m2 at") || profile() != "two" || len(u.asked) != 0 {
		t.Errorf("%q, %v", said, err)
	}
	if got, _ := a.tasks.Task(waiting.ID); got.Profile.Profile != "two" {
		t.Error("a run that is waiting should change too")
	}
	if _, err := set(waiting.ID, "one"); err == nil || !strings.Contains(err.Error(), "change the profile of the schedule") {
		t.Errorf("a run by itself: %v", err)
	}

	// Another server: asked, and named.
	if _, err := set(sch.ID, "far"); !errors.Is(err, ErrDeclined) || profile() != "two" || !strings.Contains(u.asked[0], "https://far.example/v1") {
		t.Errorf("declined: %v, asked %q", err, u.asked)
	}
	u.yes = true
	a.tasks.UpdateTask(waiting.ID, func(t *tasks.Task) error { t.Status = tasks.Running; return nil })
	if said, err := set(sch.ID, "far"); err != nil || profile() != "far" || !strings.Contains(said, "takes effect from the next run") {
		t.Errorf("%q, %v", said, err)
	}
	if got, _ := a.tasks.Task(waiting.ID); got.Profile.Profile != "two" {
		t.Error("the run in progress should keep its profile")
	}

	running, _ := a.tasks.Enqueue(work, "")
	a.tasks.UpdateTask(running.ID, func(t *tasks.Task) error { t.Status = tasks.Running; return nil })
	plug, _ := a.tasks.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Plugin: "p"}, tasks.Timing{Every: "1h"}, version("f"), 5)
	for id, want := range map[string]string{running.ID: "is running", plug.ID: "does not use a model", "t-20200101-000000-0000": "nothing found"} {
		if _, err := set(id, "one"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", id, err, want)
		}
	}
}

func TestTheProfileOfASummary(t *testing.T) {
	make := func(profile string) llm.Message {
		return call("schedule_plugin", map[string]any{"plugin": "list_files", "title": "Files", "every": "1h", "summarize": "what is new", "profile": profile})
	}
	for name, c := range map[string]struct {
		settings, profile string
		yes               bool
		want              string // the profile it got, or "" if nothing was made
		asks              []string
	}{
		"its own":            {"", "", true, "one", []string{"profile one (m1 at", "| what is new"}},
		"another":            {"", "two", true, "two", []string{"profile two (m2 at"}},
		"elsewhere":          {"", "far", true, "far", []string{"profile far", "NOTE:", "another model server than this chat uses"}},
		"elsewhere, no":      {"", "far", false, "", []string{"NOTE:"}},
		"unasked, elsewhere": {`"tasks": {"confirm_schedules": false}, `, "far", true, "far", []string{"https://far.example/v1", "What the plugin returns is sent there", "| what is new"}},
	} {
		t.Run(name, func(t *testing.T) {
			m, u := newModels(), &user{yes: c.yes}
			a := openWith(t, filepath.Join(t.TempDir(), "igor.json"), c.settings+threeProfiles, "", m, u)
			m.next = []llm.Message{make(c.profile)}
			answerTo(t, newChat(t, a), "go")
			all := a.tasks.Schedules()
			if c.want == "" && len(all) != 0 || c.want != "" && (len(all) != 1 || all[0].Profile == nil || all[0].Profile.Profile != c.want) {
				t.Fatalf("made %+v", all)
			}
			if len(u.asked) != 1 {
				t.Fatalf("asked %q", u.asked)
			}
			for _, want := range c.asks {
				if !strings.Contains(u.asked[0], want) {
					t.Errorf("the question lacks %q:\n%s", want, u.asked[0])
				}
			}
			if strings.Contains(u.asked[0], "your notes") || strings.Contains(u.asked[0], "NOTE") != strings.HasPrefix(name, "elsewhere") {
				t.Errorf("the question:\n%s", u.asked[0])
			}
		})
	}

	// And changed later, with -set-profile or in the views.
	m, u := newModels(), &user{}
	a := openWith(t, filepath.Join(t.TempDir(), "igor.json"), threeProfiles, "", m, u)
	sch, err := a.tasks.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Title: "Files", Plugin: "list_files", Summarize: "x", Profile: a.cfg.Target()}, tasks.Timing{Every: "1h"}, version("builtin"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, current, err := a.TaskProfiles(sch.ID); err != nil || current != "one" {
		t.Errorf("now %q, %v", current, err)
	}
	if said, err := a.SetTaskProfile(context.Background(), sch.ID, "two"); err != nil || !strings.Contains(said, "two (m2 at") {
		t.Errorf("%q, %v", said, err)
	}
	if _, err := a.SetTaskProfile(context.Background(), sch.ID, "far"); !errors.Is(err, ErrDeclined) || !strings.Contains(u.asked[0], "What the plugin returns is sent there") {
		t.Errorf("%v, asked %q", err, u.asked)
	}
	if got, _ := a.tasks.Schedule(sch.ID); got.Profile.Profile != "two" {
		t.Errorf("schedule: %+v", got)
	}
}

func TestTheModelChoosesAProfileForATask(t *testing.T) {
	background := func(profile any) llm.Message {
		return call("start_background_task", map[string]any{"prompt": "a story", "title": "Job", "profile": profile})
	}
	schedule := func(profile string) llm.Message {
		return call("schedule_prompt", map[string]any{"prompt": "a story", "title": "Story", "every": "1h", "profile": profile})
	}
	const noConfirm = `"tasks": {"confirm_schedules": false}, `
	for name, c := range map[string]struct {
		settings string
		call     llm.Message
		yes      bool
		nobody   bool
		asked    int    // questions
		profile  string // of what was made; "" if nothing was
		result   string // in what the model is told
	}{
		"same server":                    {call: background("two"), profile: "two", result: "on the model profile two"},
		"its own by name":                {call: background("one"), profile: "one"},
		"none given":                     {call: background(""), profile: "one"},
		"null given":                     {call: background(nil), profile: "one"},
		"unknown":                        {call: background("best"), result: "there are: far, one, two"},
		"another server, yes":            {call: background("far"), yes: true, asked: 1, profile: "far"},
		"another server, no":             {call: background("far"), asked: 1, result: "did not approve"},
		"another server, nobody":         {call: background("far"), nobody: true, result: "approved_servers"},
		"another server, approved":       {settings: `"approved_servers": ["https://far.example"], `, call: background("far"), profile: "far"},
		"schedule, same server":          {call: schedule("two"), yes: true, asked: 1, profile: "two"},
		"schedule elsewhere":             {call: schedule("far"), yes: true, asked: 1, profile: "far"},
		"schedule elsewhere, no":         {call: schedule("far"), asked: 1, result: "did not approve"},
		"unasked schedule":               {settings: noConfirm, call: schedule("two"), profile: "two"},
		"unasked schedule elsewhere":     {settings: noConfirm, call: schedule("far"), yes: true, asked: 1, profile: "far"},
		"unasked schedule elsewhere, no": {settings: noConfirm, call: schedule("far"), asked: 1, result: "did not approve"},
		"approved server, schedule":      {settings: `"approved_servers": ["https://far.example"], `, call: schedule("far"), asked: 1, result: "did not approve"},
	} {
		t.Run(name, func(t *testing.T) {
			m, u := newModels(), &user{yes: c.yes}
			a := openWith(t, filepath.Join(t.TempDir(), "igor.json"), c.settings+threeProfiles, "", m, u)
			if c.nobody {
				a.SetApprover(nil)
			}
			m.next = []llm.Message{c.call}
			answerTo(t, newChat(t, a), "go")
			var made []*config.Target
			for _, task := range a.tasks.Tasks() {
				made = append(made, task.Profile)
			}
			for _, sch := range a.tasks.Schedules() {
				made = append(made, sch.Profile)
			}
			if c.profile == "" && len(made) != 0 || c.profile != "" && (len(made) != 1 || made[0].Profile != c.profile) {
				t.Errorf("made %+v", made)
			}
			if len(u.asked) != c.asked {
				t.Errorf("asked %d times: %q", len(u.asked), u.asked)
			}
			if last := m.sent["m1"][1]; !strings.Contains(last[len(last)-1].Content, c.result) {
				t.Errorf("the model was told %q", last[len(last)-1].Content)
			}
			elsewhere := made != nil && c.profile == "far"
			if elsewhere && c.asked > 0 && (!strings.Contains(u.asked[0], "another model server than this chat uses") || !strings.Contains(u.asked[0], "https://far.example/v1") || !strings.Contains(u.asked[0], "| a story")) {
				t.Errorf("the question lacks something:\n%s", u.asked[0])
			}
			if name == "schedule, same server" && strings.Contains(u.asked[0], "NOTE") {
				t.Errorf("a warning about nothing:\n%s", u.asked[0])
			}
		})
	}
}

func TestTheModelIsToldWhichProfilesThereAre(t *testing.T) {
	param := func(settings string) map[string]string {
		m := newModels()
		a := openWith(t, filepath.Join(t.TempDir(), "igor.json"), settings, "", m, nil)
		var tools []llm.ToolDef
		a.newModel = func(config.Config) llm.Client { return toolSpy{&tools} }
		answerTo(t, newChat(t, a), "go")
		found := map[string]string{}
		for _, tool := range tools {
			if p, ok := tool.Function.Parameters["properties"].(map[string]any)["profile"].(map[string]any); ok {
				found[tool.Function.Name] = p["description"].(string)
			}
		}
		return found
	}
	got := param(threeProfiles)
	if len(got) != 3 || !strings.HasPrefix(got["schedule_plugin"], "Only with summarize") || got["schedule_prompt"] != got["start_background_task"] || !strings.Contains(got["schedule_prompt"], "this chat's own, one.") ||
		!strings.Contains(got["schedule_prompt"], "two: Stories. Cannot write plugins.") {
		t.Errorf("told %q", got)
	}
	for _, settings := range []string{`"model": {"name": "m"}`, `"profile": "a", "profiles": {"a": {"model": {"name": "m"}}}`} {
		if got := param(settings); len(got) != 0 {
			t.Errorf("with nothing to choose from: %q", got)
		}
	}
}

type toolSpy struct{ tools *[]llm.ToolDef }

func (s toolSpy) Chat(_ context.Context, _ []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	*s.tools = tools
	return say("ok"), nil
}

// It cannot move what is there already.
func TestTheModelHasNoToolToChangeAProfile(t *testing.T) {
	if strings.Contains(strings.Join(agent.TaskToolNames(), " "), "profile") {
		t.Error("there is a tool for it")
	}
}

func TestResumingAPromptWhoseProfileChanged(t *testing.T) {
	m, u := newModels(), &user{}
	path := filepath.Join(t.TempDir(), "igor.json")
	a := openWith(t, path, threeProfiles, "", m, u)
	sch, _ := a.tasks.AddSchedule(tasks.Work{Kind: tasks.KindPrompt, Title: "Haiku", Prompt: "x", Profile: a.cfg.Target()}, tasks.Timing{Every: "1h"}, version(""), 5)
	pause := func() {
		a.tasks.UpdateSchedule(sch.ID, func(s *tasks.Schedule) error { s.Paused = true; return nil })
	}
	pause()
	a = openWith(t, path, strings.Replace(threeProfiles, `"m1"`, `"m9"`, 1), "", m, u)
	if _, err := a.ResumeSchedule(context.Background(), sch.ID); !errors.Is(err, ErrDeclined) || !strings.Contains(u.asked[0], "model: was m1, now m9") {
		t.Errorf("declined: %v, asked %q", err, u.asked)
	}
	u.yes = true
	if _, err := a.ResumeSchedule(context.Background(), sch.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.tasks.Schedule(sch.ID); got.Paused || got.Profile.Model != "m9" {
		t.Errorf("approved: %+v", got)
	}
	// Another server is asked about even where schedules need no approval.
	pause()
	a = openWith(t, path, `"tasks": {"confirm_schedules": false}, `+strings.Replace(strings.Replace(threeProfiles, `"m1"`, `"m9"`, 1), "near:1", "elsewhere:1", 1), "", m, u)
	u.asked, u.yes = nil, false
	if _, err := a.ResumeSchedule(context.Background(), sch.ID); !errors.Is(err, ErrDeclined) || len(u.asked) != 1 {
		t.Errorf("another server: %v, asked %d times", err, len(u.asked))
	}
	// Gone: say what to do.
	a = openWith(t, path, strings.Replace(threeProfiles, `"one"`, `"uno"`, 2), "", m, u)
	if _, err := a.ResumeSchedule(context.Background(), sch.ID); err == nil || !strings.Contains(err.Error(), "-set-profile <name>") {
		t.Errorf("gone: %v", err)
	}
}
