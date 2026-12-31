package hosted

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type agentChannel struct {
	mux        *agentMux
	ctx        context.Context
	cancel     context.CancelFunc
	conn       *websocket.Conn
	replies    <-chan saaswire.Reply
	busy       sync.Mutex
	generation uint64
}

func (p *Platform) agentRelay(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" || len(r.TLS.PeerCertificates) != 1 || len(r.Header.Values("Origin")) != 0 || r.URL.RawQuery != "" || r.Header.Get("Sec-WebSocket-Protocol") != saaswire.Protocol && r.Header.Get("Sec-WebSocket-Protocol") != saaswire.ProtocolV2 {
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
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{saaswire.ProtocolV2, saaswire.Protocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	ch := &agentChannel{ctx: ctx, cancel: cancel, conn: ws, generation: grant.Generation}
	if ws.Subprotocol() == saaswire.ProtocolV2 {
		ch.startMux(func(m saaswire.Metrics) {
			t.enrollment.Lock()
			current := t.agents[id] == ch
			t.enrollment.Unlock()
			if current && t.control != nil {
				t.control.recordMetrics(t.id, id, grant.Generation, m)
			}
		}, func(a saaswire.PiAdmission) { t.piAdmission(ch, id, a) })
	} else {
		ch.replies = saaswire.Pump[saaswire.Reply](ctx, cancel, ws)
	}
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
	if t.control != nil {
		t.control.notify()
	}
	t.enrollment.Unlock()
	defer func() {
		t.enrollment.Lock()
		defer t.enrollment.Unlock()
		if t.agents[id] == ch {
			t.closeLeasesLocked(id)
			if ch.mux != nil {
				ch.mux.Lock()
				if report := ch.mux.report; report != nil && report.Version != "" {
					if t.lastReport == nil {
						t.lastReport = map[string]cachedReport{}
					}
					t.lastReport[id] = cachedReport{ch.generation, report.Version}
				}
				ch.mux.Unlock()
			}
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
	if r.URL.Path == "/v1/pi/sessions" && !strings.HasPrefix(in.Action, "pi.") {
		reject(w, 400, "invalid_request")
		return
	}
	if pathID := r.PathValue("id"); pathID != "" && (pathID != in.DeviceID || (in.Action != "status" && ((strings.HasSuffix(r.URL.Path, "/config") && !strings.HasPrefix(in.Action, "config.")) || (strings.HasSuffix(r.URL.Path, "/connector") && !strings.HasPrefix(in.Action, "connector."))))) {
		reject(w, 400, "invalid_request")
		return
	}
	cmd := saaswire.Command{ID: requestID, Action: in.Action, Input: in.Input}
	if cmd.ID == "" {
		cmd.ID = newTraceID()
	}
	input := cmd.Parse()
	// Repository-based unbind is a legacy Agent operation. The fleet's
	// ID-based removal uses ci.remove on the wire, including older v2 Agents.
	if _, byID := input.(saaswire.CIRequest); byID && cmd.Action == "ci.unbind" {
		cmd.Action = "ci.remove"
	}
	if check, ok := input.(saaswire.UpdateInput); ok && cmd.Action == "update.check" && check.Version != "" && (t.control == nil || check.Version != t.control.release) {
		reject(w, 409, "release_changed")
		return
	}
	if input == nil || internalAction(cmd) {
		reject(w, 400, "invalid_request")
		return
	}
	id := in.DeviceID
	key, ok := t.authorizeCommand(w, r, id, cmd.ID, cmd.Action)
	if !ok || r.Context().Err() != nil {
		return
	}
	if cmd.Action == "update.apply" {
		release := t.maintenance.enter(id, true)
		if release == nil {
			reject(w, 409, "agent_busy")
			return
		}
		defer release()
	}
	tracked := requestID != ""
	ch, previous := t.beginCommand(key, tracked, cmd.Action, input)
	if ch == nil {
		previous.respond(w)
		return
	}
	defer ch.release()
	if cmd.Action == "pi.chat" && t.billing.Admit(t.id) != nil {
		if tracked {
			t.enrollment.Lock()
			t.abandonCommandLocked(key) // admission failed before submission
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
	if cmd.Action == "pi.profiles" && reply.Error == "" {
		var fields map[string]json.RawMessage
		var names []string
		if json.Unmarshal(reply.Result, &fields) == nil && json.Unmarshal(fields["device_tools"], &names) == nil {
			allowed := t.piTools(key, "ask")
			fields["device_tools"] = asRaw(slices.DeleteFunc(names, func(name string) bool { return !slices.Contains(allowed, name) }))
			// Only the platform supplies the saved choice and revision.
			delete(fields, "device_mode")
			delete(fields, "mode_revision")
			if string(fields["supports_full_access"]) == "true" && t.control != nil {
				mode, err := t.control.readPiMode(t.control.db, t.id, key)
				if err != nil {
					reply.Error = "pi_tools_unavailable"
				} else {
					fields["device_mode"] = asRaw(mode.Mode)
					fields["mode_revision"] = asRaw(mode.Revision)
				}
			}
			delete(fields, "supports_full_access")
			reply.Result = asRaw(fields)
		}
	}
	slog.Info("agent management", "action", cmd.Action, "trace_id", cmd.ID, "tenant", t.id, "device", id, "success", reply.Error == "")
	if reply.Error == "" && cmd.Action == "pi.chat" {
		if err := t.billing.Record(t.id, int64(len(cmd.Input)), int64(len(reply.Result))); err != nil {
			slog.Warn("usage write failed")
		}
	}
	// Record the release before publishing a successful removal receipt.
	// Keep the original binding for task history and stale retry checks.
	if t.control != nil && cmd.Action == "ci.remove" && reply.Error == "" {
		if ci, ok := input.(saaswire.CIRequest); ok {
			if _, err := t.control.db.Exec(`UPDATE jobs SET released=1,payload=NULL,
				state=CASE WHEN state='unknown' THEN 'cancelled' ELSE state END
				WHERE tenant=? AND device=? AND generation=? AND binding=?
				AND (state='succeeded' OR (action='ci.takeover' AND state IN ('failed','unknown')))`,
				t.id, id, key.generation, ci.ID); err != nil {
				reply.Error = "audit_unavailable"
			}
		}
	}
	if t.control != nil && reply.Error == "" && strings.HasPrefix(cmd.Action, "ci.") {
		if ci, ok := input.(saaswire.CIRequest); ok && cmd.Action == "ci.remove" {
			t.control.removedCI(t.id, id, ci.ID)
		}
		if name, ok := t.runnerDevice(id); ok {
			t.control.observeCI(t.id, id, name, reply.Result)
		}
	}
	if t.control != nil && (cmd.Action == "ci.list" || cmd.Action == "ci.status") {
		t.control.unreadCI(t.id, id, reply.Error)
	}
	// Billing can block on storage. Check the grant again before returning
	// or publishing a reply from the device.
	outcome := t.finishCommand(key, tracked, ch, reply)
	if t.control != nil && cmd.Action != "status" {
		t.control.audit(t.id, cmd.ID, cmd.Action, id, outcome.State, outcome.Error)
	}
	if outcome.State == "unknown" {
		// The console uses the transport error to initiate a result lookup.
		reject(w, 409, "agent_unavailable")
		return
	}
	outcome.respond(w)
}

// The caller reserves a channel slot. Never retransmit a submitted command.
func (t *tenant) exchange(parent context.Context, id string, ch *agentChannel, cmd saaswire.Command) saaswire.Reply {
	if ch.mux != nil {
		return t.streamExchange(parent, id, ch, cmd, nil)
	}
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
