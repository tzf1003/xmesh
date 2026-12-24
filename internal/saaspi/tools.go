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
}

func (m *Manager) toolTurn(id string, in saaswire.PiSend, device *DeviceTools) *toolTurn {
	if device == nil || len(device.Specs) == 0 || device.Call == nil || device.Notify == nil {
		return nil
	}
	for _, spec := range device.Specs {
		if !slices.Contains(in.Tools, spec.Name) || saaswire.PiToolKind(spec.Name) == "" ||
			in.DeviceMode == "read" && saaswire.PiToolKind(spec.Name) != "read" {
			return nil
		}
	}
	return &toolTurn{manager: m, id: id, ask: in.DeviceMode == "ask", device: device, receipts: []toolReceipt{}}
}

func (t *toolTurn) confirm(ctx context.Context, call toolCall) bool {
	m := t.manager
	p := &approval{id: rand.Text(), answer: make(chan bool, 1), ctx: ctx}
	m.mu.Lock()
	f, active := m.active[t.id]
	if !active || f.pending != nil || ctx.Err() != nil {
		m.mu.Unlock()
		return false
	}
	f.pending = p
	m.active[t.id] = f
	m.mu.Unlock()
	remaining := chatLimit
	if deadline, ok := ctx.Deadline(); ok {
		remaining = time.Until(deadline)
	}
	t.device.Notify(saaswire.PiToolEvent{Name: call.Name, State: "approval", CallID: p.id, Arguments: call.Arguments, TimeoutMS: max(1, remaining.Milliseconds()), CWD: t.device.CWD})
	select {
	case allowed := <-p.answer:
		return allowed && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// The worker cannot choose a different device or extend the advertised grant.
// Calls run serially. Only operation names and outcomes enter device history.
func (t *toolTurn) invoke(ctx context.Context, key string, call toolCall) (toolAnswer, error) {
	if t == nil || len(call.Arguments) > maxInput || len(call.Arguments) == 0 || call.Arguments[0] != '{' ||
		!slices.ContainsFunc(t.device.Specs, func(spec ToolSpec) bool { return spec.Name == call.Name }) ||
		containsKey(call.Arguments, key) {
		return toolAnswer{}, ErrChat
	}
	if len(t.receipts) >= maxToolCalls {
		return toolAnswer{}, errToolLimit
	}
	if err := ctx.Err(); err != nil {
		return toolAnswer{}, err
	}
	state := "denied"
	answer := toolAnswer{Text: `{"error":"declined_by_owner","retry":false}`, Failed: true}
	var size int
	if !t.ask || t.confirm(ctx, call) {
		t.device.Notify(saaswire.PiToolEvent{Name: call.Name, State: "running", Bytes: len(call.Arguments)})
		if err := ctx.Err(); err != nil {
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
	}
	if err := ctx.Err(); err != nil {
		return toolAnswer{}, err
	}
	t.receipts = append(t.receipts, toolReceipt{call.Name, state})
	t.device.Notify(saaswire.PiToolEvent{Name: call.Name, State: state, Bytes: size})
	return answer, nil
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
