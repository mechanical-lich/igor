package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/secrets"
)

// A websocket connection goes where a web request could go, and is checked by the same
// code: its address is turned into that of the request which opens it, wss into https and
// ws into http. What is sent on it later is checked against that address as well.
//
// The functions for scripts are in package plugin, as only a thread has them.

const (
	// closeWait is how long the other side has to answer a close. The close itself is
	// sent at once, so nothing is lost by not waiting longer.
	closeWait = time.Second
	// maxQueued is how many messages are kept that the script has not read. There is
	// also a limit on their size, which is that of one message.
	maxQueued = 1000
)

// Close codes that igor itself gives. The first two are never sent: they stand for a close
// without a code, and for none at all.
const (
	codeNone      = 1005
	codeLost      = 1006
	codeNotText   = 1003
	codeBadText   = 1007
	codeTooLarge  = 1009
	CodeDone      = 1000 // what a script closes with if it does not say
	CodeRestarted = 1012 // what igor closes with when a script has ended; see Life in package plugin
)

// SendableCode reports whether a connection can be closed with a code.
func SendableCode(code int) bool { return wireSendable(code) }

// Socket is an open websocket connection.
type Socket struct {
	Host  string // with its port, unless that is the usual one
	Since time.Time

	sb   *Sandbox
	at   *url.URL // as an http or https address
	conn wire

	drop    context.CancelFunc // ends the reading, and the connection with it
	leaving chan struct{}      // closed when igor closes it
	leave   sync.Once
	over    chan struct{} // closed when nothing more is read
	news    chan struct{} // gets one when there is something for Read
	room    chan struct{} // gets one when something was taken from the queue

	mu     sync.Mutex
	queue  []string
	queued int64 // bytes in it
	last   time.Time
	end    *SocketClosed
}

// SocketClosed is how a connection ended.
type SocketClosed struct {
	Code   int
	Reason string
}

// SocketRead is what Read came back with: a message, unless one of the others is set.
type SocketRead struct {
	Text     string
	TimedOut bool
	Closed   *SocketClosed
}

// newSocketClients returns the clients that open connections, for wss and for ws.
func newSocketClients(cfg config.HTTP) (secure, plain *http.Client) {
	// Every later message is checked against the address that the script gave, so the
	// connection has to be to that one. Following a redirect would make it another.
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	onlyPrivate := func(addr netip.Addr) error {
		if !cfg.AllowPrivate || !secrets.IsPrivate(addr) {
			return fmt.Errorf("refusing a ws connection to %s, which is not a private address; use wss", addr)
		}
		return nil
	}
	return &http.Client{Transport: newTransport(cfg, publicOnly(cfg)), CheckRedirect: stay},
		&http.Client{Transport: newTransport(cfg, onlyPrivate), CheckRedirect: stay}
}

// socketAddress checks an address and returns that of the request that opens it.
func (s *Sandbox) socketAddress(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("invalid address: %v", err)
	}
	switch u.Scheme {
	case "wss":
		u.Scheme = "https"
	case "ws":
		if !s.httpCfg.AllowPrivate {
			return nil, errors.New("a ws connection is not encrypted, so it is only for private addresses, and only if the user has turned http.allow_private on; use wss")
		}
		u.Scheme = "http"
	default:
		return nil, fmt.Errorf("the address of a websocket begins with wss://, got %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("the address has no host")
	}
	u.Fragment, u.RawFragment = "", ""
	return u, checkURL(s.httpCfg, u)
}

// OpenSocket opens a websocket connection. ctx is only for opening it; the caller has to
// call Close. headers may be nil.
func (s *Sandbox) OpenSocket(ctx context.Context, address string, headers map[string]any) (*Socket, error) {
	u, err := s.socketAddress(address)
	if err != nil {
		return nil, err
	}
	sent := append(spellings(address), spellings(u.String())...)
	header := http.Header{"User-Agent": {"igor"}}
	var protocols []string
	for name, given := range headers {
		value := fmt.Sprint(given)
		sent = append(sent, name, value)
		switch key := http.CanonicalHeaderKey(name); {
		case key == "Sec-Websocket-Protocol":
			for one := range strings.SplitSeq(value, ",") {
				protocols = append(protocols, strings.TrimSpace(one))
			}
		case key == "Connection", key == "Upgrade", strings.HasPrefix(key, "Sec-Websocket-"):
			return nil, fmt.Errorf("the header %s is for igor to set; leave it out", key)
		default:
			header.Set(name, value)
		}
	}
	if err := checkCarried(s.httpCfg, u, s.secrets.Find(sent...)); err != nil {
		return nil, err
	}

	client := s.secureSockets
	if u.Scheme == "http" {
		client = s.plainSockets
	}
	limit := time.Duration(s.httpCfg.TimeoutSeconds) * time.Second
	opening, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	conn, answer, err := dialWire(opening, client, u.String(), header, protocols, s.httpCfg.MaxBodyBytes)
	switch {
	case ctx.Err() != nil:
		if err == nil {
			conn.CloseNow()
		}
		return nil, ctx.Err()
	case answer != nil && answer.StatusCode >= 300 && answer.StatusCode < 400:
		where := "another address"
		if to, err := answer.Location(); err == nil {
			where = secrets.Place(to)
		}
		return nil, fmt.Errorf("the server answered with a redirect (status %d) to %s, which igor does not follow for a websocket", answer.StatusCode, where)
	case answer != nil:
		return nil, fmt.Errorf("the server did not open a websocket, but answered with status %d", answer.StatusCode)
	case err != nil && opening.Err() != nil:
		return nil, fmt.Errorf("the connection could not be opened within %s", limit)
	case err != nil:
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err // drop the address, which the script knows
		}
		return nil, fmt.Errorf("the connection could not be opened: %v", err)
	}

	reading, drop := context.WithCancel(context.Background())
	w := &Socket{
		Host: secrets.Place(u), Since: time.Now(), sb: s, at: u, conn: conn, drop: drop,
		leaving: make(chan struct{}), over: make(chan struct{}), news: make(chan struct{}, 1), room: make(chan struct{}, 1),
	}
	go w.receive(reading)
	return w, nil
}

