package terminalws

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestSimultaneousBannersAndShutdown(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	left, a := net.Pipe()
	right, b := net.Pipe()
	defer left.Close()
	defer right.Close()
	done := make(chan struct{}, 2)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, e := websocket.Accept(w, r, nil)
		if e != nil {
			t.Error(e)
			return
		}
		defer ws.CloseNow()
		Bridge(ctx, ws, a, true)
		done <- struct{}{}
	}))
	defer srv.Close()
	dial, cancel := context.WithTimeout(ctx, time.Second)
	ws, _, e := websocket.Dial(dial, "wss"+srv.URL[5:], &websocket.DialOptions{HTTPClient: srv.Client()})
	cancel()
	if e != nil {
		t.Fatal(e)
	}
	defer ws.CloseNow()
	go func() { Bridge(ctx, ws, b, false); ws.CloseNow(); done <- struct{}{} }()
	deadline, _ := ctx.Deadline()
	left.SetDeadline(deadline)
	right.SetDeadline(deadline)
	for _, c := range []net.Conn{left, right} {
		go c.Write([]byte("SSH-2.0-test\r\n"))
	}
	for _, c := range []net.Conn{left, right} {
		buf := make([]byte, 14)
		if _, e := io.ReadFull(c, buf); e != nil || string(buf) != "SSH-2.0-test\r\n" {
			t.Fatal(e, string(buf))
		}
	}
	data := bytes.Repeat([]byte("abc"), 33000)
	go left.Write(data)
	got := make([]byte, len(data))
	if _, e := io.ReadFull(right, got); e != nil || !bytes.Equal(got, data) {
		t.Fatal("data mismatch", e)
	}
	right.Close()
	for range 2 {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("bridge did not stop")
		}
	}
}
