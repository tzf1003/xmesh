package hosted

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type agentChannel struct {
	ctx        context.Context
	cancel     context.CancelFunc
	conn       *websocket.Conn
	replies    <-chan saaswire.Reply
	busy       sync.Mutex
	generation uint64
}

func (p *Platform) agentRelay(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" || len(r.TLS.PeerCertificates) != 1 || len(r.Header.Values("Origin")) != 0 || r.URL.RawQuery != "" || r.Header.Get("Sec-WebSocket-Protocol") != saaswire.Protocol {
		reject(w, 401, "device_identity_required")
		return
	}
	t, err := p.getTenant(r.PathValue("tenant"))
	if err != nil {
		reject(w, 401, "device_unavailable")
		return
	}
	cert := r.TLS.PeerCertificates[0]
	grant, err := t.trust.VerifyCertificate(cert, "")
	if err != nil {
		reject(w, 401, "unbound_device")
		return
	}
	id := grant.Document.DeviceID
	if !t.reg.active(t.id, id) {
		reject(w, 401, "unbound_device")
		return
	}
	if !t.inPlan(id) || !t.admit(r.Context(), TenantContext{TenantID: t.id, DeviceID: id}, "agent.relay") {
		reject(w, 429, "relay_limit")
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{saaswire.Protocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	ch := &agentChannel{ctx: ctx, cancel: cancel, conn: ws, replies: saaswire.Pump[saaswire.Reply](ctx, cancel, ws), generation: grant.Generation}
	t.enrollment.Lock()
	current, ok := t.trust.Find(id)
	if !ok || current.Generation != grant.Generation || !t.reg.active(t.id, id) {
		t.enrollment.Unlock()
		return
	}
	if t.agents == nil {
		t.agents = make(map[string]*agentChannel)
	}
	if old := t.agents[id]; old != nil {
		old.cancel()
	}
	t.agents[id] = ch
	t.enrollment.Unlock()
	defer func() {
		t.enrollment.Lock()
		defer t.enrollment.Unlock()
		if t.agents[id] == ch {
			t.closeLeasesLocked(id)
			delete(t.agents, id)
		}
	}()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			ping, stop := context.WithTimeout(ctx, 8*time.Second)
			err := ws.Ping(ping)
			stop()
			if err != nil {
				return
			}
		}
	}
}

// Platform.manage authenticates the owner and checks the expected origin.
func readAgentBody(r *http.Request, out any) bool {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || len(r.Header.Values("Origin")) != 1 || r.URL.RawQuery != "" ||
		len(r.Header.Values("Content-Type")) != 1 || media != "application/json" || err != nil ||
		params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		return false
	}
	raw, err := io.ReadAll(r.Body)
	return err == nil && saaswire.Decode(raw, out)
}

// Only the tenant account session may use this endpoint. OAuth clients do not
// receive management rights, even when the device grants every workspace tool.
func (t *tenant) manageAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceID  string          `json:"device_id"`
		Action    string          `json:"action"`
		Input     json.RawMessage `json:"input"`
		RequestID json.RawMessage `json:"request_id"`
	}
	var requestID string
	if !readAgentBody(r, &in) || in.DeviceID == "" || in.RequestID != nil && (in.Action == "status" ||
		json.Unmarshal(in.RequestID, &requestID) != nil || !commandIDPattern.MatchString(requestID)) {
		reject(w, 400, "invalid_request")
		return
	}
	cmd := saaswire.Command{ID: requestID, Action: in.Action, Input: in.Input}
	if cmd.ID == "" {
		cmd.ID = newTraceID()
	}
	input := cmd.Parse()
	if input == nil {
		reject(w, 400, "invalid_request")
		return
	}
	id := in.DeviceID
	key, ok := t.authorizeCommand(w, r, id, cmd.ID, cmd.Action)
	if !ok || r.Context().Err() != nil {
		return
	}
	tracked := requestID != ""
	ch, previous := t.beginCommand(key, tracked, cmd.Action, input)
	if ch == nil {
		previous.respond(w)
		return
	}
	defer ch.busy.Unlock()
	if cmd.Action == "pi.chat" && t.billing.Admit(t.id) != nil {
		if tracked {
			t.enrollment.Lock()
			delete(t.results, key) // admission failed before submission
			t.enrollment.Unlock()
		}
		reject(w, 429, "quota_unavailable")
		return
	}
	parent := r.Context()
	if tracked {
		// A browser disconnect must not discard a device's pending reply.
		// exchange still bounds the operation by the channel and its timeout.
		parent = ch.ctx
	}
	reply := t.exchange(parent, id, ch, cmd)
	slog.Info("agent management", "action", cmd.Action, "trace_id", cmd.ID, "tenant", t.id, "device", id, "success", reply.Error == "")
	if reply.Error == "" && cmd.Action == "pi.chat" {
		if err := t.billing.Record(t.id, int64(len(cmd.Input)), int64(len(reply.Result))); err != nil {
			slog.Warn("usage write failed")
		}
	}
	// Billing can block on storage. Check the grant again before returning
	// or publishing a reply from the device.
	outcome := t.finishCommand(key, tracked, ch, reply)
	if outcome.State == "unknown" {
		// The console uses the transport error to initiate a result lookup.
		reject(w, 409, "agent_unavailable")
		return
	}
	outcome.respond(w)
}

// The caller holds ch.busy. Never retransmit a submitted command.
func (t *tenant) exchange(parent context.Context, id string, ch *agentChannel, cmd saaswire.Command) saaswire.Reply {
	bad := saaswire.Reply{ID: cmd.ID, Error: "agent_unavailable"}
	ctx, cancel := context.WithTimeout(parent, saaswire.Timeout)
	defer cancel()
	stop := context.AfterFunc(ch.ctx, cancel)
	defer stop()
	if ch.ctx.Err() != nil || !t.reg.active(t.id, id) {
		return bad
	}
	if saaswire.Send(ctx, ch.conn, cmd) != nil {
		ch.cancel()
		return bad
	}
	select {
	case <-ctx.Done():
		ch.cancel()
		return bad
	case r := <-ch.replies:
		if r.ID != cmd.ID || ch.ctx.Err() != nil || !t.reg.active(t.id, id) || r.Error == "" && (len(r.Result) == 0 || r.Result[0] != '{') {
			ch.cancel()
			return bad
		}
		return r
	}
}
