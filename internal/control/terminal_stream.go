package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"sync"

	pb "github.com/nekopass/nekopass/internal/protocol"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// The regular heartbeat carries only a nonce. SSH ciphertext uses a separate RPC.
type terminalRegistry struct {
	mu       sync.Mutex
	live     map[*terminalPresence]struct{}
	sessions map[string]*terminalRequest
}
type terminalRequest struct {
	machine          string
	id               int64
	offered, claimed bool
	ctx              context.Context
	pipe             net.Conn
}

func (t *terminalRegistry) open(ctx context.Context, id int64, machine string) (net.Conn, func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions == nil {
		t.sessions = make(map[string]*terminalRequest)
	}
	if len(t.sessions) >= 16 {
		return nil, nil
	}
	count := 0
	for _, s := range t.sessions {
		if s.id == id {
			count++
		}
	}
	if count >= 4 {
		return nil, nil
	}
	key := make([]byte, 32)
	rand.Read(key)
	nonce := hex.EncodeToString(key)
	local, remote := net.Pipe()
	t.sessions[nonce] = &terminalRequest{machine: machine, id: id, ctx: ctx, pipe: remote}
	return local, func() {
		t.mu.Lock()
		delete(t.sessions, nonce)
		t.mu.Unlock()
		local.Close()
		remote.Close()
	}
}
func (t *terminalRegistry) offer(id int64, machine string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, s := range t.sessions {
		if s.id == id && s.machine == machine && !s.offered && s.ctx.Err() == nil {
			s.offered = true
			return k
		}
	}
	return ""
}
func (t *terminalRegistry) claim(id int64, k, machine string) *terminalRequest {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.sessions[k]
	if s == nil || s.id != id || s.machine != machine || !s.offered || s.claimed || s.ctx.Err() != nil {
		return nil
	}
	s.claimed = true
	return s
}
func (s *StreamServer) Terminal(st pb.Control_TerminalServer) error {
	ctx := st.Context()
	denied := status.Error(codes.PermissionDenied, "terminal unavailable")
	token, err := agentToken(ctx)
	keys := metadata.ValueFromIncomingContext(ctx, "terminal-id")
	if err != nil || token == "" || len(keys) != 1 || len(keys[0]) != 64 {
		return denied
	}
	node, err := s.Server.query.FindNodeByToken(ctx, Hash(token))
	if err != nil || !node.Enabled {
		return denied
	}
	machine, ok := terminalMachine(metadata.ValueFromIncomingContext(ctx, "terminal-machine"))
	if !ok {
		return denied
	}
	req := s.Server.terminals.claim(node.ID, keys[0], machine)
	if req == nil {
		return denied
	}
	c := req.pipe
	defer c.Close()
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		if st.Send(&pb.TerminalFrame{}) != nil {
			return
		}
		b := make([]byte, 32768)
		for {
			n, e := c.Read(b)
			if n > 0 && st.Send(&pb.TerminalFrame{Data: append([]byte(nil), b[:n]...)}) != nil {
				return
			}
			if e != nil {
				return
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			f, e := st.Recv()
			if e != nil || len(f.Data) == 0 || len(f.Data) > 32768 {
				return
			}
			if _, e = c.Write(f.Data); e != nil {
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
	case <-req.ctx.Done():
	case <-done:
	}
	return nil
}
