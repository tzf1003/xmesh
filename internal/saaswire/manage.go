// Package saaswire is the typed, device-owner management protocol. It is
// separate from the delegated OAuth/MCP session and its catalog.
package saaswire

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io/fs"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const Protocol = "xmesh-agent-v1"
const ProtocolV2 = "xmesh-agent-v2"
const MaxMessage = 256 << 10
const Timeout = 85 * time.Second

// CommandTimeout extends only the durable CI transfer. GitHub can retain a
// session for minutes after a listener has exited. Other RPCs keep their
// existing budgets, including discovery and user-initiated restarts.
func CommandTimeout(action string) time.Duration {
	if action == "ci.takeover" {
		return 9 * time.Minute
	}
	return Timeout
}

// StatusInput keeps template verification independent of inventory probes.
type StatusInput struct {
	ConfigOnly bool `json:"config_only,omitempty"`
}

type Startup struct {
	Enabled *bool `json:"enabled,omitempty"`
}

type Revision struct {
	Value uint64 `json:"revision"`
}
type Model struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}
type Repository struct {
	Repo string `json:"repo"`
}
type Chat struct {
	Text string `json:"text"`
}
type Command struct {
	ID     string          `json:"id"`
	Action string          `json:"action"`
	Input  json.RawMessage `json:"input"`
}
type Heartbeat struct {
	ConnectorState string    `json:"connector_state"`
	Version        string    `json:"version"`
	Revision       uint64    `json:"revision"`
	Protocol       string    `json:"protocol"`
	ReportedAt     time.Time `json:"reported_at"`
}
type Reply struct {
	Delta  string          `json:"delta,omitempty"`
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

func Decode(data []byte, out any) bool {
	return len(data) > 0 && data[0] == '{' && jsonv2.Unmarshal(data, out, jsonv2.RejectUnknownMembers(true)) == nil
}

// Parse runs on both sides, so a newer control plane cannot silently extend
// the capabilities of an already installed Agent.
func (cmd Command) Parse() any {
	switch cmd.Action {
	case "service.startup":
		var p Startup
		if Decode(cmd.Input, &p) {
			return p
		}
	case "status":
		var p StatusInput
		if Decode(cmd.Input, &p) {
			return p
		}
	case "update.check", "update.apply", "service.restart", "service.reload", "service.relaunch", "pi.reset":
		var p struct{}
		if Decode(cmd.Input, &p) {
			return p
		}
	case "config.rollback":
		var rev Revision
		if Decode(cmd.Input, &rev) && rev.Value > 0 {
			return rev
		}
	case "config.apply", "config.preview":
		var c Config
		if Decode(cmd.Input, &c) && c.Valid() {
			return c
		}
	case "ci.bind", "ci.unbind":
		var p Repository
		if Decode(cmd.Input, &p) && len(p.Repo) <= 190 && strings.Count(p.Repo, "/") == 1 && fs.ValidPath(p.Repo) && !strings.ContainsAny(p.Repo, "\\:\r\n\t ") {
			return p
		}
	case "pi.configure":
		var m Model
		if Decode(cmd.Input, &m) && m.Provider != "" && m.Model != "" && len(m.Provider) <= 64 && len(m.Model) <= 160 && !strings.ContainsAny(m.Provider+m.Model, "\x00\r\n\t ") {
			return m
		}
	case "pi.chat":
		var m Chat
		if Decode(cmd.Input, &m) && len(m.Text) <= 16384 && strings.TrimSpace(m.Text) != "" {
			return m
		}
	}
	if strings.HasPrefix(cmd.Action, "pi.") {
		return ParsePi(cmd)
	}
	if strings.HasPrefix(cmd.Action, "ci.") {
		return ParseCI(cmd)
	}
	return ParseConnector(cmd)
}

func ErrorCode(code string) string {
	switch code {
	case "ci_runner_unverified", "ci_service_unavailable", "ci_handoff_timeout", "ci_takeover_pending":
		return code
	case "invalid_request", "agent_busy", "revision_conflict", "invalid_config", "apply_failed", "ci_unavailable", "ci_failed", "ci_not_allowed", "pi_not_configured", "pi_failed", "agent_unavailable", "audit_unavailable", "readonly_device", "connector_failed", "connector_unavailable", "authorization_required", "quota_unavailable", "ci_busy", "pi_unavailable", "pi_cancelled", "pi_not_found", "upgrade_required", "restart_required", "update_failed":
		return code
	default:
		return "agent_failed"
	}
}

func Send(parent context.Context, ws *websocket.Conn, data any) error {
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > MaxMessage {
		return errors.New("invalid agent message")
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	return ws.Write(ctx, websocket.MessageBinary, raw)
}

// Pump keeps consuming control frames during long-running operations. Only
// one command is in flight. A peer sending extra messages is disconnected.
func Pump[T any](ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn) <-chan T {
	return pump[T](ctx, cancel, ws, nil)
}

// Commands applies lease cancellation on the reader, including while a slow
// management operation is in progress. All other commands stay serialized.
func Commands(ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn, revoke func(string)) <-chan Command {
	return pump(ctx, cancel, ws, func(cmd Command) bool {
		if cmd.Action != "link.cancel" {
			return false
		}
		revoke(cmd.ID)
		return true
	})
}
func pump[T any](ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn, consume func(T) bool) <-chan T {
	ws.SetReadLimit(MaxMessage)
	ch := make(chan T, 1)
	go func() {
		defer cancel()
		for {
			typ, raw, err := ws.Read(ctx)
			var m T
			if err != nil || typ != websocket.MessageBinary || !Decode(raw, &m) {
				return
			}
			if consume != nil && consume(m) {
				continue
			}
			select {
			case ch <- m:
			default:
				return
			}
		}
	}()
	return ch
}
