package control

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"
	"golang.org/x/time/rate"
)

func terminalOrigin(r *http.Request) bool {
	return r.Host != "" && len(r.Header.Values("Origin")) == 1 && r.Header.Get("Origin") == "https://"+r.Host && len(r.Header.Values("Authorization")) == 0 && r.URL.RawQuery == ""
}

func terminalKey(dir string, id int64) (ssh.Signer, ssh.PublicKey, error) {
	if !filepath.IsAbs(dir) || id <= 0 {
		return nil, nil, os.ErrPermission
	}
	base := filepath.Join(dir, strconv.FormatInt(id, 10))
	read := func(name string) ([]byte, error) {
		info, err := os.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 || info.Mode().Perm()&0037 != 0 {
			return nil, os.ErrPermission
		}
		return os.ReadFile(name)
	}
	raw, err := read(base + ".key")
	if err != nil {
		return nil, nil, err
	}
	signer, err := ssh.ParsePrivateKey(raw)
	clear(raw)
	if err != nil {
		return nil, nil, err
	}
	pub, err := read(base + ".host")
	if err != nil {
		return nil, nil, err
	}
	key, _, _, rest, err := ssh.ParseAuthorizedKey(pub)
	if err != nil || len(rest) > 0 || key.Type() != ssh.KeyAlgoED25519 {
		return nil, nil, os.ErrInvalid
	}
	return signer, key, nil
}

