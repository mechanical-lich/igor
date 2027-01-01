package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mechanical-lich/igor/internal/tasks"
)

const gatewayToken = "tok-abcdefgh12345678"

// gateway is a service that speaks the protocol of the example in docs/threads.md. Each
// session has its events, with numbers, and can be resumed on another connection.
type gateway struct {
	*httptest.Server
	t *testing.T

	mu       sync.Mutex
	sessions map[string][]map[string]any
	session  string // the latest
	conn     *websocket.Conn
	conns    int
	mute     bool // whether heartbeats go unanswered
	heard    []string
	closes   []int // what the other side closed with
}

func newGateway(t *testing.T) *gateway {
	g := &gateway{t: t, sessions: map[string][]map[string]any{}}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.Close)
	return g
}

func (g *gateway) address() string { return "ws" + strings.TrimPrefix(g.URL, "http") }

func (g *gateway) write(c *websocket.Conn, v any) {
	data, _ := json.Marshal(v)
	c.Write(context.Background(), websocket.MessageText, data)
}

func (g *gateway) serve(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	g.mu.Lock()
	g.conns++
	g.mu.Unlock()
	g.write(c, map[string]any{"op": "hello", "beat": 1})
	for {
		_, data, err := c.Read(context.Background())
		if err != nil {
			g.mu.Lock()
			if g.conn == c {
				g.conn = nil
			}
			g.closes = append(g.closes, int(websocket.CloseStatus(err)))
			g.mu.Unlock()
			return
		}
		var msg struct {
			Op, Token, Session string
			Seq                int
		}
		json.Unmarshal(data, &msg)
		g.mu.Lock()
		said := msg.Op
		if msg.Op == "resume" {
			said = fmt.Sprintf("resume %s %d at %s", msg.Session, msg.Seq, r.URL.Path)
		}
		if msg.Op != "beat" {
			g.heard = append(g.heard, said)
		}
		switch {
		case msg.Op == "beat":
			if !g.mute {
				g.write(c, map[string]any{"op": "beat_ok"})
			}
		case msg.Token != gatewayToken:
			g.mu.Unlock()
			c.Close(4004, "bad token "+msg.Token)
			return
		case msg.Op == "identify":
			g.session = fmt.Sprintf("s%d", len(g.sessions)+1)
			g.sessions[g.session] = nil
			g.conn = c
			g.add("ready", map[string]any{"session": g.session, "resume_at": g.address() + "/resume"})
		case msg.Op == "resume":
			g.conn = c
			for _, e := range g.sessions[msg.Session] {
				if e["seq"].(int) >= msg.Seq { // the last one again, which services may do
					g.write(c, e)
				}
			}
			g.add("resumed", nil)
		}
		g.mu.Unlock()
	}
}

// add is a new event. Call it with mu held.
func (g *gateway) add(kind string, data any) {
	e := map[string]any{"op": "event", "seq": len(g.sessions[g.session]) + 1, "kind": kind, "data": data}
	g.sessions[g.session] = append(g.sessions[g.session], e)
	if g.conn != nil {
		g.write(g.conn, e)
	}
}

func (g *gateway) message(text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.add("message", map[string]any{"from": "ada", "text": text})
}

// end has the service do something with the connection that ends it.
func (g *gateway) end(how func(c *websocket.Conn)) {
	g.t.Helper()
	g.mu.Lock()
	c := g.conn
	g.conn = nil // what happens from now on is missed
	g.mu.Unlock()
	if c == nil {
		g.t.Fatal("nobody is connected")
	}
	how(c)
}

func (g *gateway) state() (connected bool, heard []string, closes []int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.conn != nil, slices.Clone(g.heard), slices.Clone(g.closes)
}

func (g *gateway) silent(mute bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mute = mute
}

// example returns the code of a plugin in the page about threads.
func example(t *testing.T, name string) string {
	t.Helper()
	page, err := os.ReadFile("../../docs/threads.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(page), "\n`workspace/plugins/"+name+".bas`:\n\n```basic\n")
	code, _, ended := strings.Cut(rest, "```")
	if !found || !ended {
		t.Fatalf("%s is not in the page", name)
	}
	return code
}

// notAnywhere fails if a text is in any file of the home folder but the one with the
// secrets, or in what the server said.
func (r *rig) notAnywhere(text string) {
	r.t.Helper()
	filepath.WalkDir(r.cfg.Home, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && path != r.cfg.SecretsPath() {
			if data, _ := os.ReadFile(path); strings.Contains(string(data), text) {
				r.t.Errorf("%q is in %s", text, path)
			}
		}
		return nil
	})
	if r.heard(text) {
		r.t.Errorf("the server said %q", text)
	}
}

