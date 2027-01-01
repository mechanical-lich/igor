package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestMessagesInEvents(t *testing.T) {
	full := `"id": "i", "sender": 12, "place": "p", "conversation": "c", "reply": {"to": 1}`
	for given, want := range map[string]string{
		`{"text": "t", ` + full + `}`:  "",
		`{"text": "", ` + full + `}`:   "", // for igor-server to say
		`{"text": "t"}`:                "none",
		`{"text": "t", "sender": "a"}`: "it has no place",
		`{"text": "t", "sender": "ann` + "\u200d" + `", "place": "p", "conversation": "c", "reply": {}}`:                       "its sender has characters in it",
		`{"text": "t", "sender": " ann", "place": "p", "conversation": "c", "reply": {}}`:                                      "its sender has characters in it",
		`{"text": "t", "sender": "a", "place": "` + strings.Repeat("x", 201) + `"}`:                                            "its place is longer",
		`{"text": "t", "sender": "a", "place": "p", "conversation": "c"}`:                                                      "it has no reply",
		`{"text": "t", "sender": "a", "place": "p", "conversation": "c", "reply": {"x": "` + strings.Repeat("x", 5000) + `"}}`: "its reply takes",
		`{"text": "t", "sender": ["a"]}`:     `this is not an event: "sender" has to be`,
		`{"text": "t", "reply": "x"}`:        `this is not an event: "reply" has to be a map`,
		`{"text": "t", "start_over": "yes"}`: `this is not an event: "start_over" has to be`,
		`{"text": "t", "whom": "x"}`:         `this is not an event: "whom" cannot be in it`,
		`{"text": ""}`:                       "this is not an event: its text is empty",
	} {
		r := eventRig(t, `return emit(args["e"])`)
		var got *Event
		r.OnEmit(func(_ context.Context, e Event) (Verdict, error) { got = &e; return Verdict{Accepted: true}, nil })
		_, err := r.Call(context.Background(), "p", `{"e": `+given+`}`)
		said := "none"
		switch {
		case err != nil:
			said = "error: " + err.Error()
		case got.Message != nil:
			said = got.Message.Missing
		}
		if want == "" && said != "" || !strings.Contains(said, want) {
			t.Errorf("%.90s: %q, want %q", given, said, want)
		}
		if err == nil && got.Message != nil && want == "" && (got.Message.Sender != "12" || string(got.Message.Reply) != `{"to":1}`) {
			t.Errorf("%+v", got.Message)
		}
	}
}

func TestReplyPlugins(t *testing.T) {
	r := eventRig(t, "")
	for file, text := range map[string]string{
		"answer.bas": "function manifest()\nreturn {\"name\": \"answer\", \"description\": \"D\", \"replier\": true}\nendfunction\nfunction run(args)\nfile_write(\"got.txt\", json_stringify(args))\nendfunction\n",
		"both.bas":   "function manifest()\nreturn {\"name\": \"both\", \"description\": \"D\", \"replier\": true, \"notifier\": true}\nendfunction\nfunction run(args)\nendfunction\n",
		"quoted.bas": "function manifest()\nreturn {\"name\": \"quoted\", \"description\": \"D\", \"replier\": \"true\"}\nendfunction\nfunction run(args)\nendfunction\n",
		"needs.bas":  "function manifest()\nreturn {\"name\": \"needs\", \"description\": \"D\", \"replier\": true, \"params\": [{\"name\": \"x\", \"required\": true}]}\nendfunction\nfunction run(args)\nendfunction\n",
		"plain.bas":  manifestOf("plain", ""),
	} {
		if err := r.Sandbox().WriteFile(Dir+"/"+file, text); err != nil {
			t.Fatal(err)
		}
	}
	r.Reload()
	for file, want := range map[string]string{"both.bas": "cannot be both", "quoted.bas": "without quotes", "needs.bas": `cannot require "x"`} {
		if got := r.Errors()[file]; !strings.Contains(got, want) {
			t.Errorf("%s: %q", file, got)
		}
	}
	for _, tool := range r.Tools() {
		if tool.Name == "answer" {
			t.Error("the model is shown it")
		}
	}
	if _, err := r.Call(context.Background(), "answer", `{}`); err == nil || !strings.Contains(err.Error(), "Only igor-server calls it") {
		t.Errorf("called by a model: %v", err)
	}
	if _, _, _, err := r.CallReport(context.Background(), "answer", `{}`); err == nil {
		t.Error("it ran as a job")
	}
	if _, err := r.Notify(context.Background(), "answer", Notice{}); err == nil {
		t.Error("it was sent a notification")
	}
	if err := r.Answer(context.Background(), "plain", Reply{}); err == nil || !strings.Contains(err.Error(), `no "replier": true`) {
		t.Errorf("%v", err)
	}
	if err := r.Answer(context.Background(), "answer", Reply{Stage: StageAnswer, Text: "a\x1b[1m ", Reply: json.RawMessage(`{"n": 12345678901234567}`), Thread: "chat", Conversation: "c"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Sandbox().ReadFile("got.txt"); got != `{"conversation":"c","reply":{"n":12345678901234567},"stage":"answer","text":"a␛[1m","thread":"chat"}` {
		t.Errorf("it was given %s", got)
	}
}
