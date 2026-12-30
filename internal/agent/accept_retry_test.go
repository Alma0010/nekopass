package agent

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"
)

type pressureListener struct {
	net.Listener
	failures []error
	next     net.Conn
	calls    int
}

func (l *pressureListener) Accept() (net.Conn, error) {
	l.calls++
	if len(l.failures) == 0 {
		return l.next, nil
	}
	e := l.failures[0]
	l.failures = l.failures[1:]
	return nil, e
}
func TestAcceptForwardRetry(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	l := &pressureListener{failures: []error{&net.OpError{Op: "accept", Err: syscall.EMFILE}, syscall.ENOBUFS}, next: a}
	if c, e := acceptForward(t.Context(), l); e != nil || c != a || l.calls != 3 {
		t.Fatal(c, e, l.calls)
	}
	for _, err := range []error{net.ErrClosed, errors.New("permanent")} {
		l.failures = []error{err}
		if _, e := acceptForward(t.Context(), l); e != err {
			t.Fatal(e)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	l.failures = []error{syscall.EMFILE}
	if _, e := acceptForward(ctx, l); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
}