// receive reads for as long as the connection lasts. It has to be apart from Read: a
// read that is given up takes the connection with it, and pings have to be answered while
// the script does something else.
func (w *Socket) receive(ctx context.Context) {
	defer close(w.over)
	for {
		data, isText, err := w.conn.Read(ctx)
		var closed wireClosed
		switch {
		case errors.As(err, &closed):
			w.ended(closed.code, closed.reason)
			return
		case errors.Is(err, errWireTooBig):
			w.ended(codeTooLarge, fmt.Sprintf("igor closed the connection, because a message was larger than %d bytes, which is http.max_body_bytes in the config", w.sb.httpCfg.MaxBodyBytes))
			w.conn.CloseNow()
			return
		case err != nil:
			w.ended(codeLost, "the connection was lost: "+err.Error())
			w.conn.CloseNow()
			return
		case !isText:
			w.ended(codeNotText, "igor closed the connection, because a binary message came, and it takes only text")
			w.conn.Close(codeNotText, "only text messages are accepted")
			return
		case !utf8.Valid(data):
			w.ended(codeBadText, "igor closed the connection, because a message was not valid UTF-8")
			w.conn.Close(codeBadText, "not valid UTF-8")
			return
		}
		if !w.add(string(data)) {
			return
		}
	}
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// add puts a message in the queue, and waits while that is full. The other side then
// cannot send more either. It returns false if the connection is being closed.
func (w *Socket) add(text string) bool {
	w.mu.Lock()
	w.queue, w.queued, w.last = append(w.queue, text), w.queued+int64(len(text)), time.Now()
	w.mu.Unlock()
	signal(w.news)
	for {
		w.mu.Lock()
		full := len(w.queue) >= maxQueued || w.queued >= w.sb.httpCfg.MaxBodyBytes
		w.mu.Unlock()
		if !full {
			return true
		}
		select {
		case <-w.room:
		case <-w.leaving:
			return false
		}
	}
}

func (w *Socket) ended(code int, reason string) {
	w.mu.Lock()
	w.end = &SocketClosed{code, reason}
	w.mu.Unlock()
	signal(w.news)
}

// take returns what there is for the script, if anything. What came before a close is
// read before it.
func (w *Socket) take() (got SocketRead, there bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.queue) > 0 {
		got.Text = w.queue[0]
		w.queue[0] = "" // or its memory is kept
		w.queue, w.queued = w.queue[1:], w.queued-int64(len(got.Text))
		signal(w.room)
		return got, true
	}
	return SocketRead{Closed: w.end}, w.end != nil
}

// Read waits for the next message, for as long as most. The error is that of ctx.
func (w *Socket) Read(ctx context.Context, most time.Duration) (SocketRead, error) {
	timer := time.NewTimer(most)
	defer timer.Stop()
	for late := false; ; {
		if err := ctx.Err(); err != nil {
			return SocketRead{}, err
		}
		if got, there := w.take(); there {
			return got, nil
		}
		if late {
			return SocketRead{TimedOut: true}, nil
		}
		select {
		case <-w.news:
		case <-timer.C:
			late = true
		case <-ctx.Done():
		}
	}
}

// Send sends a text message. It returns false if the connection is not open any more, for
// which Read has the reason. An error is for a message that may not be sent at all.
func (w *Socket) Send(ctx context.Context, text string) (bool, error) {
	if most := w.sb.httpCfg.MaxBodyBytes; int64(len(text)) > most {
		return false, fmt.Errorf("the message is %d bytes long, and the most is %d, which is http.max_body_bytes in the config", len(text), most)
	}
	if !utf8.ValidString(text) {
		return false, errors.New("the message is not valid UTF-8 text")
	}
	if err := checkCarried(w.sb.httpCfg, w.at, w.sb.secrets.Find(text)); err != nil {
		return false, err
	}
	if !w.Open() {
		return false, nil
	}
	sending, cancel := context.WithTimeout(ctx, time.Duration(w.sb.httpCfg.TimeoutSeconds)*time.Second)
	defer cancel()
	err := w.conn.Write(sending, text)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err == nil {
		return true, nil
	}
	// The other side may have said why it closed the connection. If so, that is about
	// to be read, and must not be lost.
	select {
	case <-w.over:
	case <-time.After(closeWait):
		w.drop()
		w.conn.CloseNow()
	}
	return false, nil
}

// Open reports whether the connection is open, as far as igor knows.
func (w *Socket) Open() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.end == nil
}

// LastMessage is when the latest message came, or zero.
func (w *Socket) LastMessage() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last
}

// Close closes the connection. It tells the other side, and returns when that has
// answered or closeWait is over.
func (w *Socket) Close(code int) {
	w.leave.Do(func() {
		close(w.leaving)
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			w.conn.Close(code, "")
			w.drop()
		}()
		select {
		case <-closed:
		case <-time.After(closeWait):
			w.drop()
		}
	})
}
