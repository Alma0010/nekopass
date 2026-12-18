package agent

import (
	"context"
	pb "github.com/nekopass/nekopass/internal/protocol"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

var terminalSlots = make(chan struct{}, 4)

func terminalAddress(server, port string) string {
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || !strings.HasPrefix(server, "https://") {
		return ""
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(int(n)))
}

func startTerminal(parent context.Context, client pb.ControlClient, server, nonce string) {
	addr := terminalAddress(server, os.Getenv("NEKOPASS_WEBSSH_PORT"))
	if addr == "" || len(nonce) != 64 {
		return
	}
	select {
	case terminalSlots <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-terminalSlots }()
		ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(parent, "terminal-id", nonce), 31*time.Minute)
		defer cancel()
		st, err := client.Terminal(ctx, grpc.MaxCallRecvMsgSize(65536))
		if err != nil {
			return
		}
		// Wait for the panel to accept the single-use request before opening a local socket.
		timer := time.AfterFunc(10*time.Second, cancel)
		first, err := st.Recv()
		timer.Stop()
		if err != nil || len(first.Data) != 0 {
			return
		}
		conn, err := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp4", addr)
		if err != nil {
			return
		}
		defer conn.Close()
		go func() {
			defer cancel()
			buf := make([]byte, 32768)
			for {
				n, e := conn.Read(buf)
				if n > 0 && st.Send(&pb.TerminalFrame{Data: append([]byte(nil), buf[:n]...)}) != nil {
					return
				}
				if e != nil {
					return
				}
			}
		}()
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		defer stop()
		for {
			f, e := st.Recv()
			if e != nil || len(f.Data) == 0 || len(f.Data) > 32768 {
				return
			}
			if n, e := conn.Write(f.Data); e != nil || n != len(f.Data) {
				return
			}
		}
	}()
}
