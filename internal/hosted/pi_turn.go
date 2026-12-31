package hosted

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// A device-owned turn outlives the browser. The platform starts it, relays its
// events to whoever watches and admits each tool call when the device asks.
// Conversation content is relayed only, never stored or logged.

const (
	piWatchSlots  = 8
	piWatchIdle   = 15 * time.Second
	piCallHistory = 7 * 24 * time.Hour
)

// startTurn submits pi.start once. The device answers at once and the browser
// follows with pi.watch, using its own request ID if the answer is lost.
func (t *tenant) startTurn(w http.ResponseWriter, r *http.Request, key commandKey, cmd saaswire.Command, input saaswire.PiSend, size int) {
	ch, prev := t.beginCommand(key, true, cmd.Action, input)
	if ch == nil {
		prev.respond(w)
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
	// A browser that leaves must not lose the device's acknowledgement.
	reply := t.exchange(ch.ctx, key.device, ch, cmd)
	if reply.Error == "" && t.billing.Record(t.id, int64(size), int64(len(reply.Result))) != nil {
		slog.Warn("usage write failed")
	}
	// The session summary carries a title taken from the message.
	receipt := reply
	if receipt.Error == "" {
		receipt.Result = json.RawMessage(`{"sent":true}`)
	}
	v := t.finishCommand(key, true, ch, receipt)
	if v.State == "complete" && v.Error == "" {
		v.Result = reply.Result
	}
	v.respond(w)
}

// watchTurn streams a turn's events as NDJSON until it ends, the window closes
// or the browser leaves. Blank lines keep idle proxies from cutting it.
func (t *tenant) watchTurn(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Device string          `json:"device_id"`
		Action string          `json:"action"`
		Input  json.RawMessage `json:"input"`
	}
	if !readAgentBody(r, &in) || in.Action != "pi.watch" {
		reject(w, 400, "invalid_request")
		return
	}
	cmd := saaswire.Command{ID: newTraceID(), Action: in.Action, Input: in.Input}
	if _, valid := cmd.Parse().(saaswire.PiWatch); !valid {
		reject(w, 400, "invalid_request")
		return
	}
	key, ok := t.authorizeCommand(w, r, in.Device, cmd.ID, cmd.Action)
	if !ok {
		return
	}
	t.enrollment.Lock()
	ch := t.agents[in.Device]
	current := ch != nil && ch.generation == key.generation && ch.mux != nil && ch.ctx.Err() == nil
	t.enrollment.Unlock()
	if !current {
		reject(w, 409, "agent_unavailable")
		return
	}
	select {
	case ch.mux.watches <- struct{}{}:
		defer func() { <-ch.mux.watches }()
	default:
		reject(w, 409, "agent_busy")
		return
	}
	if t.billing.Admit(t.id) != nil {
		reject(w, 429, "quota_unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	var mu sync.Mutex
	var sent int64
	write := func(line []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if _, err := w.Write(append(line, '\n')); err != nil {
			return err
		}
		sent += int64(len(line) + 1)
		return rc.Flush()
	}
	quit := make(chan struct{})
	var idle sync.WaitGroup
	idle.Go(func() {
		tick := time.NewTicker(piWatchIdle)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
				if write(nil) != nil {
					return
				}
			}
		}
	})
	reply := t.streamExchange(r.Context(), in.Device, ch, cmd, func(frame saaswire.Reply) error {
		return write(asRaw(record{"event": frame.PiEvent}))
	})
	close(quit)
	idle.Wait()
	if reply.Error != "" {
		_ = write(asRaw(record{"error": saaswire.ErrorCode(reply.Error)}))
	} else {
		_ = write(asRaw(record{"result": reply.Result}))
	}
	if t.billing.Record(t.id, 0, sent) != nil {
		slog.Warn("usage write failed")
	}
}

// admitPiCall applies the same checks as a call on a pi.send stream. It returns
// the refusal code, or empty when the call may run.
func (t *tenant) admitPiCall(ch *agentChannel, device string, a saaswire.PiAdmission) string {
	key := commandKey{device, ch.generation, a.TurnID}
	t.enrollment.Lock()
	current := t.currentCommandLocked(key)
	t.enrollment.Unlock()
	if !current || a.Mode != "read" && !saaswire.PiExecutionMode(a.Mode) || !oauth.Allows(t.piScopes, "", "devices_list", "") {
		return "pi_tools_unavailable"
	}
	info := TenantContext{TenantID: t.id, DeviceID: device, TraceID: a.TurnID}
	if !t.inPlan(device) || !slices.Contains(t.piTools(key, a.Mode), a.Name) || !t.admit(ch.ctx, info, "call") {
		return "pi_tools_unavailable"
	}
	if t.billing.Admit(t.id) != nil {
		return "quota_unavailable"
	}
	if !t.currentPiMode(key, saaswire.PiSend{DeviceMode: a.Mode, ModeRevision: a.ModeRevision}) {
		return "pi_mode_changed"
	}
	return ""
}

func (t *tenant) piAdmission(ch *agentChannel, device string, a saaswire.PiAdmission) {
	control := func(id, action string, input []byte) {
		if saaswire.Send(ch.ctx, ch.conn, saaswire.Command{ID: id, Action: action, Input: input}) != nil {
			// The device repeats the request on its next connection.
			ch.cancel()
		}
	}
	accept := []byte(`{}`)
	if a.Kind == saaswire.PiDone {
		t.recordPiCall(ch, device, a)
		control(saaswire.PiDoneReceipt(a.ID), "control.received", accept)
		return
	}
	code := t.admitPiCall(ch, device, a)
	if code == "" && a.Mode == "full" {
		// Serialize the final check and the permit with switching back to ask.
		t.piModeMu.RLock()
		defer t.piModeMu.RUnlock()
		if !t.currentPiMode(commandKey{device, ch.generation, a.TurnID}, saaswire.PiSend{DeviceMode: a.Mode, ModeRevision: a.ModeRevision}) {
			code = "pi_mode_changed"
		}
	}
	if code != "" {
		control(a.ID, "control.refused", asRaw(saaswire.PiRefusal{Error: code}))
		return
	}
	control(a.ID, "control.received", accept)
}

// recordPiCall meters one finished call. The permit ID makes a repeated report
// count once, also across a platform restart.
func (t *tenant) recordPiCall(ch *agentChannel, device string, a saaswire.PiAdmission) {
	t.enrollment.Lock()
	current := t.currentCommandLocked(commandKey{device, ch.generation, a.TurnID})
	t.enrollment.Unlock()
	if !current || t.control == nil || !t.control.firstPiCall(t.id, a.ID) {
		return
	}
	e := UsageEvent{TenantContext: TenantContext{TenantID: t.id, DeviceID: device, TraceID: a.TurnID},
		ToolGroup: toolGroup(a.Name, ""), Tool: a.Name, Client: "Pi", RxBytes: int64(a.Bytes), TxBytes: int64(a.SentBytes),
		Failed: a.Failed, Duration: time.Duration(a.DurationMS) * time.Millisecond}
	if t.usage != nil {
		t.usage(e)
	}
	t.control.recordCall(e)
	if t.billing.Record(t.id, e.RxBytes, e.TxBytes) != nil {
		slog.Warn("usage write failed")
	}
}

func (c *controlStore) firstPiCall(tenant, id string) bool {
	now := time.Now()
	_, _ = c.db.Exec("DELETE FROM pi_calls WHERE at<?", now.Add(-piCallHistory).Unix())
	res, err := c.db.Exec("INSERT OR IGNORE INTO pi_calls(tenant,id,at) VALUES(?,?,?)", tenant, id, now.Unix())
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}
