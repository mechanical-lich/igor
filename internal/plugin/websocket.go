package plugin

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/mechanical-lich/igor/internal/sandbox"
)

// Websockets, for a plugin that stays connected to a service. Like wait(), they are known
// everywhere and work only in the plugin of a thread: a connection is of no use to one
// that has to finish soon. What a connection may do is checked in package sandbox.
//
//	ws_open(address [, headers])   a connection, as a number
//	ws_read(connection, seconds)   {"text", "timed_out", "closed", "code", "reason"}
//	ws_send(connection, text)      true, or false if the connection is not open any more
//	ws_close(connection [, code])
//
// ws_read returns a map that always has all of its keys. In this language a missing key
// is an error, and so is a misspelled one, while a comparison with a misspelled word is
// quietly false. That is why there is no single key that says what happened in a word.
// Neither did an empty text for "nothing came" do, as a message can be empty, nor an
// error for a close: its code would have to be picked out of a sentence.
//
// A close is told once. Reading on after it is an error, so that a loop that forgets to
// look does not run as fast as it can for ever. ws_send gives no error for a connection
// that is gone. So there is one place where a script learns of it, with the code.

// Names of these functions. A script can have one of its own.
const (
	OpenSocketFunc  = "ws_open"
	ReadSocketFunc  = "ws_read"
	SendSocketFunc  = "ws_send"
	CloseSocketFunc = "ws_close"
)

var socketFuncs = []string{OpenSocketFunc, ReadSocketFunc, SendSocketFunc, CloseSocketFunc}

// maxSockets is how many connections a thread can have at a time.
const maxSockets = 5

// sockets are the connections of one run of a plugin.
type sockets struct {
	mu    sync.Mutex
	given int // the latest number given to one
	open  map[int]*sandbox.Socket
	none  time.Time // since when none is open, if the plugin has tried to open one
}

// Connection is one that a thread has open.
type Connection struct {
	Host        string
	Since       time.Time
	LastMessage time.Time // or zero
}

// Connections returns those that are open. If there are none, but the plugin uses them,
// none is since when.
func (l *Life) Connections() (open []Connection, none time.Time) {
	s := &l.sockets
	s.mu.Lock()
	defer s.mu.Unlock()
	for number := 1; number <= s.given; number++ {
		if w := s.open[number]; w != nil && w.Open() {
			open = append(open, Connection{w.Host, w.Since, w.LastMessage()})
		}
	}
	switch {
	case len(open) > 0:
		s.none = time.Time{}
	case s.given > 0 && s.none.IsZero(): // the last one was closed by the other side
		s.none = time.Now()
	}
	return open, s.none
}

// closeAll closes the connections that a plugin has left open. No script is given the
// chance to do that when it is stopped.
func (s *sockets) closeAll() {
	s.mu.Lock()
	open := s.open
	s.open = nil
	s.mu.Unlock()
	var all sync.WaitGroup
	for _, w := range open {
		all.Go(func() { w.Close(sandbox.CodeRestarted) })
	}
	all.Wait()
}

func (s *sockets) add(w *sandbox.Socket) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open = map[int]*sandbox.Socket{}
	}
	s.given++
	s.open[s.given], s.none = w, time.Time{}
	return s.given
}

func (s *sockets) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open)
}

// failed notes that one could not be opened.
func (s *sockets) failed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.open) == 0 && s.none.IsZero() {
		s.none = time.Now()
	}
}

// forget takes a connection out of the list: its number is of no more use.
func (s *sockets) forget(number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if delete(s.open, number); len(s.open) == 0 && s.none.IsZero() {
		s.none = time.Now()
	}
}

// find returns the connection for what a script gave. It is nil for one that is closed.
func (s *sockets) find(function string, given any) (*sandbox.Socket, int, error) {
	number, ok := given.(int)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok || number < 1 || number > s.given {
		return nil, 0, fmt.Errorf("%s expects a connection that %s returned, got %s", function, OpenSocketFunc, quoted(given))
	}
	return s.open[number], number, nil
}

// onlyInThread is the error of a function that there is only for the plugin of a thread.
func onlyInThread(function string) error {
	return fmt.Errorf(`%s can only be used in a plugin that igor-server runs without end, which only the user can set up, under "threads" in the config. Anywhere else a plugin has to finish. Up to here this one worked`, function)
}

// seconds reads a time to wait.
func seconds(function string, given any) (time.Duration, error) {
	n, ok := number(given)
	if !ok || math.IsNaN(n) || n > maxWait {
		return 0, fmt.Errorf("%s expects a number of seconds from 0 to %d, got %s", function, maxWait, quoted(given))
	}
	return time.Duration(n * float64(time.Second)), nil
}

