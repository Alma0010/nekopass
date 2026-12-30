package agent

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	pb "github.com/nekopass/nekopass/internal/protocol"
	"google.golang.org/protobuf/proto"
)

// Each service owns one authenticated snapshot. Never persist control jobs.
type forwardingCache struct {
	path                   string
	box                    cipher.AEAD
	last                   [32]byte
	saved, received, tried bool
}

func (e *Engine) SetForwardingDirectory(dir string) { e.forwardingDir = dir }

func newForwardingCache(dir, server, token string) *forwardingCache {
	if dir == "" {
		return nil
	}
	key := sha256.Sum256([]byte("nekopass/forwarding/v1\x00" + server + "\x00" + token))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil
	}
	return &forwardingCache{path: filepath.Join(dir, "forwarding.cache"), box: box}
}

func forwardingOnly(c *pb.ControlMessage) *pb.ControlMessage {
	n := proto.Clone(c.Node).(*pb.NodeConfig)
	n.Ddns = nil
	n.DdnsTasks = nil
	n.IpRecovery = nil
	n.Ipv6Recovery = nil
	n.Ipv6Slots = nil
	n.ReportPublicIp = false
	n.ReportGroupPublicIp = false
	n.RefreshAddressesUnix = 0
	n.AcmeHttp = nil
	if n.Tls != nil {
		n.Tls.Challenges = nil
	}
	return &pb.ControlMessage{Revision: c.Revision, Node: n, Rules: c.Rules, Users: c.Users, TunnelLinks: c.TunnelLinks, EgressRules: c.EgressRules}
}

func (f *forwardingCache) clear() {
	if f == nil {
		return
	}
	f.saved = false
	if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Error("cannot remove forwarding cache", "error", err)
	}
}

func (f *forwardingCache) save(c *pb.ControlMessage) error {
	data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(forwardingOnly(c))
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if f.saved && sum == f.last {
		return nil
	}
	sealed := f.box.Seal(nil, nil, data, nil)
	dir := filepath.Dir(f.path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".forwarding-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(sealed); err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp.Name(), f.path)
	}
	if err == nil {
		f.saved = true
		f.last = sum
	}
	return err
}

func (f *forwardingCache) load() (*pb.ControlMessage, error) {
	file, err := os.Open(f.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const limit = 16 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+int64(f.box.Overhead())+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit+f.box.Overhead() {
		return nil, errors.New("oversized forwarding cache")
	}
	raw, err := f.box.Open(nil, nil, data, nil)
	if err != nil {
		return nil, err
	}
	var c pb.ControlMessage
	if err := proto.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if !c.Node.GetEnabled() {
		return nil, errors.New("inactive forwarding cache")
	}
	f.last = sha256.Sum256(raw)
	f.saved = true
	return forwardingOnly(&c), nil
}

func (e *Engine) restoreOffline() {
	f := e.cache
	if f == nil || f.received || f.tried {
		return
	}
	f.tried = true
	c, err := f.load()
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		slog.Warn("ignoring invalid forwarding cache", "error", err)
		return
	}
	if err = e.Apply(c); err != nil {
		slog.Warn("cannot apply forwarding cache", "error", err)
		return
	}
	slog.Info("restored offline forwarding", "revision", c.Revision, "rules", len(c.Rules), "sync_error", e.syncError)
}

func (e *Engine) applyLive(c *pb.ControlMessage) error {
	err := e.Apply(c)
	f := e.cache
	if f == nil {
		return err
	}
	f.received = true
	// Never resurrect deleted rules after a failed or partial replacement.
	if err != nil || e.syncError != "" || !c.Node.GetEnabled() || c.UninstallTicket != "" {
		f.clear()
	} else if saveErr := f.save(c); saveErr != nil {
		f.clear()
		slog.Warn("cannot persist forwarding cache", "error", saveErr)
	}
	return err
}
