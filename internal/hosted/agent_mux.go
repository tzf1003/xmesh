package hosted

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// One reader demultiplexes v2 replies. A cancelled browser never takes the
// management channel (or other concurrent device operations) down with it.
type agentMux struct {
	sync.Mutex
	report  *saaswire.Heartbeat
	metrics func(saaswire.Metrics) // set before the reader starts
	slots   chan struct{}
	watches chan struct{}
	uploads chan struct{}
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
func (ch *agentChannel) startMux(metrics func(saaswire.Metrics), admit func(saaswire.PiAdmission)) {
	m := &agentMux{slots: make(chan struct{}, 12), watches: make(chan struct{}, piWatchSlots), uploads: make(chan struct{}, piAttachSlots), pending: make(map[string]*subscription), metrics: metrics}
	ch.mux = m
	ch.conn.SetReadLimit(saaswire.MaxMessage)
	// Admission touches storage, so it never runs on the reader.
	admissions := make(chan saaswire.PiAdmission, 128)
	for range 4 {
		go func() {
			for {
				select {
				case <-ch.ctx.Done():
					return
				case a := <-admissions:
					admit(a)
				}
			}
		}()
	}
	go func() {
		defer ch.cancel()
		var reported time.Time
		for {
			typ, raw, err := ch.conn.Read(ch.ctx)
			var r saaswire.Reply
			if err != nil || typ != websocket.MessageBinary || !saaswire.Decode(raw, &r) || r.ID == "" {
				return
			}
			if r.ID == saaswire.MetricsEvent {
				var v saaswire.Metrics
				// Reports arriving faster than any Agent sends them are dropped.
				if time.Since(reported) < reportEvery || !saaswire.Decode(r.Result, &v) || !v.Valid() {
					continue
				}
				reported = time.Now()
				v.SampledAt = reported.UTC()
				if m.metrics != nil {
					m.metrics(v)
				}
				continue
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
			if r.ID == saaswire.PiEventID {
				var a saaswire.PiAdmission
				if !saaswire.Decode(r.Result, &a) || !a.Valid() {
					continue
				}
				select {
				case admissions <- a:
				default:
					return // The device repeats them on a new connection.
				}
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
func (t *tenant) streamExchange(parent context.Context, id string, ch *agentChannel, cmd saaswire.Command, emit func(saaswire.Reply) error) saaswire.Reply {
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
			if r.Delta != "" || r.PiTool != nil || r.PiEvent != nil {
				if emit == nil || len(r.Result) > 0 || r.Error != "" ||
					r.PiTool != nil && (cmd.Action != "pi.send" || r.Delta != "") ||
					r.PiEvent != nil && (cmd.Action != "pi.watch" || r.PiTool != nil || r.Delta != "") || emit(r) != nil {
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
	case "pi.deploy", "pi.remove", "pi.send", "pi.start", "pi.watch", "ci.install", "ci.takeover":
		return true
	}
	if saaswire.PiAttachAction(cmd.Action) {
		return true
	}
	if in, ok := cmd.Parse().(saaswire.CIRequest); ok {
		return in.Source.Secret != "" || cmd.Action == "ci.bind" || cmd.Action == "ci.unbind"
	}
	return false
}

// Match the selected account workspace, including its per-alias terminal grant.
// Each command has one argv invocation and does not own a PTY.
func (t *tenant) piTools(key commandKey, mode string) []string {
	grant, ok := t.trust.Find(key.device)
	tools := []string{}
	if !ok || grant.Generation != key.generation || !oauth.Allows(t.piScopes, "", "devices_list", "") {
		return tools
	}
	c := saaswire.Config{Access: "readonly"}
	if saaswire.PiExecutionMode(mode) {
		c.Access = "developer"
	}
	for _, name := range c.PiTools(true) {
		scopeTool := name
		if saaswire.PiToolKind(name) == "terminal" {
			scopeTool = "pty_open"
		}
		if oauth.Allows(t.piScopes, grant.Alias, scopeTool, "") {
			tools = append(tools, name)
		}
	}
	return tools
}

func (t *tenant) chat(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Device string          `json:"device_id"`
		ID     string          `json:"request_id"`
		Action string          `json:"action"`
		Input  json.RawMessage `json:"input"`
	}
	if !readAgentBody(r, &in) || in.Action != "pi.send" && in.Action != "pi.start" || !commandIDPattern.MatchString(in.ID) {
		reject(w, 400, "invalid_request")
		return
	}
	cmd := saaswire.Command{ID: in.ID, Action: in.Action, Input: in.Input}
	input, valid := cmd.Parse().(saaswire.PiSend)
	if !valid || input.Tools != nil {
		reject(w, 400, "invalid_request")
		return
	}
	key, ok := t.authorizeCommand(w, r, in.Device, in.ID, in.Action)
	if !ok {
		return
	}
	if input.DeviceMode != "" {
		if !t.currentPiMode(key, input) {
			reject(w, 409, "pi_mode_changed")
			return
		}
		input.Tools = t.piTools(key, input.DeviceMode)
		if len(input.Tools) == 0 {
			reject(w, 403, "pi_tools_unavailable")
			return
		}
		release := t.maintenance.enter(in.Device, false)
		if release == nil {
			reject(w, 409, "agent_busy")
			return
		}
		defer release()
		cmd.Input = asRaw(input)
	}
	if cmd.Action == "pi.start" {
		t.startTurn(w, r, key, cmd, input, len(in.Input))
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
	var meter *UsageEvent
	var started time.Time
	var activeTool, admissionError string
	hadTool := false
	finishTool := func(failed bool, size int) {
		if meter == nil {
			return
		}
		meter.Failed, meter.TxBytes, meter.Duration = failed, int64(size), time.Since(started)
		if t.usage != nil {
			t.usage(*meter)
		}
		if t.control != nil {
			t.control.recordCall(*meter)
		}
		if t.billing.Record(t.id, meter.RxBytes, meter.TxBytes) != nil {
			admissionError = "quota_unavailable"
		}
		meter = nil
	}
	reply := t.streamExchange(r.Context(), in.Device, ch, cmd, func(frame saaswire.Reply) error {
		sent += len(frame.Delta)
		packet := record{"delta": frame.Delta}
		var permit string
		var pending *UsageEvent
		if e := frame.PiTool; e != nil {
			if !slices.Contains(input.Tools, e.Name) || e.Bytes < 0 {
				return http.ErrAbortHandler
			}
			hadTool = true
			switch e.State {
			case "approval", "denied":
				if input.DeviceMode != "ask" || meter != nil {
					return http.ErrAbortHandler
				}
			case "running":
				if meter != nil || e.CallID == "" {
					return http.ErrAbortHandler
				}
				info := TenantContext{TenantID: t.id, DeviceID: in.Device, TraceID: cmd.ID}
				if !t.inPlan(in.Device) || !slices.Contains(t.piTools(key, input.DeviceMode), e.Name) || !t.admit(r.Context(), info, "call") {
					admissionError = "pi_tools_unavailable"
					return http.ErrAbortHandler
				}
				if t.billing.Admit(t.id) != nil || admissionError != "" {
					admissionError = "quota_unavailable"
					return http.ErrAbortHandler
				}
				if !t.currentPiMode(key, input) {
					admissionError = "pi_mode_changed"
					return http.ErrAbortHandler
				}
				pending = &UsageEvent{TenantContext: info, ToolGroup: toolGroup(e.Name, ""), Tool: e.Name, Client: "Pi", RxBytes: int64(e.Bytes)}
				permit, e.CallID = e.CallID, ""
			case "done", "error":
				if meter == nil || activeTool != e.Name {
					return http.ErrAbortHandler
				}
				finishTool(e.State == "error", e.Bytes)
			default:
				return http.ErrAbortHandler
			}
			e.Bytes = 0
			packet = record{"tool": e}
		}
		if err := enc.Encode(packet); err != nil {
			return err
		}
		if err := rc.Flush(); err != nil {
			return err
		}
		if permit != "" {
			// A slow HTTP flush may outlive a mode change. Serialize just the
			// final check and bounded Agent write with switching back to ask.
			if input.DeviceMode == "full" {
				t.piModeMu.RLock()
				defer t.piModeMu.RUnlock()
				if !t.currentPiMode(key, input) {
					admissionError = "pi_mode_changed"
					return http.ErrAbortHandler
				}
			}
			if err := saaswire.Send(r.Context(), ch.conn, saaswire.Command{ID: permit, Action: "control.received", Input: json.RawMessage(`{}`)}); err != nil {
				return err
			}
			meter, started, activeTool = pending, time.Now(), frame.PiTool.Name
		}
		return nil
	})
	finishTool(true, 0)
	if admissionError != "" {
		reply.Error = admissionError
	}
	if hadTool || sent > 0 || reply.Error == "" {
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
