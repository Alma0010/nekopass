package control

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/nekopass/nekopass/internal/terminalws"
)

func (s *Server) nodeTerminal(w http.ResponseWriter, r *http.Request) {
	auth, ids := r.Header.Values("Authorization"), r.Header.Values("Terminal-Id")
	if !s.requestHTTPS(r) || r.Header.Get("Origin") != "" || len(auth) != 1 || !strings.HasPrefix(auth[0], "Bearer ") || len(auth[0]) <= 7 || len(ids) != 1 || len(ids[0]) != 64 {
		fail(w, 403, "终端不可用")
		return
	}
	q, stop := context.WithTimeout(r.Context(), 3*time.Second)
	node, err := s.query.FindNodeByToken(q, Hash(auth[0][7:]))
	stop()
	if err != nil || !node.Enabled {
		fail(w, 403, "终端不可用")
		return
	}
	machine, ok := terminalMachine(r.Header.Values("Terminal-Machine"))
	if !ok {
		fail(w, 403, "终端不可用")
		return
	}
	req := s.terminals.claim(node.ID, ids[0], machine)
	if req == nil {
		fail(w, 403, "终端不可用")
		return
	}
	defer req.pipe.Close()
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	terminalws.Bridge(req.ctx, ws, req.pipe, true)
}
