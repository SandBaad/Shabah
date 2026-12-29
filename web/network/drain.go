package network

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// drainFor is how long requests under way may take when a server stops.
var drainFor = 5 * time.Second

// Drain stops a web server: it takes no new requests, those under way finish,
// and what is still open after a few seconds is cut.
func Drain(h *http.Server, l net.Listener) error {
	var err error
	if h != nil {
		ctx, cancel := context.WithTimeout(context.Background(), drainFor)
		defer cancel()
		if err = h.Shutdown(ctx); err != nil {
			err = errors.Join(err, h.Close())
		}
	}
	if l != nil {
		if e := l.Close(); e != nil && !errors.Is(e, net.ErrClosed) {
			err = errors.Join(err, e)
		}
	}
	return err
}
