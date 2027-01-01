package sandbox

import (
	"context"
	"errors"
	"net/http"

	"github.com/coder/websocket"
)

// This is the only file that knows which websocket package igor uses. To take another,
// write these few functions for it.

// wire is an open websocket connection.
type wire interface {
	// Read waits for the next whole message, and answers pings and a close while it
	// does. If the other side closed the connection, the error is a wireClosed. If ctx
	// ends, the connection is lost with it: there is no way to go on reading after that.
	// Only one goroutine may read.
	Read(ctx context.Context) (data []byte, isText bool, err error)
	// Write sends one text message. If ctx ends first, the connection is lost.
	Write(ctx context.Context, text string) error
	// Close tells the other side and waits a while for its answer.
	Close(code int, reason string)
	// CloseNow drops the connection.
	CloseNow()
}

// wireClosed is a close that the other side sent.
type wireClosed struct {
	code   int // codeNone if it gave none
	reason string
}

func (wireClosed) Error() string { return "the other side closed the connection" }

// errWireTooBig is the error of Read for a message over the limit. The other side is told.
var errWireTooBig = errors.New("the message is too large")

// wireSendable reports whether a side may send a close code. Those left out are
// reserved by the protocol.
func wireSendable(code int) bool {
	return code >= 1000 && code <= 1003 || code >= 1007 && code <= 1014 || code >= 3000 && code <= 4999
}

// dialWire opens a connection through an HTTP client, which decides where it may go. It
// takes http and https addresses. ctx is only for opening it. If the server answered with
// something else than a websocket, answer is that, without its body.
func dialWire(ctx context.Context, client *http.Client, address string, header http.Header, protocols []string, maxMessage int64) (w wire, answer *http.Response, err error) {
	// Without compression, the limit on a message is also one on what is received for it.
	conn, resp, err := websocket.Dial(ctx, address, &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: header, Subprotocols: protocols, CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		if errors.Is(err, websocket.ErrBadStatus) {
			return nil, resp, err
		}
		return nil, nil, err
	}
	conn.SetReadLimit(maxMessage)
	return coderWire{conn}, nil, nil
}

type coderWire struct{ conn *websocket.Conn }

func (w coderWire) Read(ctx context.Context) ([]byte, bool, error) {
	kind, data, err := w.conn.Read(ctx)
	var closed websocket.CloseError
	switch {
	case errors.As(err, &closed):
		return nil, false, wireClosed{int(closed.Code), closed.Reason}
	case errors.Is(err, websocket.ErrMessageTooBig):
		return nil, false, errWireTooBig
	case err != nil:
		return nil, false, err
	}
	return data, kind == websocket.MessageText, nil
}

func (w coderWire) Write(ctx context.Context, text string) error {
	return w.conn.Write(ctx, websocket.MessageText, []byte(text))
}

func (w coderWire) Close(code int, reason string) {
	_ = w.conn.Close(websocket.StatusCode(code), reason)
}

func (w coderWire) CloseNow() { _ = w.conn.CloseNow() }
