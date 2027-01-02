package hosted

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Attachments have their own endpoint: one chunk is larger than any other
// request, and a device takes only a few at a time so uploads never take the
// room of commands. The platform relays the bytes, meters them and keeps
// nothing: no file name and no content reaches its storage or logs.

const piAttachSlots = 4

// piDownloads remembers which attachments were already audited as read.
type piDownloads struct {
	sync.Mutex
	seen map[string]bool
}

func (d *piDownloads) first(key string) bool {
	d.Lock()
	defer d.Unlock()
	if d.seen[key] {
		return false
	}
	if d.seen == nil || len(d.seen) >= 4096 {
		d.seen = map[string]bool{}
	}
	d.seen[key] = true
	return true
}

func (t *tenant) piAttach(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Device string          `json:"device_id"`
		Action string          `json:"action"`
		Input  json.RawMessage `json:"input"`
	}
	if !readAgentBody(r, &in) || in.Device == "" || !saaswire.PiAttachAction(in.Action) {
		reject(w, 400, "invalid_request")
		return
	}
	cmd := saaswire.Command{ID: newTraceID(), Action: in.Action, Input: in.Input}
	input := cmd.Parse()
	if input == nil {
		reject(w, 400, "invalid_request")
		return
	}
	key, ok := t.authorizeCommand(w, r, in.Device, cmd.ID, cmd.Action)
	if !ok {
		return
	}
	t.enrollment.Lock()
	ch := t.agents[in.Device]
	current := ch != nil && ch.generation == key.generation && ch.ctx.Err() == nil
	t.enrollment.Unlock()
	if !current {
		reject(w, 409, "agent_unavailable")
		return
	}
	if ch.mux == nil {
		reject(w, 409, "upgrade_required")
		return
	}
	select {
	case ch.mux.uploads <- struct{}{}:
		defer func() { <-ch.mux.uploads }()
	default:
		reject(w, 409, "agent_busy")
		return
	}
	reply := t.streamExchange(r.Context(), in.Device, ch, cmd, nil)
	if reply.Error == "" && t.billing.Record(t.id, int64(len(in.Input)), int64(len(reply.Result))) != nil {
		slog.Warn("usage write failed")
	}
	// One line for an upload, not one for each of its chunks.
	audit := ""
	switch v := input.(type) {
	case saaswire.PiAttachBegin, saaswire.PiAttachDiscard:
		audit = cmd.Action
	case saaswire.PiAttachRead:
		if reply.Error == "" && t.downloads.first(in.Device+"/"+v.AttachmentID) {
			audit = cmd.Action
		}
	}
	code := ""
	if reply.Error != "" {
		code = saaswire.ErrorCode(reply.Error)
	}
	if audit != "" {
		slog.Info("agent management", "action", audit, "trace_id", cmd.ID, "tenant", t.id, "device", in.Device, "success", code == "")
		if t.control != nil {
			t.control.audit(t.id, cmd.ID, audit, in.Device, "complete", code)
		}
	}
	t.enrollment.Lock()
	current = t.currentCommandLocked(key)
	t.enrollment.Unlock()
	switch {
	case !current:
		reject(w, 404, "unknown_device")
	case code != "":
		reject(w, 409, code)
	default:
		respond(w, 200, map[string]any{"result": reply.Result})
	}
}
