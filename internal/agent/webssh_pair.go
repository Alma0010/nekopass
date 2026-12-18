package agent

import (
	"context"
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
	resp, e := pb.NewControlClient(client).PairTerminal(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token), &pb.TerminalFrame{Data: ssh.MarshalAuthorizedKey(host)}, grpc.MaxCallRecvMsgSize(512))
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
