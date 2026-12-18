package control

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	pb "github.com/nekopass/nekopass/internal/protocol"
	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type sshAccess struct {
	mu       sync.Mutex
	verified map[string]time.Time
}

func (s *Server) sshDir() string {
	if d, ok := os.LookupEnv("NEKOPASS_WEBSSH_DIR"); ok {
		return d
	}
	if s.panelUpdateDir == "" {
		return ""
	}
	return filepath.Join(s.panelUpdateDir, "webssh")
}
func (s *Server) verificationKey(r *http.Request) string {
	c, err := r.Cookie(s.sessionCookieName(r))
	if err != nil || c.Value == "" {
		return ""
	}
	u := current(r)
	return Hash(fmt.Sprintf("%d:%s:%s:%s:%s", u.ID, u.PasswordHash, Hash(c.Value), s.clientIP(r), Hash(r.UserAgent())))
}
func (a *sshAccess) recent(key string, now time.Time, mark bool) bool {
	if key == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if mark {
		if a.verified == nil {
			a.verified = make(map[string]time.Time)
		}
		for k, t := range a.verified {
			if !now.Before(t) {
				delete(a.verified, k)
			}
		}
		if len(a.verified) < 512 {
			a.verified[key] = now.Add(15 * time.Minute)
		}
	}
	return now.Before(a.verified[key])
}
func (s *Server) terminalStatus(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	key := s.verificationKey(r)
	if err != nil || id <= 0 || !s.requestHTTPS(r) || !terminalOrigin(r) || key == "" || !current(r).IsAdmin {
		fail(w, 403, "请使用 HTTPS 和管理员账号")
		return
	}
	var name string
	var enabled, online bool
	if s.Pool.QueryRow(r.Context(), "SELECT name,enabled,COALESCE(last_seen>now()-interval '15 seconds',false) FROM nodes WHERE id=$1", id).Scan(&name, &enabled, &online) != nil {
		fail(w, 404, "节点不可用")
		return
	}
	reason := ""
	if !enabled || !online {
		reason = "节点未启用或已离线"
	} else if _, _, e := terminalKey(s.sshDir(), id); e != nil {
		reason = "此节点尚未配对或密钥不可用，请检查主机公钥和授权"
	}
	writeJSON(w, 200, map[string]any{"name": name, "reason": reason, "verified": s.sshAccess.recent(key, time.Now(), false)})
}

// Provision the pinned host once, without exposing the client private key.
func (s *Server) provisionTerminal(id int64, host ssh.PublicKey) (string, error) {
	dir := s.sshDir()
	if !filepath.IsAbs(dir) {
		return "", os.ErrPermission
	}
	a := &s.sshAccess
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if info, e := os.Lstat(dir); e != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return "", os.ErrPermission
	}
	name := strconv.FormatInt(id, 10)
	path := filepath.Join(dir, name+".key")
	if _, e := os.Lstat(path); os.IsNotExist(e) {
		if _, e = os.Lstat(filepath.Join(dir, name+".host")); !os.IsNotExist(e) {
			return "", os.ErrExist
		}
		_, priv, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			return "", e
		}
		block, e := ssh.MarshalPrivateKey(priv, "nekopass")
		if e != nil {
			return "", e
		}
		if e = atomicUpdateFile(dir, name+".key", pem.EncodeToMemory(block)); e != nil {
			return "", e
		}
	}
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0037 != 0 {
		return "", os.ErrPermission
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		return "", e
	}
	signer, e := ssh.ParsePrivateKey(raw)
	clear(raw)
	if e != nil {
		return "", e
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return "", os.ErrInvalid
	}

	hostPath := filepath.Join(dir, name+".host")
	if _, err := os.Lstat(hostPath); os.IsNotExist(err) {
		if err = atomicUpdateFile(dir, name+".host", ssh.MarshalAuthorizedKey(host)); err != nil {
			return "", err
		}
	} else {
		_, pinned, e := terminalKey(dir, id)
		if e != nil || ssh.FingerprintSHA256(pinned) != ssh.FingerprintSHA256(host) {
			return "", os.ErrPermission
		}
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), nil
}
func (s *StreamServer) PairTerminal(ctx context.Context, msg *pb.TerminalFrame) (*pb.TerminalFrame, error) {
	denied := status.Error(codes.PermissionDenied, "terminal pairing unavailable")
	token, e := agentToken(ctx)
	if e != nil || !validNodeToken(token) || len(msg.Data) > 512 {
		return nil, denied
	}
	host, _, opts, rest, e := ssh.ParseAuthorizedKey(msg.Data)
	if e != nil || len(opts) > 0 || len(rest) > 0 || host.Type() != ssh.KeyAlgoED25519 {
		return nil, denied
	}
	node, e := s.Server.query.FindNodeByToken(ctx, Hash(token))
	if e != nil || node.ID <= 0 || !node.Enabled {
		return nil, denied
	}
	key, e := s.Server.provisionTerminal(node.ID, host)
	if e != nil {
		return nil, denied
	}
	return &pb.TerminalFrame{Data: []byte(key)}, nil
}
