package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	pb "github.com/nekopass/nekopass/internal/protocol"
	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"net"
	"os"
	"strings"
	"time"
)

// Send a stable opaque selector, never the system machine-id. The selector
// routes a connection only. SSH still authenticates the peer against its pin.
func terminalIdentity(raw []byte, host ssh.PublicKey) string {
	seed := strings.TrimSpace(string(raw))
	if len(seed) != 32 {
		seed = ssh.FingerprintSHA256(host)
	}
	sum := sha256.Sum256([]byte("nekopass-webssh:" + seed))
	return hex.EncodeToString(sum[:])
}
func terminalContext(ctx context.Context, host ssh.PublicKey) context.Context {
	if host == nil {
		raw, err := os.ReadFile("/etc/ssh/ssh_host_ed25519_key.pub")
		if err != nil {
			return ctx
		}
		host, _, _, _, err = ssh.ParseAuthorizedKey(raw)
		if err != nil || host.Type() != ssh.KeyAlgoED25519 {
			return ctx
		}
	}
	raw, _ := os.ReadFile("/etc/machine-id")
	ctx = metadata.AppendToOutgoingContext(ctx, "terminal-machine", terminalIdentity(raw, host), "terminal-pin", ssh.FingerprintSHA256(host))
	if name, err := os.Hostname(); err == nil && len(name) <= 253 && strings.IndexFunc(name, func(r rune) bool { return r < 33 || r > 126 }) < 0 {
		ctx = metadata.AppendToOutgoingContext(ctx, "terminal-label", name)
	}
	return ctx
}

// PairTerminal runs only at installation. Verify the actual loopback SSH endpoint
// against the local host key before sending its public half to the controller.
func PairTerminal(server, token string) error {
	address := terminalAddress(server, os.Getenv("NEKOPASS_WEBSSH_PORT"))
	denied := errors.New("WebSSH pairing failed: verify HTTPS, SSH host key and control settings")
	if address == "" || token == "" {
		return denied
	}
	raw, e := os.ReadFile("/etc/ssh/ssh_host_ed25519_key.pub")
	if e != nil {
		return denied
	}
	host, _, _, _, e := ssh.ParseAuthorizedKey(raw)
	if e != nil || host.Type() != ssh.KeyAlgoED25519 {
		return denied
	}
	c, e := net.DialTimeout("tcp4", address, 3*time.Second)
	if e != nil {
		return denied
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	matched := false
	conn, _, _, _ := ssh.NewClientConn(c, address, &ssh.ClientConfig{User: "root", HostKeyAlgorithms: []string{ssh.KeyAlgoED25519}, HostKeyCallback: func(addr string, remote net.Addr, key ssh.PublicKey) error {
		matched = ssh.FixedHostKey(host)(addr, remote, key) == nil
		return denied
	}})
	if conn != nil {
		conn.Close()
	}
	if !matched {
		return denied
	}
	target, creds, e := controlEndpoint(server)
	if e != nil {
		return denied
	}
	client, e := grpc.NewClient(target, grpc.WithTransportCredentials(creds))
	if e != nil {
		return denied
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	resp, e := pb.NewControlClient(client).PairTerminal(metadata.AppendToOutgoingContext(terminalContext(ctx, host), "authorization", "Bearer "+token), &pb.TerminalFrame{Data: ssh.MarshalAuthorizedKey(host)}, grpc.MaxCallRecvMsgSize(512))
	if e != nil {
		return denied
	}
	key, _, opts, rest, e := ssh.ParseAuthorizedKey(resp.Data)
	if e != nil || key.Type() != ssh.KeyAlgoED25519 || len(opts) > 0 || len(rest) > 0 {
		return denied
	}
	fmt.Println(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))))
	return nil
}
