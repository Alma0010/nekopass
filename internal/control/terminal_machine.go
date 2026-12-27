package control

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc/metadata"
)

type terminalPresence struct {
	node                int64
	machine, pin, label string
}
type terminalChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Pin   string `json:"pin"`
	scope string
}

func terminalMachine(values []string) (string, bool) {
	if len(values) == 0 {
		return "", true
	} // legacy
	if len(values) != 1 || len(values[0]) != 64 || strings.ToLower(values[0]) != values[0] {
		return "", false
	}
	_, err := hex.DecodeString(values[0])
	return values[0], err == nil
}
func terminalBase(id int64, machine string) string {
	name := strconv.FormatInt(id, 10)
	if machine != "" {
		name += "." + machine
	}
	return name
}

// Track authenticated streams, not historical usage records. Removing an
// old connection must never unregister its replacement during reconnect.
func (t *terminalRegistry) register(ctx context.Context, id int64, machine string) func() {
	p := &terminalPresence{node: id, machine: machine}
	if pins := metadata.ValueFromIncomingContext(ctx, "terminal-pin"); len(pins) == 1 && len(pins[0]) <= 64 {
		p.pin = pins[0]
	}
	if labels := metadata.ValueFromIncomingContext(ctx, "terminal-label"); len(labels) == 1 && len(labels[0]) <= 253 {
		p.label = labels[0]
	}
	t.mu.Lock()
	if t.live == nil {
		t.live = make(map[*terminalPresence]struct{})
	}
	t.live[p] = struct{}{}
	t.mu.Unlock()
	return func() { t.mu.Lock(); delete(t.live, p); t.mu.Unlock() }
}

// A missing half of a scoped pair is a revocation, never a legacy fallback.
func terminalScope(dir string, id int64, machine, pin string) string {
	if machine == "" {
		return ""
	}
	for _, ext := range []string{".host", ".key"} {
		if _, e := os.Lstat(filepath.Join(dir, terminalBase(id, machine)+ext)); !os.IsNotExist(e) {
			return machine
		}
	}
	if _, host, e := terminalKey(dir, id, ""); e == nil && ssh.FingerprintSHA256(host) == pin {
		return ""
	}
	return machine
}
func (s *Server) terminalChoices(id int64) []terminalChoice {
	t := &s.terminals
	t.mu.Lock()
	peers := map[string]terminalPresence{}
	for p := range t.live {
		if p.node != id {
			continue
		}
		if prev, ok := peers[p.machine]; ok && (prev.node == 0 || prev.pin != p.pin) {
			peers[p.machine] = terminalPresence{}
			continue
		}
		peers[p.machine] = *p
	}
	t.mu.Unlock()
	dir := s.sshDir()
	choices := []terminalChoice{}
	for machine, p := range peers {
		if p.node == 0 {
			continue
		}
		scope := terminalScope(dir, id, machine, p.pin)
		_, host, e := terminalKey(dir, id, scope)
		if e != nil {
			continue
		}
		pin := ssh.FingerprintSHA256(host)
		if machine != "" && pin != p.pin {
			continue
		}
		label := p.label
		if machine == "" {
			label = "旧版 Agent"
		} else if label == "" {
			label = "主机"
		}
		choices = append(choices, terminalChoice{machine, label, pin, scope})
	}
	sort.Slice(choices, func(i, j int) bool { return choices[i].ID < choices[j].ID })
	return choices
}
