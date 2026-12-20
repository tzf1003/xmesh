package hosted

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

const (
	commandTTL   = 3 * time.Minute
	commandLimit = 128
	commandBytes = 4 << 20
)

var commandIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// All accesses use tenant.enrollment. The namespace belongs to one tenant
// and survives a channel replacement within the same device grant.
type commandResults map[commandKey]commandEntry

type commandKey struct {
	device     string
	generation uint64
	id         string
}

type commandEntry struct {
	action      string
	fingerprint [sha256.Size]byte
	value       commandOutcome
	expires     time.Time // running commands have no expiry
}

type commandOutcome struct {
	State  string          `json:"state"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// The submit endpoint keeps the original response shape. State is available
// separately through the read-only query, including after a device disconnect.
func (v commandOutcome) respond(w http.ResponseWriter) {
	switch {
	case v.State == "running":
		reject(w, 409, "request_running")
	case v.State == "unknown":
		reject(w, 409, "result_unknown")
	case v.Error == "unknown_device":
		reject(w, 404, v.Error)
	case v.Error == "result_cache_full":
		reject(w, 429, v.Error)
	case v.Error != "":
		reject(w, 409, v.Error)
	default:
		respond(w, 200, map[string]any{"result": v.Result})
	}
}

// Charge a full wire reply against each in-flight reservation. Reject new
// work at capacity so a live entry can never be evicted to admit a retry.
func (m commandResults) hasRoom(now time.Time) bool {
	used := 0
	for key, entry := range m {
		switch {
		case entry.expires.IsZero():
			used += saaswire.MaxMessage
		case !now.Before(entry.expires):
			delete(m, key)
		default:
			used += len(entry.value.Result)
		}
	}
	return len(m) < commandLimit && used+saaswire.MaxMessage <= commandBytes
}

func (m commandResults) lookup(key commandKey, now time.Time) (commandEntry, bool) {
	e, ok := m[key]
	if ok && !e.expires.IsZero() && !now.Before(e.expires) {
		delete(m, key)
		return commandEntry{}, false
	}
	return e, ok
}

func (t *tenant) authorizeCommand(w http.ResponseWriter, r *http.Request, device, id, action string) (commandKey, bool) {
	t.enrollment.Lock()
	grant, ok := t.trust.Find(device)
	active := ok && t.reg.active(t.id, device)
	t.enrollment.Unlock()
	if !active {
		reject(w, 404, "unknown_device")
		return commandKey{}, false
	}
	info := TenantContext{TenantID: t.id, DeviceID: device, TraceID: id}
	if !t.inPlan(device) || !t.admit(r.Context(), info, "agent."+action) {
		reject(w, 429, "relay_limit")
		return commandKey{}, false
	}
	return commandKey{device, grant.Generation, id}, true
}

// Recheck the grant after the admission hook or the remote exchange.
func (t *tenant) currentCommandLocked(key commandKey) bool {
	grant, ok := t.trust.Find(key.device)
	return ok && grant.Generation == key.generation && t.reg.active(t.id, key.device)
}

// On success the caller owns a channel slot. Looking up an earlier command and
// reserving a new one are atomic with respect to reconnects and revocations.
func (t *tenant) beginCommand(key commandKey, tracked bool, action string, input any) (*agentChannel, commandOutcome) {
	var fingerprint [sha256.Size]byte
	if tracked {
		// Parse has already validated a concrete input type. Field order and
		// JSON whitespace are immaterial. Only the digest enters the cache.
		data, err := json.Marshal([]any{action, input})
		if err != nil {
			return nil, commandOutcome{Error: "invalid_request"}
		}
		fingerprint = sha256.Sum256(data)
	}
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	if !t.currentCommandLocked(key) {
		return nil, commandOutcome{Error: "unknown_device"}
	}
	now := time.Now()
	if tracked {
		if entry, ok := t.results.lookup(key, now); ok {
			if entry.fingerprint != fingerprint {
				return nil, commandOutcome{Error: "request_id_conflict"}
			}
			return nil, entry.value
		}
	}
	ch := t.agents[key.device]
	if ch == nil || ch.generation != key.generation || ch.ctx.Err() != nil {
		return nil, commandOutcome{Error: "agent_unavailable"}
	}
	if tracked && !t.results.hasRoom(now) {
		return nil, commandOutcome{Error: "result_cache_full"}
	}
	if !ch.reserve() {
		return nil, commandOutcome{Error: "agent_busy"}
	}
	if tracked {
		if t.results == nil {
			t.results = make(commandResults)
		}
		if t.control != nil && durableAction(action) {
			if v, found := t.control.reserveCommand(t.id, key, fingerprint); found {
				ch.release()
				return nil, v
			}
		}
		t.results[key] = commandEntry{action: action, fingerprint: fingerprint, value: commandOutcome{State: "running"}}
	}
	return ch, commandOutcome{}
}

func (t *tenant) finishCommand(key commandKey, tracked bool, ch *agentChannel, reply saaswire.Reply) commandOutcome {
	value := commandOutcome{State: "complete"}
	switch {
	case tracked && reply.Error == "agent_unavailable" && (ch.mux != nil || ch.ctx.Err() != nil):
		// A transport failure cannot tell us whether a side effect occurred.
		value.State = "unknown"
	case reply.Error != "":
		value.Error = saaswire.ErrorCode(reply.Error)
	default:
		value.Result = reply.Result
	}
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	if !t.currentCommandLocked(key) {
		if tracked {
			delete(t.results, key)
		}
		return commandOutcome{Error: "unknown_device"}
	}
	if tracked {
		entry := t.results[key]
		if t.control != nil && durableAction(entry.action) {
			t.control.completeCommand(t.id, key, entry.action, value)
		}
		entry.value = value
		entry.expires = time.Now().Add(commandTTL)
		t.results[key] = entry
		// Release even idle tenants' result data at the deadline. An older
		// timer cannot delete a later use of the same key.
		time.AfterFunc(commandTTL, func() {
			t.enrollment.Lock()
			t.results.lookup(key, time.Now())
			t.enrollment.Unlock()
		})
	}
	return value
}

func (t *tenant) agentResult(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceID  string `json:"device_id"`
		RequestID string `json:"request_id"`
	}
	if !readAgentBody(r, &in) || in.DeviceID == "" || !commandIDPattern.MatchString(in.RequestID) {
		reject(w, 400, "invalid_request")
		return
	}
	key, ok := t.authorizeCommand(w, r, in.DeviceID, in.RequestID, "result")
	if !ok {
		return
	}
	t.enrollment.Lock()
	current := t.currentCommandLocked(key)
	entry, found := t.results.lookup(key, time.Now())
	t.enrollment.Unlock()
	if !current {
		reject(w, 404, "unknown_device")
		return
	}
	if !found && t.control != nil {
		entry.value, found = t.control.previousCommand(t.id, key, nil)
	}
	if !found {
		respond(w, 200, commandOutcome{State: "unknown"})
		return
	}
	respond(w, 200, entry.value)
}