func (r *Registry) registerSockets(to sandbox.Registrar) {
	// add registers a function that gets the life of the thread it is called in.
	add := func(name string, min, max int, usage string, do func(life *Life, args []any) (any, error)) {
		to.RegisterFunc(name, func(args ...any) (any, error) {
			if len(args) < min || len(args) > max {
				return nil, fmt.Errorf("%s is called as %s, and got %d arguments", name, usage, len(args))
			}
			if r.running == nil || r.life == nil {
				return nil, onlyInThread(name)
			}
			return do(r.life, args)
		})
	}

	add(OpenSocketFunc, 1, 2, "ws_open(address) or ws_open(address, headers)", func(life *Life, args []any) (any, error) {
		address, ok := args[0].(string)
		if !ok {
			return nil, fmt.Errorf("ws_open expects an address as text, got %s", quoted(args[0]))
		}
		var headers map[string]any
		if len(args) == 2 && args[1] != nil {
			if headers, ok = args[1].(map[string]any); !ok {
				return nil, fmt.Errorf("ws_open expects headers as a map, got %s", quoted(args[1]))
			}
		}
		if life.sockets.count() >= maxSockets {
			return nil, fmt.Errorf("a thread can have %d connections, and this one has as many. Close those that are not needed with ws_close", maxSockets)
		}
		w, err := r.sb.OpenSocket(r.callCtx, address, headers)
		if err != nil {
			life.sockets.failed()
			if r.callCtx.Err() != nil {
				return nil, r.callCtx.Err() // which no script can catch
			}
			return nil, fmt.Errorf("ws_open: %w", err)
		}
		return life.sockets.add(w), nil
	})

	add(ReadSocketFunc, 2, 2, "ws_read(connection, seconds)", func(life *Life, args []any) (any, error) {
		w, number, err := life.sockets.find(ReadSocketFunc, args[0])
		if err != nil {
			return nil, err
		}
		// Less than nothing is what is left until a moment that has just passed.
		most, err := seconds(ReadSocketFunc, args[1])
		if err != nil {
			return nil, err
		}
		if w == nil {
			return nil, errors.New(`this connection is closed already, which ws_read said with "closed", or the script closed it. Open another with ws_open`)
		}
		life.waits()
		defer life.busy()
		got, err := w.Read(r.callCtx, max(most, 0))
		if err != nil {
			return nil, err // it is being stopped, which no script can catch
		}
		out := map[string]any{"text": got.Text, "timed_out": got.TimedOut, "closed": false, "code": 0, "reason": ""}
		if end := got.Closed; end != nil {
			life.sockets.forget(number)
			w.Close(sandbox.CodeDone)
			out["closed"], out["code"], out["reason"] = true, end.Code, end.Reason
		}
		return out, nil
	})

	add(SendSocketFunc, 2, 2, "ws_send(connection, text)", func(life *Life, args []any) (any, error) {
		w, _, err := life.sockets.find(SendSocketFunc, args[0])
		if err != nil {
			return nil, err
		}
		text, ok := args[1].(string)
		if !ok {
			return nil, errors.New("ws_send expects a text. To send a map or an array, use json_stringify")
		}
		if w == nil {
			return false, nil
		}
		sent, err := w.Send(r.callCtx, text)
		if err != nil && r.callCtx.Err() == nil {
			err = fmt.Errorf("ws_send: %w", err)
		}
		return sent, err
	})

	add(CloseSocketFunc, 1, 2, "ws_close(connection) or ws_close(connection, code)", func(life *Life, args []any) (any, error) {
		w, number, err := life.sockets.find(CloseSocketFunc, args[0])
		if err != nil {
			return nil, err
		}
		code := sandbox.CodeDone
		if len(args) == 2 && args[1] != nil {
			var ok bool
			if code, ok = args[1].(int); !ok || !sandbox.SendableCode(code) {
				return nil, fmt.Errorf("ws_close cannot send the code %s. Use 1000, or one from 3000 to 4999 that the service knows", quoted(args[1]))
			}
		}
		if w != nil { // closing twice does no harm
			life.sockets.forget(number)
			w.Close(code)
		}
		return nil, nil
	})
}

// usesSockets reports whether a plugin, or a script it imports, calls one of these
// functions.
func usesSockets(src string, libs map[string]library) bool {
	calls := func(src string) bool {
		for _, name := range socketFuncs {
			for _, c := range scan(src).calls {
				if strings.EqualFold(c.name, name) {
					return true
				}
			}
		}
		return false
	}
	if calls(src) {
		return true
	}
	for _, lib := range libs {
		if calls(lib.source) {
			return true
		}
	}
	return false
}
