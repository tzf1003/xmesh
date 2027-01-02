package saaspi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

const (
	maxToolCalls  = 8
	maxToolResult = 12 << 10
)

var (
	errToolsUnavailable = errors.New("pi_tools_unavailable")
	errToolLimit        = errors.New("pi_tool_limit")
)

type ToolSpec struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

// DeviceTools is constructed from a single authenticated, local MCP session.
type DeviceTools struct {
	Specs       []ToolSpec
	Platform    string
	CWD         string
	DeviceFiles bool
	Call        func(context.Context, string, json.RawMessage) (any, bool)
	Notify      func(saaswire.PiToolEvent)
	// Admit asks the platform to admit one call of a device-owned turn and
	// returns how to report its end. It is nil for pi.send, where the platform
	// admits calls on the request stream.
	Admit func(ctx context.Context, name string, size int) (func(failed bool, sent int), error)
	// Close releases the tool session when a device-owned turn ends.
	Close func() error
}

type approval struct {
	id     string
	answer chan bool
	ctx    context.Context
}

func (m *Manager) approve(in saaswire.PiApproval) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.active[in.RequestID]
	if f.pending == nil || f.pending.id != in.CallID || f.pending.ctx.Err() != nil {
		return false
	}
	f.pending.answer <- *in.Allow
	f.pending = nil
	m.active[in.RequestID] = f
	return true
}

type toolCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type toolReceipt struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

type toolAnswer struct {
	Text   string `json:"text"`
	Failed bool   `json:"failed"`
}

type toolTurn struct {
	manager  *Manager
	id       string
	ask      bool
	device   *DeviceTools
	receipts []toolReceipt
	// live is set for device-owned turns. It pauses the turn clock while the
	// owner decides.
	live *liveTurn
	// reader serves the conversation's attachments on a device-owned turn,
	// with or without device tools.
	reader *attachmentTools
}

func (t *toolTurn) limit() int {
	if t.live != nil {
		return maxTurnCalls
	}
	return maxToolCalls
}

func (m *Manager) toolTurn(id string, in saaswire.PiSend, device *DeviceTools) *toolTurn {
	if device == nil || len(device.Specs) == 0 || device.Call == nil || device.Notify == nil {
		return nil
	}
	for _, spec := range device.Specs {
		if name := grantName(spec.Name); !slices.Contains(in.Tools, name) || !saaswire.PiModeAllows(in.DeviceMode, name) {
			return nil
		}
	}
	return &toolTurn{manager: m, id: id, ask: in.DeviceMode == "ask", device: device, receipts: []toolReceipt{}}
}

func (t *toolTurn) confirm(ctx context.Context, call toolCall, n int) bool {
	m := t.manager
	p := &approval{id: rand.Text(), answer: make(chan bool, 1), ctx: ctx}
	m.mu.Lock()
	f, active := m.active[t.id]
	if !active || f.pending != nil || ctx.Err() != nil {
		m.mu.Unlock()
		return false
	}
	f.pending, f.idle = p, t.live != nil
	m.active[t.id] = f
	m.mu.Unlock()
	remaining := chatLimit
	var expired <-chan time.Time
	if t.live != nil {
		// A device-owned turn waits for the owner without spending its budget.
		t.live.clock.pause()
		defer t.live.clock.resume()
		remaining = approvalLimit
		timer := time.NewTimer(remaining)
		defer timer.Stop()
		expired = timer.C
	} else if deadline, ok := ctx.Deadline(); ok {
		remaining = time.Until(deadline)
	}
	// A console older than a tool draws only the names it knows, so the question
	// is asked under the permission the tool needs.
	t.device.Notify(saaswire.PiToolEvent{Call: n, Name: grantName(call.Name), State: "approval", CallID: p.id, Arguments: call.Arguments, TimeoutMS: max(1, remaining.Milliseconds()), CWD: t.device.CWD})
	select {
	case allowed := <-p.answer:
		if t.live != nil && !m.unpark(ctx, t.id) {
			return false
		}
		return allowed && ctx.Err() == nil
	case <-expired:
		m.mu.Lock()
		if f, ok := m.active[t.id]; ok && f.pending == p {
			f.pending = nil
			m.active[t.id] = f
		}
		m.mu.Unlock()
		if t.live != nil {
			m.unpark(ctx, t.id)
		}
		return false
	case <-ctx.Done():
		return false
	}
}

