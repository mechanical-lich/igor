package sandbox

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mechanical-lich/igor/internal/config"
)

// socketServer accepts websockets and hands each to do.
func socketServer(t *testing.T, secure bool, do func(c *websocket.Conn, r *http.Request)) *httptest.Server {
	t.Helper()
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"chat"}})
		if err != nil {
			return
		}
		defer c.CloseNow()
		do(c, r)
	})
	srv := httptest.NewUnstartedServer(serve)
	if secure {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return srv
}

// wsOf is the address of a server for a websocket.
func wsOf(address string) string { return "ws" + strings.TrimPrefix(address, "http") }

// echo sends back what it gets.
func echo(c *websocket.Conn, _ *http.Request) {
	for {
		kind, data, err := c.Read(context.Background())
		if err != nil || c.Write(context.Background(), kind, data) != nil {
			return
		}
	}
}

// socketRig is a sandbox that trusts these servers, with a secret that may go to the first.
func socketRig(t *testing.T, edit func(*config.Config), servers ...*httptest.Server) *Sandbox {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	cfg.HTTP.AllowPrivate = true
	if edit != nil {
		edit(&cfg)
	}
	host := "gateway.example.com"
	roots := x509.NewCertPool()
	for n, srv := range servers {
		if u, _ := url.Parse(srv.URL); n == 0 {
			host = u.Host
		}
		if srv.Certificate() != nil {
			roots.AddCert(srv.Certificate())
		}
	}
	os.WriteFile(cfg.SecretsPath(), []byte(`{
		"token": {"value": "`+key+`", "hosts": ["`+host+`"]},
		"kept": {"value": "never-sent-1", "send": false},
		"anywhere": {"value": "goes-anywhere"}}`), 0o600)
	sb, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	sb.secureSockets.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
	return sb
}

func open(t *testing.T, sb *Sandbox, address string, headers map[string]any) *Socket {
	t.Helper()
	w, err := sb.OpenSocket(context.Background(), address, headers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close(CodeDone) })
	return w
}

func TestSocketOverTLS(t *testing.T) {
	var got *http.Request
	srv := socketServer(t, true, func(c *websocket.Conn, r *http.Request) { got = r; echo(c, r) })
	sb := socketRig(t, nil, srv)
	w := open(t, sb, "wss"+strings.TrimPrefix(srv.URL, "https")+"/live?v=1#x", map[string]any{"X-Key": key, "Sec-WebSocket-Protocol": "other, chat"})
	if sent, err := w.Send(context.Background(), `{"token": "`+key+`"}`); !sent || err != nil {
		t.Fatalf("%v, %v", sent, err)
	}
	if read, err := w.Read(context.Background(), 10*time.Second); err != nil || read.Text != `{"token": "`+key+`"}` || read.Closed != nil || read.TimedOut {
		t.Errorf("%+v, %v", read, err)
	}
	if got.Header.Get("X-Key") != key || got.Header.Get("User-Agent") != "igor" || got.URL.RequestURI() != "/live?v=1" || w.Host != strings.TrimPrefix(srv.URL, "https://") {
		t.Errorf("asked with %v %v, host %s", got.URL, got.Header, w.Host)
	}
}

func TestWhereASocketMayGo(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	secure := httptest.NewTLSServer(srv.Config.Handler)
	defer secure.Close()
	public := func(cfg *config.Config) { cfg.HTTP.AllowPrivate = false }
	try := func(edit func(*config.Config), address string, headers map[string]any) error {
		t.Helper()
		w, err := socketRig(t, edit, srv, secure).OpenSocket(context.Background(), address, headers)
		if err == nil {
			w.Close(CodeDone)
		}
		return err
	}
	refused(t, "ws", try(public, wsOf(srv.URL), nil), "use wss")
	refused(t, "wss to a private address", try(public, "wss://"+secure.Listener.Addr().String(), nil), "refusing to connect to non-public address 127.0.0.1")
	refused(t, "a name of one", try(public, "wss"+strings.TrimPrefix(local(secure), "https"), nil), "refusing to connect to non-public address")
	// Refused before anything connects to it, so this does not use the network.
	refused(t, "ws to a public address", try(nil, "ws://192.0.2.1", nil), "not a private address; use wss")
	refused(t, "off the list of hosts", try(func(cfg *config.Config) { cfg.HTTP.AllowHosts = []string{"example.com"} }, wsOf(srv.URL), nil), "not in the allowed hosts list")
	refused(t, "https", try(nil, secure.URL, nil), `begins with wss://, got "https"`)
	refused(t, "no address", try(nil, "", nil), "begins with wss://")
	refused(t, "no host", try(nil, "wss:///x", nil), "no host")
	refused(t, "a password", try(nil, "wss://a:b@example.com", nil), "embedded credentials")
	refused(t, "a header of the protocol", try(nil, wsOf(srv.URL), map[string]any{"sec-websocket-key": "x"}), "for igor to set")
	if hits != 0 {
		t.Errorf("%d requests were made", hits)
	}
	refused(t, "no websocket", try(nil, wsOf(srv.URL), nil), "answered with status 200")
	if hits != 1 {
		t.Errorf("%d requests were made", hits)
	}
	// What the user has set as a proxy is not used.
	t.Setenv("HTTP_PROXY", srv.URL)
	t.Setenv("HTTPS_PROXY", srv.URL)
	if sb := socketRig(t, nil); sb.secureSockets.Transport.(*http.Transport).Proxy != nil || sb.plainSockets.Transport.(*http.Transport).Proxy != nil {
		t.Error("there is a proxy")
	}
}

