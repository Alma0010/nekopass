package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nekopass/nekopass/internal/handshakereplay"
	pb "github.com/nekopass/nekopass/internal/protocol"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func Run(ctx context.Context, e *Engine, server, token string) error {
	if token == "" || server == "" {
		return errors.New("server and node token required")
	}
	target, transport, err := controlEndpoint(server)
	if err != nil {
		return err
	}
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(transport), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(16<<20), grpc.MaxCallSendMsgSize(16<<20)))
	if err != nil {
		return err
	}
	defer conn.Close()
	client := pb.NewControlClient(conn)
	// Services without the uninstall helper still need a stable metering identity.
	if e.uninstallInstance == "" && e.forwardingDir != "" {
		if raw, err := os.ReadFile("/etc/machine-id"); err == nil && len(strings.TrimSpace(string(raw))) == 32 {
			id := sha256.Sum256([]byte("nekopass-meter:" + e.forwardingDir + ":" + strings.TrimSpace(string(raw))))
			e.meteringInstance = hex.EncodeToString(id[:])
		}
	}
	e.cache = newForwardingCache(e.forwardingDir, server, token)
	ctx, cancel := context.WithCancel(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token))
	defer cancel()
	e.mu.Lock()
	e.replay = &sharedHandshakeClaims{ctx: ctx, client: client, local: handshakereplay.NewMemory()}
	e.mu.Unlock()
	usageErrors := make(chan error, 1)
	usageDone := make(chan struct{})
	go func() {
		defer close(usageDone)
		if err := e.sendTraffic(ctx, client); err != nil {
			usageErrors <- err
			cancel()
		}
	}()
	go e.collectProbe(ctx)
	for ctx.Err() == nil {
		err = runSession(ctx, e, client, server)
		if status.Code(err) == codes.Unauthenticated {
			e.cache.clear()
			e.Close()
			return errors.New("node token rejected by the panel; forwarding stopped")
		}
		if ctx.Err() != nil {
			break
		}
		switch status.Code(err) {
		case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled, codes.Unknown, codes.Internal:
			e.restoreOffline()
		}
		slog.Warn("control connection interrupted; keeping last received forwarding configuration", "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	// Stop writers and join the periodic sender before a final, bounded flush.
	e.Close()
	<-usageDone
	select {
	case err := <-usageErrors:
		e.cache.clear()
		return err
	default:
	}
	if e.usage.batchCount(true) > 0 {
		final, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		if err := e.flushTraffic(final, client, true); err != nil {
			if status.Code(err) == codes.Unauthenticated {
				e.cache.clear()
			}
			slog.Warn("shutdown with unconfirmed traffic", "error", err)
		}
	}
	return nil
}

func runSession(parent context.Context, e *Engine, client pb.ControlClient, server string) error {
	ctx, cancel := context.WithCancel(terminalContext(parent, nil))
	defer cancel()
	connectTimer := time.AfterFunc(8*time.Second, cancel)
	stream, err := client.Connect(ctx)
	connectTimer.Stop()
	if err != nil {
		return err
	}
	// Each stream exchange acknowledges the previous observations. On reconnect
	// the first report includes all current samples, including any missed reply.
	var sent map[int64]*pb.DDNSStatus
	previews := make(chan *pb.DDNSPreviewResult, 1)
	diagnostics := make(chan *pb.RuleDiagnosticResult, 1)
	var lastPublicIPChecked int64
	// The sampler publishes a fresh, immutable object for each reading.
	// Keep the acknowledgement local to this stream so reconnects resend it.
	var lastProbe *pb.Probe
	for {
		report, err := e.Report()
		if err != nil {
			return err
		}
		report.TrafficGeneration = e.usage.lease()
		report.MeteringInstance = e.meteringInstance
		if report.Probe == lastProbe {
			report.Probe = nil
		}
		if report.PublicIp != nil && report.PublicIp.CheckedUnix <= lastPublicIPChecked {
			report.PublicIp = nil
		}
		select {
		case report.RuleDiagnostic = <-diagnostics:
		default:
		}
		select {
		case report.DdnsPreview = <-previews:
		default:
		}
		if len(report.DdnsReports) > 0 || len(sent) > 0 {
			next := make(map[int64]*pb.DDNSStatus, len(report.DdnsReports))
			changed := report.DdnsReports[:0]
			for _, s := range report.DdnsReports {
				next[s.TaskId] = s
				if sent[s.TaskId] != s {
					changed = append(changed, s)
				}
			}
			report.DdnsReports = changed
			sent = next
		}
		// Cancel an unresponsive stream rather than trusting TCP keepalive indefinitely.
		watchdog := time.AfterFunc(8*time.Second, cancel)
		if err = stream.Send(report); err != nil {
			watchdog.Stop()
			return err
		}
		config, err := stream.Recv()
		watchdog.Stop()
		if err != nil {
			return err
		}
		if !e.usage.bind(config.TrafficGeneration) {
			return status.Error(codes.FailedPrecondition, "panel must support the current traffic generation")
		}
		if nonce := config.TerminalNonce; nonce != "" {
			config.TerminalNonce = ""
			startTerminal(ctx, client, server, nonce)
		}
		if err = e.applyLive(config); err != nil {
			return err
		}
		if report.Probe != nil {
			lastProbe = report.Probe
		}
		if report.PublicIp != nil {
			lastPublicIPChecked = report.PublicIp.CheckedUnix
		}
		if err = e.stageUninstall(config.UninstallTicket); err != nil {
			return err
		}
		if task := config.DdnsPreview; task != nil {
			e.previewDDNS(ctx, task, previews)
		}
		if task := config.RuleDiagnostic; task != nil {
			e.startRuleDiagnostic(ctx, task, server, diagnostics)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (e *Engine) sendTraffic(ctx context.Context, client pb.ControlClient) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var lastWarning time.Time
	var ticks int
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		ticks++
		err := e.flushTraffic(ctx, client, ticks%5 == 0)
		if status.Code(err) == codes.Unauthenticated {
			return errors.New("node token rejected by the panel; forwarding stopped")
		}
		if err != nil && ctx.Err() == nil && time.Since(lastWarning) >= 30*time.Second {
			slog.Warn("traffic batch not acknowledged; will retry", "error", err)
			lastWarning = time.Now()
		}
	}
}

func (e *Engine) flushTraffic(ctx context.Context, client pb.ControlClient, flush bool) error {
	for range e.usage.batchCount(flush) {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := e.usage.next()
		if batch == nil {
			break
		}
		request, cancel := context.WithTimeout(ctx, 8*time.Second)
		receipt, err := client.ReportTraffic(request, batch)
		cancel()
		if err != nil {
			return err
		}
		if !e.usage.acknowledge(receipt) {
			return errors.New("unexpected traffic receipt")
		}
	}
	return nil
}

type sharedHandshakeClaims struct {
	ctx        context.Context
	client     pb.ControlClient
	local      *handshakereplay.Memory
	retryAfter atomic.Int64
}

func (s *sharedHandshakeClaims) Claim(digest [32]byte, expires int64) (bool, error) {
	if err := s.ctx.Err(); err != nil {
		return false, err
	}
	claimed, err := s.local.Claim(digest, expires)
	if err != nil || !claimed {
		return claimed, err
	}
	if time.Now().UnixNano() < s.retryAfter.Load() {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()
	reply, err := s.client.ClaimHandshake(ctx, &pb.HandshakeClaim{Digest: digest[:], ExpiresUnix: expires})
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Unknown:
		// A running node continues using its replay window while the panel is unreachable.
		s.retryAfter.Store(time.Now().Add(time.Second).UnixNano())
		return true, nil
	}
	return reply.GetClaimed(), err
}