// The worker cannot choose a different device or extend the advertised grant.
// Calls run serially. Only operation names and outcomes enter device history.
func (t *toolTurn) invoke(ctx context.Context, key string, call toolCall) (toolAnswer, error) {
	if t == nil || len(call.Arguments) > maxInput || len(call.Arguments) == 0 || call.Arguments[0] != '{' ||
		containsKey(call.Arguments, key) {
		return toolAnswer{}, ErrChat
	}
	attached := t.reader != nil && isAttachmentTool(call.Name)
	if !attached && (t.device == nil ||
		!slices.ContainsFunc(t.device.Specs, func(spec ToolSpec) bool { return spec.Name == call.Name })) {
		return toolAnswer{}, ErrChat
	}
	if len(t.receipts) >= t.limit() {
		return toolAnswer{}, errToolLimit
	}
	if err := ctx.Err(); err != nil {
		return toolAnswer{}, err
	}
	if attached {
		return t.read(ctx, key, call)
	}
	// Only watched turns number their calls and preview results. An older
	// platform strictly decodes the pi.send stream.
	n := 0
	if t.live != nil {
		n = len(t.receipts) + 1
	}
	state := "denied"
	answer := toolAnswer{Text: `{"error":"declined_by_owner","retry":false}`, Failed: true}
	var size int
	var output string
	if !t.ask || t.confirm(ctx, call, n) {
		report := func(bool, int) {}
		if t.device.Admit != nil {
			finish, err := t.device.Admit(ctx, grantName(call.Name), len(call.Arguments))
			if err != nil {
				return toolAnswer{}, err
			}
			report = finish
		}
		running := saaswire.PiToolEvent{Call: n, Name: call.Name, State: "running", Bytes: len(call.Arguments)}
		if t.live != nil {
			running.Arguments, running.Bytes = call.Arguments, 0
		}
		t.device.Notify(running)
		if err := ctx.Err(); err != nil {
			report(true, 0)
			return toolAnswer{}, err
		}
		result, failed := t.device.Call(ctx, call.Name, call.Arguments)
		data, err := json.Marshal(result)
		size = len(data)
		switch {
		case err != nil || containsKey(data, key):
			answer.Text = `{"error":"result_unavailable"}`
		case len(data) > maxToolResult:
			answer = toolAnswer{Text: strings.ToValidUTF8(string(data[:maxToolResult]), "") + "\n[truncated]", Failed: failed}
		default:
			answer = toolAnswer{Text: string(data), Failed: failed}
		}
		state = "done"
		if answer.Failed {
			state = "error"
		}
		report(state == "error", size)
		if t.live != nil {
			output = preview(answer.Text)
		}
	}
	// A call that ran is recorded even when the turn was stopped meanwhile.
	if err := ctx.Err(); err != nil && (t.live == nil || state == "denied") {
		return toolAnswer{}, err
	}
	t.receipts = append(t.receipts, toolReceipt{call.Name, state})
	done := saaswire.PiToolEvent{Call: n, Name: call.Name, State: state, Bytes: size, Output: output}
	if t.live != nil {
		done.Bytes, done.Arguments = 0, call.Arguments
	}
	t.device.Notify(done)
	return answer, ctx.Err()
}

// read answers an attachment tool. It stays inside the conversation's own
// files, so the platform is not asked and the owner is not interrupted.
func (t *toolTurn) read(ctx context.Context, key string, call toolCall) (toolAnswer, error) {
	n := len(t.receipts) + 1
	t.live.tool(saaswire.PiToolEvent{Call: n, Name: call.Name, State: "running", Arguments: call.Arguments})
	answer := t.reader.call(call.Name, call.Arguments)
	if containsKey([]byte(answer.Text), key) {
		answer = toolAnswer{Text: `{"error":"result_unavailable"}`, Failed: true}
	}
	state := "done"
	if answer.Failed {
		state = "error"
	}
	t.receipts = append(t.receipts, toolReceipt{call.Name, state})
	t.live.tool(saaswire.PiToolEvent{Call: n, Name: call.Name, State: state, Output: preview(answer.Text), Arguments: call.Arguments})
	return answer, ctx.Err()
}

func preview(text string) string {
	if len(text) <= maxPreview {
		return text
	}
	return strings.ToValidUTF8(text[:maxPreview], "") + "…"
}

// Check decoded JSON strings too. Both the provider and the local encoder
// can escape parts of a key, e.g. the HTML-sensitive characters in a path.
func containsKey(data []byte, key string) bool {
	if key == "" {
		return false
	}
	if bytes.Contains(data, []byte(key)) {
		return true
	}
	if !bytes.ContainsRune(data, '\\') {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	for {
		value, err := decoder.Token()
		if err != nil {
			return err != io.EOF
		}
		if text, ok := value.(string); ok && strings.Contains(text, key) {
			return true
		}
	}
}
