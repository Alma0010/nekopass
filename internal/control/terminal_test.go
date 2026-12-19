package control

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"

	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/coder/websocket"
	pb "github.com/nekopass/nekopass/internal/protocol"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/test/bufconn"
)

func TestTerminalScope(t *testing.T) {
	r := httptest.NewRequest("GET", "https://panel.example/api", nil)
	for _, o := range []string{"", "http://panel.example", "https://evil.example", "https://panel.example:8080", "null"} {
		r.Header.Set("Origin", o)
		if terminalOrigin(r) {
			t.Fatal(o)
		}
	}
	r.Header.Set("Origin", "https://panel.example")
	if !terminalOrigin(r) {
		t.Fatal("same origin denied")
	}
	r.Header.Set("Authorization", "Bearer test")
	if terminalOrigin(r) {
		t.Fatal("API key accepted")
	}
	var reg terminalRegistry
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, closeSession := reg.open(ctx, 1)
	defer closeSession()
	if reg.offer(2) != "" {
		t.Fatal("wrong recipient")
	}
	key := reg.offer(1)
	if len(key) != 64 || reg.claim(2, key) != nil || reg.claim(1, key) == nil || reg.claim(1, key) != nil {
		t.Fatal("nonce reuse")
	}
	_, stop := reg.open(ctx, 1)
	defer stop()
	key = reg.offer(1)
	cancel()
	if reg.claim(1, key) != nil {
		t.Fatal("expired terminal")
	}
	var buf bytes.Buffer
	for _, frame := range [][]byte{nil, {0}, {1, 0, 0, 0, 0}, {1, 255, 255, 1, 1}, {3, 4}, make([]byte, 32770)} {
		if terminalInput(frame, &buf, nil) == nil {
			t.Fatal("invalid frame")
		}
	}
	if terminalInput([]byte{0, 3}, &buf, nil) != nil || buf.String() != "\x03" {
		t.Fatal("control key")
	}
}
func testSSHKey(t *testing.T) (ssh.Signer, []byte) {
	t.Helper()
	_, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	s, e := ssh.NewSignerFromKey(priv)
	if e != nil {
		t.Fatal(e)
	}
	block, e := ssh.MarshalPrivateKey(priv, "test")
	if e != nil {
		t.Fatal(e)
	}
	return s, pem.EncodeToMemory(block)
}
func terminalPeer(c net.Conn, host, client ssh.Signer) error {
	defer c.Close()
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(m ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if m.User() != "root" || !bytes.Equal(k.Marshal(), client.PublicKey().Marshal()) {
			return nil, os.ErrPermission
		}
		return nil, nil
	}}
	cfg.AddHostKey(host)
	sc, chans, reqs, e := ssh.NewServerConn(c, cfg)
	if e != nil {
		return e
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	ch, ok := <-chans
	if !ok || ch.ChannelType() != "session" {
		return io.EOF
	}
	channel, requests, e := ch.Accept()
	if e != nil {
		return e
	}
	for r := range requests {
		r.Reply(r.Type == "pty-req" || r.Type == "shell", nil)
		if r.Type == "shell" {
			go ssh.DiscardRequests(requests)
			_, e = io.Copy(channel, channel)
			return e
		}
	}
	return io.EOF
}
func TestTerminalPin(t *testing.T) {
	host, _ := testSSHKey(t)
	client, _ := testSSHKey(t)
	for _, pin := range []ssh.Signer{client, host} {
		l, e := net.Listen("tcp", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		go func() {
			c, e := l.Accept()
			if e == nil {
				terminalPeer(c, host, client)
			}
		}()
		c, e := ssh.Dial("tcp", l.Addr().String(), terminalConfig(client, pin.PublicKey()))
		l.Close()
		if c != nil {
			c.Close()
		}
		if (e == nil) != (pin == host) {
			t.Fatal("host pin result", e)
		}
	}
}
func TestTerminalEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	f := newSecurityFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	token := Secret()
	id := int64(0)
	if e := f.p.QueryRow(ctx, "INSERT INTO nodes(name,token_hash,enabled) VALUES($1,$2,true) RETURNING id", Secret(), Hash(token)).Scan(&id); e != nil {
		t.Fatal(e)
	}
	pwd := Secret()
	hash, e := bcrypt.GenerateFromPassword([]byte(pwd), bcrypt.MinCost)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.p.Exec(ctx, "UPDATE users SET password_hash=$1 WHERE id=$2", string(hash), f.admin); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	t.Setenv("NEKOPASS_WEBSSH_DIR", dir)
	base := filepath.Join(dir, fmt.Sprint(id))
	host, _ := testSSHKey(t)
	client, key := testSSHKey(t)
	for suffix, data := range map[string][]byte{".key": key, ".host": ssh.MarshalAuthorizedKey(host.PublicKey())} {
		if e = os.WriteFile(base+suffix, data, 0600); e != nil {
			t.Fatal(e)
		}
	}
	srv := httptest.NewTLSServer(f.h)
	defer srv.Close()
	dial := func(uid int64) (*websocket.Conn, error) {
		hdr := http.Header{"Origin": {srv.URL}, "Cookie": {"nekopass_session=" + f.tokens[uid]}}
		ws, _, e := websocket.Dial(ctx, fmt.Sprintf("wss%s/api/v1/admin/nodes/%d/terminal", srv.URL[5:], id), &websocket.DialOptions{HTTPClient: srv.Client(), HTTPHeader: hdr})
		return ws, e
	}
	if w, e := dial(f.user); e == nil {
		w.CloseNow()
		t.Fatal("non-admin connection")
	}
	w, e := dial(f.admin)
	if e != nil {
		t.Fatal(e)
	}
	defer w.CloseNow()
	if e = w.Write(ctx, websocket.MessageText, []byte(pwd)); e != nil {
		t.Fatal(e)
	}
	for {
		nonce := f.s.terminals.offer(id)
		if nonce != "" {
			connect := func(auth string) (*websocket.Conn, error) {
				ws, _, err := websocket.Dial(ctx, "wss"+srv.URL[5:]+"/api/v1/node-terminal", &websocket.DialOptions{HTTPClient: srv.Client(), HTTPHeader: http.Header{"Authorization": {"Bearer " + auth}, "Terminal-Id": {nonce}}})
				return ws, err
			}
			if bad, err := connect(Secret()); err == nil {
				bad.CloseNow()
				t.Fatal("bad token")
			}
			ws, err := connect(token)
			if err != nil {
				t.Fatal(err)
			}
			defer ws.CloseNow()
			if bad, err := connect(token); err == nil {
				bad.CloseNow()
				t.Fatal("nonce replay")
			}
			go terminalPeer(websocket.NetConn(ctx, ws, websocket.MessageBinary), host, client)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if e = w.Write(ctx, websocket.MessageBinary, []byte{0, 65}); e != nil {
		t.Fatal(e)
	}
	_, data, e := w.Read(ctx)
	if e != nil || string(data) != "A" {
		t.Fatal(e, string(data))
	}
	second, err := dial(f.admin)
	if err != nil {
		t.Fatal(err)
	}
	defer second.CloseNow()
	if err = second.Write(ctx, websocket.MessageText, nil); err != nil {
		t.Fatal(err)
	}
	for {
		nonce := f.s.terminals.offer(id)
		if nonce != "" {
			attachTerminalPeer(t, ctx, f.s, nonce, token, host, client)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err = second.Write(ctx, websocket.MessageBinary, []byte{0, 66}); err != nil {
		t.Fatal(err)
	}
	_, again, err := second.Read(ctx)
	if err != nil || string(again) != "B" {
		t.Fatal("reuse", err)
	}
	if _, e = f.p.Exec(ctx, "DELETE FROM sessions WHERE user_id=$1", f.admin); e != nil {
		t.Fatal(e)
	}
	_, _, e = w.Read(ctx)
	if e == nil || ctx.Err() != nil {
		t.Fatal("session did not terminate on logout")
	}
}

// Exercise the separate RPC and the same full-duplex framing used by the Agent.
// SSH peers both write banners before they read. A direct net.Pipe has no buffering.
func attachTerminalPeer(t *testing.T, ctx context.Context, s *Server, nonce, token string, host, client ssh.Signer) {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	pb.RegisterControlServer(server, &StreamServer{Server: s})
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	cc, e := grpc.NewClient("passthrough:///test", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { cc.Close() })
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token, "terminal-id", nonce)
	st, e := pb.NewControlClient(cc).Terminal(ctx)
	if e != nil {
		t.Fatal(e)
	}
	hello, e := st.Recv()
	if e != nil || len(hello.Data) != 0 {
		t.Fatal("terminal handshake", e)
	}
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	go terminalPeer(a, host, client)
	go func() {
		defer b.Close()
		buf := make([]byte, 32768)
		for {
			n, e := b.Read(buf)
			if e != nil || st.Send(&pb.TerminalFrame{Data: bytes.Clone(buf[:n])}) != nil {
				return
			}
		}
	}()
	go func() {
		defer b.Close()
		for {
			f, e := st.Recv()
			if e != nil {
				return
			}
			if _, e = b.Write(f.Data); e != nil {
				return
			}
		}
	}()
}

func TestTerminalGrace(t *testing.T) {
	var a sshAccess
	now := time.Now()
	if a.recent("one", now, false) || !a.recent("one", now, true) || a.recent("two", now, false) || !a.recent("one", now.Add(14*time.Minute), false) || a.recent("one", now.Add(15*time.Minute), false) {
		t.Fatal("grace scope or expiry")
	}
	route, ok := resolvePage("/admin/nodes/14/terminal")
	if !ok || !route.admin || route.nodeID != 14 || route.file != "admin_node_terminal" {
		t.Fatal("terminal route")
	}
}
func TestTerminalPair(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix modes")
	}
	s := New(nil)
	t.Setenv("NEKOPASS_WEBSSH_DIR", t.TempDir())
	a, _ := testSSHKey(t)
	b, _ := testSSHKey(t)
	key, e := s.provisionTerminal(1, a.PublicKey())
	if e != nil {
		t.Fatal(e)
	}
	same, e := s.provisionTerminal(1, a.PublicKey())
	if e != nil || same != key {
		t.Fatal("pairing not idempotent")
	}
	if _, e = s.provisionTerminal(1, b.PublicKey()); e == nil {
		t.Fatal("host replaced")
	}
	other, e := s.provisionTerminal(2, b.PublicKey())
	if e != nil || other == key {
		t.Fatal("key reuse")
	}
}
