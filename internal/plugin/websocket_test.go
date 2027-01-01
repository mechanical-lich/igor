package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mechanical-lich/igor/internal/pluginlog"
)

// wsServer does what the path of the address says, and keeps what it was closed with.
type wsServer struct {
	address string
	closes  chan int
}

func newWSServer(t *testing.T) *wsServer {
	t.Helper()
	s := &wsServer{closes: make(chan int, 20)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		say := func(text string) { c.Write(context.Background(), websocket.MessageText, []byte(text)) }
		switch r.URL.Path {
		case "/close": // after a message
			say("last")
			c.Close(4009, "start over")
			return
		case "/nocode":
			c.Close(websocket.StatusNoStatusRcvd, "")
			return
		case "/cut":
			return
		case "/ping":
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			c.CloseRead(ctx)
			if c.Ping(ctx) == nil {
				say("pong came")
			}
			<-ctx.Done()
			return
		case "/empty":
			say("")
		}
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				s.closes <- int(websocket.CloseStatus(err))
				return
			}
			say(string(data))
		}
	}))
	t.Cleanup(srv.Close)
	s.address = "ws" + strings.TrimPrefix(srv.URL, "http")
	return s
}

func (s *wsServer) closedWith(t *testing.T) int {
	t.Helper()
	select {
	case code := <-s.closes:
		return code
	case <-time.After(10 * time.Second):
		t.Error("the connection was not closed")
		return 0
	}
}

// live runs a plugin with this body as that of a thread, with WS for the address.
func (r *secretRig) live(ctx context.Context, s *wsServer, body string, life *Life) (string, error) {
	r.t.Helper()
	r.plugin(strings.ReplaceAll(body, "WS", `"`+s.address+`" + `+`"/"`))
	return r.Continue(ctx, "p", "", life)
}

func TestWhatReadingReturns(t *testing.T) {
	s, r := newWSServer(t), withSecrets(t, "")
	show := "\nreturn json_stringify(got)"
	for what, c := range map[string]struct{ body, want string }{
		"a message":        {`let c = ws_open(WS)` + "\nlet ok = ws_send(c, \"hello\")\nlet got = ws_read(c, 10)\ngot[\"ok\"] = ok" + show, `{"closed":false,"code":0,"ok":true,"reason":"","text":"hello","timed_out":false}`},
		"an empty one":     {`let c = ws_open(WS + "empty")` + "\nlet got = ws_read(c, 10)" + show, `{"closed":false,"code":0,"reason":"","text":"","timed_out":false}`},
		"no time left":     {`let c = ws_open(WS)` + "\nlet got = ws_read(c, 0.01)" + show, `{"closed":false,"code":0,"reason":"","text":"","timed_out":true}`},
		"less than none":   {`let c = ws_open(WS)` + "\nlet got = ws_read(c, -5)" + show, `{"closed":false,"code":0,"reason":"","text":"","timed_out":true}`},
		"after time-outs":  {`let c = ws_open(WS)` + "\nws_read(c, 0.01)\nws_read(c, 0)\nws_send(c, \"still there\")\nlet got = ws_read(c, 10)" + show, `{"closed":false,"code":0,"reason":"","text":"still there","timed_out":false}`},
		"a close":          {`let c = ws_open(WS + "close")` + "\nif ws_read(c, 10)[\"text\"] <> \"last\" then error(\"lost\")\nlet got = ws_read(c, 10)" + show, `{"closed":true,"code":4009,"reason":"start over","text":"","timed_out":false}`},
		"one with no code": {`let c = ws_open(WS + "nocode")` + "\nlet got = ws_read(c, 10)" + show, `{"closed":true,"code":1005,"reason":"","text":"","timed_out":false}`},
		"a lost one":       {`let c = ws_open(WS + "cut")` + "\nlet got = ws_read(c, 10)\ngot[\"reason\"] = left(got[\"reason\"], 23)" + show, `{"closed":true,"code":1006,"reason":"the connection was lost","text":"","timed_out":false}`},
		"a ping":           {`let c = ws_open(WS + "ping")` + "\nlet got = ws_read(c, 10)" + show, `{"closed":false,"code":0,"reason":"","text":"pong came","timed_out":false}`},
		"two at once":      {`let a = ws_open(WS)` + "\nlet b = ws_open(WS)\nws_send(b, \"b\")\nws_send(a, \"a\")\nlet got = ws_read(a, 10)[\"text\"] + ws_read(b, 10)[\"text\"]" + show, `"ab"`},
		// A close is told once, and sending after it is no error.
		"sending after it":  {`let c = ws_open(WS + "nocode")` + "\nws_read(c, 10)\nlet got = ws_send(c, \"x\")\nws_close(c)\nws_close(c, 4000)" + show, `false`},
		"sending before it": {`let c = ws_open(WS + "close")` + "\nwhile ws_send(c, \"x\")\nwait(0.001)\nwend\nlet got = ws_read(c, 1)[\"text\"] + str(ws_read(c, 1)[\"code\"])" + show, `"last4009"`},
	} {
		if got, err := r.live(context.Background(), s, c.body, &Life{}); err != nil || got != c.want {
			t.Errorf("%s: %s, %v; want %s", what, got, err, c.want)
		}
	}
}

