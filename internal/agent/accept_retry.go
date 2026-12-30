package agent

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"syscall"
	"time"
)

// A short burst of descriptor or kernel buffer pressure must not leave a
// bound socket with no goroutine accepting connections until the next restart.
func acceptForward(ctx context.Context, ln net.Listener) (net.Conn, error) {
	var delay time.Duration
	for {
		conn, err := ln.Accept()
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
			return nil, err
		}
		var temporary interface{ Temporary() bool }
		if !(errors.As(err, &temporary) && temporary.Temporary()) && !errors.Is(err, syscall.EMFILE) && !errors.Is(err, syscall.ENFILE) && !errors.Is(err, syscall.ENOBUFS) && !errors.Is(err, syscall.ENOMEM) {
			return nil, err
		}
		if delay == 0 {
			slog.Warn("temporary accept failure; retrying", "error", err)
			delay = 5 * time.Millisecond
		} else {
			delay = min(2*delay, time.Second)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