func TestASocketDoesNotFollowRedirects(t *testing.T) {
	hits := 0
	target := socketServer(t, false, func(c *websocket.Conn, r *http.Request) { hits++ })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/?x=private", http.StatusFound)
	}))
	defer srv.Close()
	_, err := socketRig(t, nil, srv).OpenSocket(context.Background(), wsOf(srv.URL), nil)
	refused(t, "a redirect", err, "redirect (status 302) to "+strings.TrimPrefix(target.URL, "http://")+", which igor does not follow")
	if hits != 0 || strings.Contains(err.Error(), "private") {
		t.Errorf("%d, %v", hits, err)
	}
}

func TestOpeningTakesTooLong(t *testing.T) {
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hold }))
	defer srv.Close()
	defer close(hold)
	sb := socketRig(t, func(cfg *config.Config) { cfg.HTTP.TimeoutSeconds = 1 }, srv)
	began := time.Now()
	_, err := sb.OpenSocket(context.Background(), wsOf(srv.URL), nil)
	if took := time.Since(began); err == nil || took < 900*time.Millisecond || took > 5*time.Second {
		t.Errorf("%v after %s", err, took)
	}
	ctx, stop := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, stop)
	began = time.Now()
	if _, err = sb.OpenSocket(ctx, wsOf(srv.URL), nil); err != context.Canceled || time.Since(began) > 500*time.Millisecond {
		t.Errorf("stopped: %v after %s", err, time.Since(began))
	}
}

func TestSecretsOnASocket(t *testing.T) {
	got := make(chan string, 10)
	srv := socketServer(t, false, func(c *websocket.Conn, r *http.Request) {
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			got <- string(data)
		}
	})
	sb := socketRig(t, nil, srv)
	listed := open(t, sb, wsOf(srv.URL), map[string]any{"Authorization": "Bearer " + key})
	elsewhere := open(t, sb, wsOf(local(srv)), nil)
	send := func(w *Socket, text string) error { _, err := w.Send(context.Background(), text); return err }

	if err := send(listed, "x "+key); err != nil || <-got != "x "+key {
		t.Errorf("to a host on the list: %v", err)
	}
	for what, text := range map[string]string{
		"as it is": "x " + key, "in base64": base64.StdEncoding.EncodeToString([]byte(key)), "encoded": url.QueryEscape(key),
	} {
		refused(t, what, send(elsewhere, text), "may not be sent to localhost")
	}
	refused(t, "one never to be sent", send(listed, "never-sent-1"), `"send": false`)
	if err := send(elsewhere, "goes-anywhere"); err != nil || <-got != "goes-anywhere" {
		t.Errorf("one with no hosts: %v", err)
	}
	for what, c := range map[string]struct {
		address string
		headers map[string]any
		want    string
	}{
		"a header":             {wsOf(local(srv)), map[string]any{"X": key}, "may not be sent to localhost"},
		"the address":          {wsOf(local(srv)) + "/?k=" + url.QueryEscape(key), nil, "may not be sent to localhost"},
		"a protocol":           {wsOf(local(srv)), map[string]any{"Sec-WebSocket-Protocol": "goes, never-sent-1"}, `"send": false`},
		"the usual port":       {wsOf("http://127.0.0.1"), map[string]any{"X": key}, "may not be sent to 127.0.0.1. It"},
		"one never to be sent": {wsOf(srv.URL), map[string]any{"X": "never-sent-1"}, `"send": false`},
	} {
		_, err := sb.OpenSocket(context.Background(), c.address, c.headers)
		refused(t, what, err, c.want)
	}
	if len(got) != 0 {
		t.Errorf("sent %q", <-got)
	}

	// wss has the port that https has.
	sb = socketRig(t, nil)
	u, _ := sb.socketAddress("wss://gateway.example.com:443/x")
	if err := checkCarried(sb.httpCfg, u, sb.secrets.Find(key)); err != nil {
		t.Errorf("port 443: %v", err)
	}
	u, _ = sb.socketAddress("wss://gateway.example.com:8443/x")
	refused(t, "port 8443", checkCarried(sb.httpCfg, u, sb.secrets.Find(key)), "may not be sent to gateway.example.com:8443")
}

