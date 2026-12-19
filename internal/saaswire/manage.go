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
const MaxMessage = 256 << 10
const Timeout = 85 * time.Second

type Config struct {
	Revision      uint64 `json:"revision"`
	Directory     string `json:"directory"`
	Access        string `json:"access"`
	RetentionDays int    `json:"retention_days"`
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
type Reply struct {
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

func Decode(data []byte, out any) bool {
	return len(data) > 0 && data[0] == '{' && jsonv2.Unmarshal(data, out, jsonv2.RejectUnknownMembers(true)) == nil
}

func (c Config) Valid() bool {
	return c.Revision > 0 && c.Revision < 1<<53 && c.RetentionDays >= 1 && c.RetentionDays <= 365 && (c.Access == "developer" || c.Access == "readonly") && len(c.Directory) <= 512 && fs.ValidPath(c.Directory) && !strings.ContainsAny(c.Directory, "\\:\x00\r\n\t$") && !strings.Contains(c.Directory, "%USERPROFILE%")
}

// Parse runs on both sides, so a newer control plane cannot silently extend
// the capabilities of an already installed Agent.
func (cmd Command) Parse() any {
	switch cmd.Action {
	case "status", "service.restart", "pi.reset":
		var p struct{}
		if Decode(cmd.Input, &p) {
			return p
		}
	case "config.apply":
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
	return nil
}

func ErrorCode(code string) string {
	switch code {
	case "invalid_request", "agent_busy", "revision_conflict", "invalid_config", "apply_failed", "ci_unavailable", "ci_failed", "ci_not_allowed", "pi_not_configured", "pi_failed", "agent_unavailable", "audit_unavailable", "readonly_device":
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
