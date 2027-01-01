package saasagent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

var ErrUnavailable = errors.New("平台未启用 Agent 管理或设备授权已失效，请核对平台版本和设备登记")

func (s *Service) manage(ctx context.Context, id *device.Identity) error {
	b := s.opt.Binding
	link := hostwire.Link{Server: b.Server, FP: b.FP}
	u := "wss://" + strings.TrimPrefix(b.Server, "https://") + "/v1/relay/" + b.TenantID + "/agent"
	protocol := saaswire.ProtocolV2
	delay := time.Second
	for ctx.Err() == nil {
		if err := id.Refresh(ctx, s.opt.State); err != nil {
			return err
		}
		client := &http.Client{Transport: link.Transport(id), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		dial, stop := context.WithTimeout(ctx, 45*time.Second)
		ws, resp, err := websocket.Dial(dial, u, &websocket.DialOptions{HTTPClient: client, Subprotocols: []string{protocol}})
		stop()
		client.CloseIdleConnections()
		if err == nil {
			if ws.Subprotocol() != protocol {
				ws.CloseNow()
				return ErrUnavailable
			}
			if err := s.confirmSettings(); err != nil {
				ws.CloseNow()
				return err
			}
			delay = time.Second
			s.logMessage("info", "已连接平台，Agent 管理已就绪。按 Ctrl+C 退出。")
			s.serveControl(ctx, ws)
			ws.CloseNow()
		} else if resp != nil && (resp.StatusCode == 400 || resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 404) {
			if protocol == saaswire.ProtocolV2 {
				protocol = saaswire.Protocol
				continue
			}
			return ErrUnavailable
		}
		if ctx.Err() != nil {
			break
		}
		s.logMessage("warn", "管理连接中断，正在重连。")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay + rand.N(delay/3)):
		}
		delay = min(30*time.Second, delay*2)
	}
	return ctx.Err()
}

func (s *Service) serveControl(parent context.Context, ws *websocket.Conn) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	runtime := filepath.Join(s.opt.State, "runtime.json")
	if WritePrivate(runtime, map[string]any{"route": s.opt.Route.Kind, "online": true, "pid": os.Getpid(), "version": s.opt.Version}) != nil {
		return
	}
	defer os.Remove(runtime)
	s.path.Online(true)
	defer s.path.Online(false)
	target := s.network.Target(ctx, s.acceptPrivate)
	defer target.Close()
	if ws.Subprotocol() == saaswire.ProtocolV2 {
		s.serveMux(ctx, ws, target)
		return
	}
	commands := saaswire.Commands(ctx, cancel, ws, target.Cancel)
	for {
		select {
		case <-ctx.Done():
			return
		case cmd := <-commands:
			if ctx.Err() != nil {
				return
			}
			var result any
			var code string
			if strings.HasPrefix(cmd.Action, "link.") {
				result, code = target.Command(cmd)
			} else {
				call, stop := context.WithTimeout(ctx, saaswire.Timeout-5*time.Second)
				result, code = s.once(call, cmd)
				stop()
			}
			reply := saaswire.Reply{ID: cmd.ID, Error: code}
			if code == "" {
				raw, err := saaswire.Marshal(result)
				if err != nil || len(raw) > saaswire.MaxMessage-256 {
					reply.Error = "agent_failed"
				} else {
					reply.Result = raw
				}
			}
			if saaswire.Send(ctx, ws, reply) != nil {
				return
			}
		}
	}
}

// Retain operation identities across WSS reconnects and Agent hot restarts.
// Inputs are digested, and the bounded response cache lives only in memory.
type outcome struct {
	hash   [32]byte
	until  time.Time
	result any
	code   string
}

func (s *Service) once(ctx context.Context, cmd saaswire.Command) (any, string) {
	return s.onceStream(ctx, cmd, nil)
}
func (s *Service) onceStream(ctx context.Context, cmd saaswire.Command, emit func(saaswire.Reply)) (any, string) {
	switch cmd.Action {
	case "status", "pi.profiles", "pi.history", "pi.sessions", "ci.list", "ci.status", "connector.status":
		return s.dispatch(ctx, cmd)
	case "pi.watch":
		// Read only and repeatable: nothing to deduplicate or retain.
		return s.dispatchStream(ctx, cmd, emit)
	}
	// Attachment actions are idempotent on the upload's identifier. One upload
	// has hundreds of them, which would fill the cache.
	if saaswire.PiAttachAction(cmd.Action) {
		return s.dispatch(ctx, cmd)
	}
	s.recentMu.Lock()
	defer s.recentMu.Unlock()
	now := time.Now()
	for id, o := range s.recent {
		if !now.Before(o.until) {
			delete(s.recent, id)
		}
	}
	b, _ := json.Marshal(cmd)
	h := sha256.Sum256(b)
	if o, ok := s.recent[cmd.ID]; ok {
		if h != o.hash {
			return nil, "invalid_request"
		}
		return o.result, o.code
	}
	if len(s.recent) >= 128 {
		return nil, "agent_busy"
	}
	s.recent[cmd.ID] = outcome{hash: h, until: now.Add(saaswire.CommandTimeout(cmd.Action)), code: "agent_busy"}
	s.recentMu.Unlock()
	result, code := s.dispatchStream(ctx, cmd, emit)
	s.recentMu.Lock()
	s.recent[cmd.ID] = outcome{h, time.Now().Add(2 * time.Minute), result, code}
	return result, code
}
