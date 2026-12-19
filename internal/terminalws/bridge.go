package terminalws

import (
	"context"
	"net"
	"time"

	"github.com/coder/websocket"
)

// Bridge 在 WebSocket 和 SSH 之间双向转发，任一方向退出时关闭连接。
func Bridge(parent context.Context, ws *websocket.Conn, conn net.Conn, keepAlive bool) {
	ws.SetReadLimit(32768)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer conn.Close()
	closeOnCancel := context.AfterFunc(ctx, func() { conn.Close() })
	defer closeOnCancel()
	if keepAlive {
		go func() {
			defer cancel()
			tick := time.NewTicker(25 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					q, stop := context.WithTimeout(ctx, 8*time.Second)
					err := ws.Ping(q)
					stop()
					if err != nil {
						return
					}
				}
			}
		}()
	}
	// SSH 的两端都会先写版本号，收发必须并行。
	go func() {
		defer cancel()
		buf := make([]byte, 32768)
		for {
			n, e := conn.Read(buf)
			if n > 0 && ws.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
				return
			}
			if e != nil {
				return
			}
		}
	}()
	for {
		typ, b, e := ws.Read(ctx)
		if e != nil || typ != websocket.MessageBinary || len(b) == 0 {
			return
		}
		if _, e = conn.Write(b); e != nil {
			return
		}
	}
}