func TestMessagesThatASocketRefuses(t *testing.T) {
	small := func(cfg *config.Config) { cfg.HTTP.MaxBodyBytes = 100 }
	for what, c := range map[string]struct {
		kind websocket.MessageType
		text string
		code int
		want string
	}{
		"too large":  {websocket.MessageText, strings.Repeat("x", 101), 1009, "larger than 100 bytes"},
		"binary":     {websocket.MessageBinary, "x", 1003, "takes only text"},
		"not UTF-8":  {websocket.MessageText, "\xff", 1007, "not valid UTF-8"},
		"just right": {websocket.MessageText, strings.Repeat("x", 100), 0, ""},
	} {
		told := make(chan websocket.StatusCode, 1)
		srv := socketServer(t, false, func(s *websocket.Conn, _ *http.Request) {
			s.Write(context.Background(), websocket.MessageText, []byte("before"))
			s.Write(context.Background(), c.kind, []byte(c.text))
			_, _, err := s.Read(context.Background())
			told <- websocket.CloseStatus(err)
		})
		w := open(t, socketRig(t, small, srv), wsOf(srv.URL), nil)
		if got, err := w.Read(context.Background(), 10*time.Second); err != nil || got.Text != "before" {
			t.Errorf("%s: %+v, %v", what, got, err)
		}
		got, err := w.Read(context.Background(), 10*time.Second)
		if c.code == 0 {
			if got.Text != c.text || err != nil {
				t.Errorf("%s: %+v, %v", what, got, err)
			}
			_, err = w.Send(context.Background(), strings.Repeat("x", 101))
			refused(t, "sending one too large", err, "the most is 100")
			_, err = w.Send(context.Background(), "\xff")
			refused(t, "sending what is not text", err, "not valid UTF-8")
			continue
		}
		if err != nil || got.Closed == nil || got.Closed.Code != c.code || !strings.Contains(got.Closed.Reason, c.want) {
			t.Errorf("%s: %+v, %v", what, got.Closed, err)
		}
		if code := <-told; int(code) != c.code {
			t.Errorf("%s: the other side was told %d", what, code)
		}
	}
}

// Messages that the script does not read must not fill the memory, and none is lost.
func TestASlowReader(t *testing.T) {
	const all = 3000
	sent := make(chan struct{}, all)
	srv := socketServer(t, false, func(c *websocket.Conn, _ *http.Request) {
		for range all {
			if c.Write(context.Background(), websocket.MessageText, []byte("x")) != nil {
				return
			}
			sent <- struct{}{}
		}
		c.Close(4001, "that was all")
	})
	w := open(t, socketRig(t, nil, srv), wsOf(srv.URL), nil)
	for len(sent) < maxQueued {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	w.mu.Lock()
	if len(w.queue) > maxQueued {
		t.Errorf("%d are kept", len(w.queue))
	}
	w.mu.Unlock()
	for n := range all {
		if got, err := w.Read(context.Background(), 10*time.Second); err != nil || got.Text != "x" {
			t.Fatalf("%d: %+v, %v", n, got, err)
		}
	}
	if got, err := w.Read(context.Background(), 10*time.Second); err != nil || got.Closed == nil || *got.Closed != (SocketClosed{4001, "that was all"}) {
		t.Errorf("%+v, %v", got, err)
	}
}

// A service that does not answer a close, or anything, holds nothing up.
func TestClosingWhenNobodyAnswers(t *testing.T) {
	hold := make(chan struct{})
	srv := socketServer(t, false, func(*websocket.Conn, *http.Request) { <-hold })
	defer close(hold)
	w := open(t, socketRig(t, nil, srv), wsOf(srv.URL), nil)
	began := time.Now()
	w.Close(CodeDone)
	if took := time.Since(began); took > 3*closeWait {
		t.Errorf("it took %s", took)
	}
	select {
	case <-w.over:
	case <-time.After(10 * time.Second):
		t.Error("it is still read from")
	}
}

// A service may send a listener on to a host that nobody knows beforehand.
func TestAWildcardForASocket(t *testing.T) {
	home := ""
	sb := socketRig(t, func(cfg *config.Config) { home = cfg.Home })
	os.WriteFile(filepath.Join(home, "secrets.json"), []byte(`{"token": {"value": "`+key+`", "hosts": ["*.gateway.example.com"]}}`), 0o600)
	check := func(address string) error {
		u, err := sb.socketAddress(address)
		if err != nil {
			t.Fatal(err)
		}
		return checkCarried(sb.httpCfg, u, sb.secrets.Find(key))
	}
	if err := check("wss://us-east1-b.gateway.example.com/?v=10"); err != nil {
		t.Error(err)
	}
	refused(t, "the name itself", check("wss://gateway.example.com"), "It may be sent to: *.gateway.example.com")
	refused(t, "another", check("wss://gateway.example.com.evil.example"), "may not be sent to")
	refused(t, "another port", check("wss://a.gateway.example.com:8443"), "may not be sent to")
}