func (s *Server) terminal(w http.ResponseWriter, r *http.Request) {
	dir := s.sshDir()
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	cookie, ce := r.Cookie(s.sessionCookieName(r))
	if !s.requestHTTPS(r) || !terminalOrigin(r) || ce != nil || cookie.Value == "" || err != nil || id <= 0 || !current(r).IsAdmin || !filepath.IsAbs(dir) {
		fail(w, 403, "终端不可用")
		return
	}
	user := current(r)
	ip := s.clientIP(r)
	log := slog.With("user_id", user.ID, "node_id", id, "source_ip", ip)
	if !s.allowLogin("ip:terminal:"+ip, time.Now(), 8) || !s.allowLogin(fmt.Sprintf("terminal:%d", user.ID), time.Now(), 10) {
		fail(w, 429, "请稍后重试")
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(256)
	ctx, cancel := context.WithTimeout(r.Context(), terminalLimit)
	defer cancel()
	auth, stop := context.WithTimeout(ctx, 10*time.Second)
	typ, pwd, err := ws.Read(auth)
	stop()
	if err != nil {
		return
	}
	key := s.verificationKey(r)
	fresh := len(pwd) != 0
	if !fresh {
		if typ != websocket.MessageText || !s.sshAccess.recent(key, time.Now(), false) {
			ws.Close(4401, "请验证管理员密码")
			return
		}
	} else {
		defer clear(pwd)
		select {
		case s.loginWorkers <- struct{}{}:
		default:
			return
		}
		ok := typ == websocket.MessageText && len(pwd) >= 12 && len(pwd) <= 72 && bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), pwd) == nil
		clear(pwd)
		<-s.loginWorkers
		if !ok {
			log.Warn("WebSSH reauthentication failed")
			ws.Close(4401, "验证失败")
			return
		}
	}
	signer, host, err := terminalKey(dir, id)
	if err != nil {
		ws.Close(4403, "主控尚未授权此节点")
		return
	}
	sessionHash := Hash(cookie.Value)
	validate := func() bool {
		q, done := context.WithTimeout(ctx, 2*time.Second)
		defer done()
		var valid bool
		err := s.Pool.QueryRow(q, `SELECT EXISTS(SELECT 1 FROM sessions s JOIN users u ON s.user_id=u.id JOIN nodes n ON n.id=$1 WHERE n.enabled AND u.id=$2 AND u.enabled AND u.is_admin AND u.password_hash=$3 AND s.token_hash=$4 AND (s.expires_at IS NULL OR s.expires_at>now()))`, id, user.ID, user.PasswordHash, sessionHash).Scan(&valid)
		return err == nil && valid
	}
	if !validate() {
		return
	}
	c, cleanup := s.terminals.open(ctx, id)
	if c == nil {
		ws.Close(4429, "终端数量已达上限")
		return
	}
	defer cleanup()
	log.Info("WebSSH connecting")
	defer log.Info("WebSSH disconnected")
	onCancel := context.AfterFunc(ctx, func() { c.Close(); ws.CloseNow() })
	defer onCancel()
	var last atomic.Int64
	start := time.Now()
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if time.Since(start)-time.Duration(last.Load()) > 10*time.Minute || !validate() {
					cancel()
					return
				}
				k, h, e := terminalKey(dir, id)
				if e != nil || !bytes.Equal(k.PublicKey().Marshal(), signer.PublicKey().Marshal()) || !bytes.Equal(h.Marshal(), host.Marshal()) {
					cancel()
					return
				}
			}
		}
	}()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	cc, ch, rq, err := ssh.NewClientConn(c, "localhost:22", terminalConfig(signer, host))
	if err != nil {
		log.Warn("WebSSH handshake failed")
		ws.Close(4404, "请检查 Agent 授权、SSH 公钥和主机指纹")
		return
	}
	client := ssh.NewClient(cc, ch, rq)
	defer client.Close()
	sh, err := client.NewSession()
	if err != nil {
		return
	}
	input, err := sh.StdinPipe()
	if err != nil {
		return
	}
	sh.Stdout = terminalWriter{ctx, ws}
	sh.Stderr = sh.Stdout
	if sh.RequestPty("xterm-256color", 24, 80, ssh.TerminalModes{}) != nil || !validate() || sh.Shell() != nil {
		return
	}
	c.SetDeadline(time.Time{})
	if fresh {
		s.sshAccess.recent(key, time.Now(), true)
	}
	log.Info("WebSSH opened", "login", "root")
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				timer := time.AfterFunc(10*time.Second, cancel)
				_, _, e := client.SendRequest("keepalive@openssh.com", true, nil)
				timer.Stop()
				if e != nil {
					cancel()
					return
				}
			}
		}
	}()
	go func() { sh.Wait(); cancel() }()
	ws.SetReadLimit(32769)
	limit := rate.NewLimiter(150, 300)
	for {
		typ, data, e := ws.Read(ctx)
		if e != nil || typ != websocket.MessageBinary || !limit.Allow() {
			return
		}
		if len(data) == 1 && data[0] == 2 {
			continue
		}
		if err = terminalInput(data, input, sh.WindowChange); err != nil {
			return
		}
		if data[0] == 0 {
			last.Store(int64(time.Since(start)))
		}
	}
}

type terminalWriter struct {
	ctx context.Context
	ws  *websocket.Conn
}

func (w terminalWriter) Write(p []byte) (int, error) {
	ctx, stop := context.WithTimeout(w.ctx, 10*time.Second)
	defer stop()
	if err := w.ws.Write(ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}
func terminalInput(p []byte, in io.Writer, resize func(int, int) error) error {
	if len(p) > 1 && len(p) <= 32769 && p[0] == 0 {
		_, e := in.Write(p[1:])
		return e
	}
	if len(p) == 5 && p[0] == 1 {
		rows, cols := int(binary.BigEndian.Uint16(p[1:])), int(binary.BigEndian.Uint16(p[3:]))
		if rows > 0 && rows <= 300 && cols > 0 && cols <= 600 {
			return resize(rows, cols)
		}
	}
	return errors.New("invalid terminal frame")
}

func terminalConfig(signer ssh.Signer, host ssh.PublicKey) *ssh.ClientConfig {
	return &ssh.ClientConfig{User: "root", HostKeyAlgorithms: []string{ssh.KeyAlgoED25519}, HostKeyCallback: ssh.FixedHostKey(host), Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}}
}