// The example in the documentation, word for word, with a service that does to it what
// such services do.
func TestTheExampleOfAConnectionInTheDocs(t *testing.T) {
	g := newGateway(t)
	r, srv := threadRig(t, continuousThread("listen_gateway", `, "args": {"address": "`+g.address()+`", "pause": 0.01}, "max_per_hour": 1000`), nil)
	host := strings.TrimPrefix(g.URL, "http://")
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"gateway_token": {"value": "`+gatewayToken+`", "hosts": ["`+host+`"]}}`), 0o600)
	r.write("plugins/listen_gateway.bas", example(t, "listen_gateway"))
	questions := r.approve("feed")
	if len(questions) != 2 || strings.Contains(strings.Join(questions, ""), "WARNING") || !strings.Contains(questions[1], host) {
		t.Fatalf("asked %q", questions)
	}
	connected := func() bool { is, _, _ := g.state(); return is }
	r.stepUntil("it is connected", connected)

	var want []string
	sent := func(more ...string) {
		t.Helper()
		for _, text := range more {
			want = append(want, "ada: "+text)
		}
		r.stepUntil("sent "+strings.Join(more, ", "), func() bool {
			return len(srv.all()) >= len(want) && len(r.thread("feed").State.Pending) == 0
		})
		if got := eventTexts(srv); got != strings.Join(want, "|") {
			t.Fatalf("sent %q, want %q", got, want)
		}
	}
	g.message("one")
	g.message("two")
	sent("one", "two")

	// It is asked to connect again, and something happens meanwhile.
	g.end(func(c *websocket.Conn) { g.write(c, map[string]any{"op": "reconnect"}) })
	g.message("while away")
	r.stepUntil("it is back", connected)
	g.message("three")
	sent("while away", "three")

	// Closed with a code that means to resume, and with one that means to start over.
	g.end(func(c *websocket.Conn) { c.Close(4000, "try again") })
	g.message("while closed")
	r.stepUntil("it is back", connected)
	sent("while closed")
	g.end(func(c *websocket.Conn) { c.Close(4009, "the session is over") })
	r.stepUntil("it has a new session", connected)
	g.message("four") // has a number that one of the first session had
	sent("four")

	// Cut off without a word.
	g.end(func(c *websocket.Conn) { c.CloseNow() })
	g.message("while cut off")
	r.stepUntil("it is back", connected)
	sent("while cut off")

	// Messages keep coming, and heartbeats are sent all the same. Then they go unanswered.
	_, _, before := g.state()
	g.silent(true)
	missed := func() bool { _, _, closes := g.state(); return len(closes) > len(before) }
	for n := 0; !missed(); n++ {
		if n == 200 {
			t.Fatal("it does not miss the answers")
		}
		g.message(fmt.Sprint("busy ", n))
		want = append(want, fmt.Sprint("ada: busy ", n))
		r.Step(context.Background())
		time.Sleep(50 * time.Millisecond)
	}
	g.silent(false)
	r.stepUntil("it is back", connected)
	g.message("five")
	sent("five")
	if _, _, closes := g.state(); !slices.Equal(closes[len(before):], []int{4000}) {
		t.Errorf("it closed with %v, after %v", closes[len(before):], before)
	}

	// igor-server is restarted. The session goes on.
	began := time.Now()
	r.stopThreads()
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("stopping took %s", took)
	}
	r.stepUntilClosed(g, 1012)
	g.message("while stopped")
	r = r.restarted()
	defer func() { r.stopThreads() }()
	r.stepUntil("it is back", connected)
	sent("while stopped")

	// The service gives the token back.
	g.message("your token is " + gatewayToken)
	r.stepUntil("it is sent", func() bool { return len(srv.all()) == len(want)+1 })
	if got := srv.all()[len(want)]["text"]; got != "ada: your token is [secret gateway_token]" {
		t.Errorf("sent %q", got)
	}

	// Whom it said it was: once for each session, and else to resume.
	_, heard, _ := g.state()
	identified := 0
	for _, h := range heard {
		if h == "identify" {
			identified++
		} else if !strings.HasPrefix(h, "resume s") || !strings.HasSuffix(h, " at /resume") {
			t.Errorf("heard %q", h)
		}
	}
	if identified != 2 || len(heard) != 7 {
		t.Errorf("heard %q", heard)
	}
	th := r.thread("feed")
	if th.Main.Paused || th.State.LastEnd != "" || th.State.Dropped != 0 {
		t.Errorf("it had trouble: %+v", th.State)
	}
	r.notAnywhere(gatewayToken)
}

// stepUntilClosed waits until the service has heard of a close, and checks its code.
func (r *rig) stepUntilClosed(g *gateway, code int) {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if connected, _, closes := g.state(); !connected {
			if got := closes[len(closes)-1]; got != code {
				r.t.Errorf("closed with %d, want %d", got, code)
			}
			return
		}
		if time.Now().After(end) {
			r.t.Fatal("the connection was not closed")
		}
	}
}

func TestTheExampleWithATokenThatIsNotAccepted(t *testing.T) {
	g := newGateway(t)
	r, _ := threadRig(t, continuousThread("listen_gateway", `, "args": {"address": "`+g.address()+`"}`), nil)
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"gateway_token": {"value": "another-token-1234"}}`), 0o600)
	r.write("plugins/listen_gateway.bas", example(t, "listen_gateway"))
	r.approve("feed")
	r.stepUntil("it ended", func() bool { return r.thread("feed").State.Life == tasks.Restarting })
	if why := r.thread("feed").State.LastEnd; !strings.Contains(why, "does not accept the token") {
		t.Errorf("it ended with %q", why)
	}
	log, _ := os.ReadFile(filepath.Join(r.cfg.PluginLogDir(), "listen_gateway.log"))
	if !strings.Contains(string(log), "Closed: 4004 bad token [secret gateway_token]") {
		t.Errorf("log:\n%s", log)
	}
	r.notAnywhere("another-token-1234")
}