func TestMistakesWithSockets(t *testing.T) {
	s, r := newWSServer(t), withSecrets(t, "")
	opened := "let c = ws_open(WS)\n"
	for body, want := range map[string]string{
		`let c = ws_open(WS + "nocode")` + "\nwhile true\nws_read(c, 10)\nwend": `closed already, which ws_read said with "closed"`,
		opened + "ws_close(c)\nws_read(c, 1)":                                   "closed already",
		opened + "ws_read(c, 3601)":                                             "from 0 to 3600, got 3601",
		opened + "ws_read(c, \"5\")":                                            "from 0 to 3600",
		opened + "ws_read(c)":                                                   "is called as ws_read(connection, seconds)",
		opened + "ws_send(c, {\"a\": 1})":                                       "use json_stringify",
		opened + "ws_close(c, 1006)":                                            "cannot send the code 1006",
		opened + "ws_close(c, \"x\")":                                           "cannot send the code",
		opened + "ws_read(c + 1, 1)":                                            "expects a connection that ws_open returned, got 2",
		"ws_send(0, \"x\")":                                                     "expects a connection that ws_open returned, got 0",
		"ws_open(5)":                                                            "expects an address as text",
		"ws_open(WS, \"x\")":                                                    "expects headers as a map",
		"ws_open(\"https://example.com\")":                                      "begins with wss://",
		"for i = 1 to 6\nws_open(WS)\nnext":                                     "a thread can have 5 connections",
	} {
		if _, err := r.live(context.Background(), s, body, &Life{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
	// A place is free again once one is closed.
	if _, err := r.live(context.Background(), s, "for i = 1 to 12\nws_close(ws_open(WS))\nnext", &Life{}); err != nil {
		t.Error(err)
	}
}

func TestSocketsOutsideAThread(t *testing.T) {
	r := withSecrets(t, "")
	for _, call := range []string{`ws_open("wss://example.com")`, `ws_read(1, 1)`, `ws_send(1, "x")`, `ws_close(1)`} {
		r.plugin(call)
		name, _, _ := strings.Cut(call, "(")
		if _, err := r.Call(context.Background(), "p", ""); err == nil || !strings.Contains(err.Error(), name+" can only be used in a plugin that igor-server runs without end") {
			t.Errorf("%s: %v", call, err)
		}
	}
}

func TestIgorClosesConnections(t *testing.T) {
	s, r := newWSServer(t), withSecrets(t, "")
	for what, body := range map[string]string{
		"at its end":   "ws_open(WS)\nws_open(WS)",
		"on a failure": "ws_open(WS)\nws_open(WS)\nerror(\"oh\")",
	} {
		_, err := r.live(context.Background(), s, body, &Life{})
		if (err != nil) != (what == "on a failure") {
			t.Errorf("%s: %v", what, err)
		}
		if one, two := s.closedWith(t), s.closedWith(t); one != 1012 || two != 1012 {
			t.Errorf("%s: closed with %d and %d", what, one, two)
		}
	}
	// The script's own code.
	r.live(context.Background(), s, "let c = ws_open(WS)\nws_close(c, 4000)\nws_close(ws_open(WS))", &Life{})
	if one, two := s.closedWith(t), s.closedWith(t); one != 4000 || two != 1000 {
		t.Errorf("closed with %d and %d", one, two)
	}

	// Stopped while it reads, which it cannot catch.
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	life, done := &Life{}, make(chan error, 1)
	go func() {
		_, err := r.live(ctx, s, "let c = ws_open(WS)\ntry\nws_send(c, \"x\")\nws_read(c, 10)\nws_read(c, 3600)\ncatch e\nfile_write(\"caught.txt\", e)\nend try\nfile_write(\"after.txt\", \"x\")", life)
		done <- err
	}()
	for {
		if open, none := life.Connections(); len(open) == 1 && !open[0].LastMessage.IsZero() && life.BusySince().IsZero() {
			if "ws://"+open[0].Host != s.address || time.Since(open[0].Since) > time.Minute || !none.IsZero() {
				t.Errorf("%+v, %v", open, none)
			}
			break
		}
		time.Sleep(time.Millisecond)
	}
	began := time.Now()
	stop()
	if err := <-done; err == nil || time.Since(began) > time.Second {
		t.Errorf("%v after %s", err, time.Since(began))
	}
	if code := s.closedWith(t); code != 1012 {
		t.Errorf("closed with %d", code)
	}
	for _, name := range []string{"/caught.txt", "/after.txt"} {
		if _, err := os.Stat(r.cfg.Workspace + name); err == nil {
			t.Error("the script went on: " + name)
		}
	}
	if open, none := life.Connections(); len(open) != 0 || none.IsZero() {
		t.Errorf("%+v, %v", open, none)
	}
}

func TestTheLifeOfAPluginWithoutSockets(t *testing.T) {
	s, r := newWSServer(t), withSecrets(t, "")
	life := &Life{}
	r.live(context.Background(), s, "wait(0)", life)
	if open, none := life.Connections(); open != nil || !none.IsZero() {
		t.Errorf("%v, %v", open, none)
	}
	r.live(context.Background(), s, "ws_open(\"ws://127.0.0.1:1\")", life)
	if open, none := life.Connections(); open != nil || none.IsZero() {
		t.Errorf("one that could not connect: %v, %v", open, none)
	}
}

func TestWhereASecretMayGoOnASocket(t *testing.T) {
	r := withSecrets(t, twoSecrets)
	token := `let t = secret("token")` + "\n"
	for body, want := range map[string]string{
		`ws_send(1, json_stringify({"op": 2, "d": {"token": t}}))`:     "",
		`ws_open("wss://example.com", {"Authorization": "Bot " + t})`:  "",
		`let c = ws_open("wss://example.com", {"A": t})` + "\nprint c": "",
		`return ws_send(1, t)`:                               "",
		`ws_open("wss://example.com/?k=" + t)`:               "passed to ws_open",
		`ws_send(t, "x")`:                                    "passed to ws_send",
		`ws_read(1, t)`:                                      "passed to ws_read",
		`ws_close(1, t)`:                                     "passed to ws_close",
		"ws_send(1, \"x\")\nprint t":                         "printed",
		"ws_send(1, \"x\")\nreturn t":                        "returned",
		"ws_send(1, \"x\")\nemit(t)":                         "passed to emit",
		"ws_send(1, \"x\")\nlog_write(t)":                    "passed to log_write",
		"ws_send(1, \"x\")\nhttp_request(\"GET\", t)":        "passed to http_request",
		"ws_send(1, \"x\")\nhttp_request(\"GET\", \"u\", t)": "",
	} {
		use := r.plugin(token + body).Secrets()
		if got := strings.Join(use.Warnings, "\n"); want == "" && got != "" || !strings.Contains(got, want) || !slices.Equal(use.Names, []string{"token"}) {
			t.Errorf("%s: %v %q, want %q", body, use.Names, got, want)
		}
	}
	// A function of the plugin's own, or of a library, is not igor's.
	own := "return t\nendfunction\nfunction ws_send(a, b)\nprint b"
	if got := r.plugin("ws_send(1, secret(\"token\"))\n" + strings.TrimPrefix(own, "return t\n")).Secrets().Warnings; len(got) == 0 {
		t.Error("no warning for its own ws_send")
	}
	// Without websockets, nobody is told of them.
	if got := strings.Join(r.plugin(token+"print t").Secrets().Warnings, ""); got == "" || strings.Contains(got, "ws_") {
		t.Errorf("%q", got)
	}
	r.put("plugins/lib/chat.bas", "function say(c, text)\nws_send(c, text)\nendfunction\n")
	r.put("plugins/p.bas", "import \"chat\"\nfunction manifest()\nreturn {\"description\": \"P.\"}\nendfunction\nfunction run(args)\nsay(1, secret(\"token\"))\nendfunction\n")
	r.Reload()
	if tool, ok := r.Lookup("p"); !ok || len(tool.Secrets().Warnings) != 0 {
		t.Errorf("through a library: %+v, %v", tool, r.Errors())
	}
}

// What a service sends back does not give a secret away, wherever the script puts it.
func TestASecretThatComesBack(t *testing.T) {
	s, r := newWSServer(t), withSecrets(t, twoSecrets)
	back := `let c = ws_open(WS)` + "\nws_send(c, \"<\" + secret(\"token\") + \">\")\nlet got = ws_read(c, 10)[\"text\"]\n"
	var events []Event
	r.OnEmit(func(_ context.Context, e Event) (Verdict, error) {
		events = append(events, e)
		return Verdict{Accepted: true}, nil
	})
	got, err := r.live(context.Background(), s, back+"emit({\"text\": got, \"id\": got, \"data\": [got, {\"k\": json_stringify(got)}]})\nlog_write(got)\nprint got\nreturn {\"a\": got}", &Life{})
	if err != nil || got != "{\n  \"a\": \"<[secret token]>\"\n}" && !strings.Contains(got, "[secret token]") || strings.Contains(got, "Value") {
		t.Errorf("returned %s, %v", got, err)
	}
	if len(events) != 1 || events[0].Text != "<[secret token]>" || events[0].ID != events[0].Text || strings.Contains(string(events[0].Data), "Value") || strings.Count(string(events[0].Data), "[secret token]") != 2 {
		t.Errorf("events %+v %s", events, events[0].Data)
	}
	if log, _ := pluginlog.Read(r.cfg.PluginLogDir(), "p"); strings.Count(log, "<[secret token]>") != 2 || strings.Contains(log, "Value") {
		t.Errorf("log %s", log)
	}
	if _, err := r.live(context.Background(), s, back+"error(got)", &Life{}); err == nil || !strings.Contains(err.Error(), "<[secret token]>") || strings.Contains(err.Error(), "Value") {
		t.Errorf("error %v", err)
	}
	if _, err := r.live(context.Background(), s, back+"file_write(\"a.txt\", got)", &Life{}); err == nil || !strings.Contains(err.Error(), "Nothing was written") {
		t.Errorf("a file: %v", err)
	}
	if _, err := os.Stat(r.cfg.Workspace + "/a.txt"); err == nil {
		t.Error("there is a file")
	}
}
