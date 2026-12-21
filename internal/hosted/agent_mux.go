package hosted

import (
	"context"
	"encoding/json"
	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/saaswire"
	"net/http"
	"sync"
	"time"
)

// One reader demultiplexes v2 replies. A cancelled browser never takes the
// management channel (or other concurrent device operations) down with it.
type agentMux struct {
	sync.Mutex
	report  *saaswire.Heartbeat
	slots   chan struct{}
	pending map[string]*subscription
}
type subscription struct {
	replies chan saaswire.Reply
	cancel  context.CancelFunc
}

func (ch *agentChannel) reserve() bool {
	if ch.mux == nil {
		return ch.busy.TryLock()
	}
	select {
	case ch.mux.slots <- struct{}{}:
		return true
	default:
		return false
	}
}
func (ch *agentChannel) release() {
	if ch.mux == nil {
		ch.busy.Unlock()
		return
	}
	<-ch.mux.slots
}
func (ch *agentChannel) startMux() {
	m := &agentMux{slots: make(chan struct{}, 12), pending: make(map[string]*subscription)}
	ch.mux = m
	ch.conn.SetReadLimit(saaswire.MaxMessage)
	go func() {
		defer ch.cancel()
		for {
			typ, raw, err := ch.conn.Read(ch.ctx)
			var r saaswire.Reply
			if err != nil || typ != websocket.MessageBinary || !saaswire.Decode(raw, &r) || r.ID == "" {
				return
			}
			if r.ID == "event.status" {
				var v saaswire.Heartbeat
				if !saaswire.Decode(r.Result, &v) || len(v.Version) > 96 || len(v.ConnectorState) > 32 {
					continue
				}
				v.ReportedAt = time.Now().UTC()
				v.Protocol = saaswire.ProtocolV2
				m.Lock()
				m.report = &v
				m.Unlock()
				continue
			}
			m.Lock()
			sub := m.pending[r.ID]
			m.Unlock()
			if sub != nil {
				select {
				case sub.replies <- r:
				default:
					sub.cancel()
				}
			}
		}
	}()
}
func (t *tenant) streamExchange(parent context.Context, id string, ch *agentChannel, cmd saaswire.Command, emit func(string) error) saaswire.Reply {
	bad := saaswire.Reply{ID: cmd.ID, Error: "agent_unavailable"}
	ctx, cancel := context.WithTimeout(parent, saaswire.CommandTimeout(cmd.Action))
	defer cancel()
	stop := context.AfterFunc(ch.ctx, cancel)
	defer stop()
	m := ch.mux
	sub := &subscription{make(chan saaswire.Reply, 256), cancel}
	m.Lock()
	if m.pending[cmd.ID] != nil {
		m.Unlock()
		bad.Error = "agent_busy"
		return bad
	}
	m.pending[cmd.ID] = sub
	m.Unlock()
	defer func() { m.Lock(); delete(m.pending, cmd.ID); m.Unlock() }()
	active := func() bool {
		t.enrollment.Lock()
		defer t.enrollment.Unlock()
		return ch.ctx.Err() == nil && t.agents[id] == ch && t.currentCommandLocked(commandKey{id, ch.generation, cmd.ID})
	}
	if ctx.Err() != nil || !active() || saaswire.Send(ctx, ch.conn, cmd) != nil {
		return bad
	}
	done := false
	defer func() {
		if !done && ch.ctx.Err() == nil {
			_ = saaswire.Send(ch.ctx, ch.conn, saaswire.Command{ID: cmd.ID, Action: "control.cancel", Input: json.RawMessage(`{}`)})
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return bad
		case r := <-sub.replies:
			if !active() {
				return bad
			}
			if r.Delta != "" {
				if emit == nil || len(r.Result) > 0 || r.Error != "" || emit(r.Delta) != nil {
					return bad
				}
				continue
			}
			if r.Error == "" && (len(r.Result) == 0 || r.Result[0] != '{') {
				return bad
			}
			done = true
			if r.Error == "" && (cmd.Action == "service.relaunch" || cmd.Action == "update.apply") {
				_ = saaswire.Send(ctx, ch.conn, saaswire.Command{ID: cmd.ID, Action: "control.received", Input: json.RawMessage(`{}`)})
			}
			return r
		}
	}
}
func internalAction(cmd saaswire.Command) bool {
	if in, ok := cmd.Parse().(saaswire.UpdateInput); ok && in.Version != "" && cmd.Action == "update.apply" {
		return true
	}
	switch cmd.Action {
	case "pi.deploy", "pi.remove", "pi.send", "ci.install", "ci.takeover":
		return true
	}
	if in, ok := cmd.Parse().(saaswire.CIRequest); ok {
		return in.Source.Secret != "" || cmd.Action == "ci.bind" || cmd.Action == "ci.unbind"
	}
	return false
}
func (t *tenant) chat(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Device string          `json:"device_id"`
		ID     string          `json:"request_id"`
		Action string          `json:"action"`
		Input  json.RawMessage `json:"input"`
	}
	if !readAgentBody(r, &in) || in.Action != "pi.send" || !commandIDPattern.MatchString(in.ID) {
		reject(w, 400, "invalid_request")
		return
	}
	cmd := saaswire.Command{ID: in.ID, Action: in.Action, Input: in.Input}
	input := cmd.Parse()
	if input == nil {
		reject(w, 400, "invalid_request")
		return
	}
	key, ok := t.authorizeCommand(w, r, in.Device, in.ID, in.Action)
	if !ok {
		return
	}
	ch, prev := t.beginCommand(key, true, cmd.Action, input)
	if ch == nil {
		if prev.Error != "" || prev.State != "complete" {
			prev.respond(w)
			return
		}
		reject(w, 409, "already_sent")
		return
	}
	defer ch.release()
	if ch.mux == nil || t.billing.Admit(t.id) != nil {
		t.enrollment.Lock()
		t.abandonCommandLocked(key)
		t.enrollment.Unlock()
		if ch.mux == nil {
			reject(w, 409, "upgrade_required")
		} else {
			reject(w, 429, "quota_unavailable")
		}
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Accel-Buffering", "no")
	enc := json.NewEncoder(w)
	rc := http.NewResponseController(w)
	sent := 0
	reply := t.streamExchange(r.Context(), in.Device, ch, cmd, func(delta string) error {
		sent += len(delta)
		if err := enc.Encode(map[string]string{"delta": delta}); err != nil {
			return err
		}
		return rc.Flush()
	})
	if sent > 0 || reply.Error == "" {
		if t.billing.Record(t.id, int64(len(in.Input)), int64(max(sent, len(reply.Result)))) != nil {
			reply.Error = "quota_unavailable"
		}
	}
	// The console reads history on the device. Keep only a deduplication receipt.
	receipt := reply
	receipt.Result = json.RawMessage(`{"sent":true}`)
	v := t.finishCommand(key, true, ch, receipt)
	if v.State == "unknown" {
		v.Error = "agent_unavailable"
	}
	if v.Error != "" {
		_ = enc.Encode(map[string]string{"error": v.Error})
		return
	}
	_ = enc.Encode(map[string]json.RawMessage{"result": reply.Result})
}