func TestTheConnectionsOfAThreadInTheLists(t *testing.T) {
	g := newGateway(t)
	r, _ := threadRig(t, continuousThread("link", ""), nil)
	r.store.SetServerCheck(func() bool { return true })
	r.write("plugins/link.bas", source("link", `    file_append("starts.txt", "x")
    let c = ws_open("`+g.address()+`")
    while true
        let got = ws_read(c, 0.01)
        if file_exists("close.txt") then ws_close(c, 4000)
        if file_exists("fail.txt") then error("oh")
        if file_exists("close.txt") then wait(3600)
    wend`))
	r.approve("feed")
	host := strings.TrimPrefix(g.URL, "http://")
	r.stepUntil("a message came", func() bool {
		c := r.thread("feed").State.Connections
		return len(c) == 1 && !c[0].LastMessage.IsZero()
	})
	r.store.SetClock(time.Now) // that of the connection
	since := r.thread("feed").State.Connections[0]
	want := "connected to " + host + " since " + r.store.Show(since.Since) + ", last message " + r.store.Show(since.LastMessage)
	if list := r.store.Listing(); !strings.Contains(list, "\n  feed is "+want+"\n") {
		t.Errorf("listing:\n%s", list)
	}
	if text := r.details(r.thread("feed").Main.ID); !strings.Contains(text, "\nWebsocket: "+want+"\n") {
		t.Errorf("details:\n%s", text)
	}
	r.store.SetServerCheck(func() bool { return false })
	if strings.Contains(r.store.Listing(), "connected") {
		t.Errorf("without a server:\n%s", r.store.Listing())
	}
	r.store.SetServerCheck(func() bool { return true })
	r.lockClock()

	// The plugin fails, and is started again. Each run has its own connection.
	r.write("fail.txt", "x")
	r.stepUntil("it ended", func() bool { return r.thread("feed").State.Life == tasks.Restarting })
	r.closedLast(g, 1012)
	if state := r.thread("feed").State; len(state.Connections) != 0 || strings.Contains(r.store.Listing(), "connected") {
		t.Errorf("%+v", state)
	}
	os.Remove(filepath.Join(r.cfg.Workspace, "fail.txt"))
	r.pass(5 * time.Second)
	r.stepUntil("it is connected again", func() bool { return len(r.thread("feed").State.Connections) == 1 })
	if r.read("starts.txt") != "xx" {
		t.Errorf("starts: %s", r.read("starts.txt"))
	}

	// It closes the connection itself.
	r.write("close.txt", "x")
	r.stepUntil("it is not connected", func() bool { return !r.thread("feed").State.NotConnected.IsZero() })
	r.closedLast(g, 4000)
	if list := r.store.Listing(); !strings.Contains(list, "\n  feed is not connected since ") {
		t.Errorf("listing:\n%s", list)
	}

	// Its code is changed.
	os.Remove(filepath.Join(r.cfg.Workspace, "close.txt"))
	r.store.StopThread("feed")
	r.stepUntil("it stops", func() bool { return r.thread("feed").State.Life == tasks.NotRunning })
	r.approve("feed")
	r.stepUntil("it is connected", func() bool { return len(r.thread("feed").State.Connections) == 1 })
	r.write("plugins/link.bas", r.read("plugins/link.bas")+"\n' changed\n")
	r.stepUntil("it is stopped", func() bool { return r.thread("feed").Main.Paused && r.threads.all[0].run == nil })
	r.closedLast(g, 1012)
}

// closedLast waits until the service has heard of as many closes as it had connections, and
// checks the code of the last.
func (r *rig) closedLast(g *gateway, code int) {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		g.mu.Lock()
		conns, closes := g.conns, slices.Clone(g.closes)
		g.mu.Unlock()
		if len(closes) == conns {
			if got := closes[len(closes)-1]; got != code {
				r.t.Errorf("closed with %d, want %d", got, code)
			}
			return
		}
	}
	r.t.Error("a connection was not closed")
}
