package saasagent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/saaslink"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func (s *Service) serveMux(parent context.Context, ws *websocket.Conn, target *saaslink.Target) {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	var mu sync.Mutex
	pending := map[string]context.CancelFunc{}
	receipts := make(map[string]chan struct{})
	// Watches only forward events, so they do not take command slots.
	watches := 0
	ws.SetReadLimit(saaswire.MaxMessage)
	send := func(r saaswire.Reply) {
		if saaswire.Send(ctx, ws, r) != nil {
			cancel()
		}
	}
	resend, detach := s.gate.attach(send)
	defer detach()
	wg.Go(resend)
	changed := make(chan struct{}, 1)
	wg.Go(func() { s.reportMetrics(ctx, send) })
	wg.Go(func() {
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			s.management.Lock()
			rev := s.settings.Revision
			s.management.Unlock()
			raw, _ := json.Marshal(saaswire.Heartbeat{ConnectorState: s.snapshot().State, Version: s.opt.Version, Revision: rev, Protocol: saaswire.ProtocolV2})
			send(saaswire.Reply{ID: "event.status", Result: raw})
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			case <-changed:
			case <-s.connectorChanges():
			}
		}
	})
	for {
		typ, b, e := ws.Read(ctx)
		var cmd saaswire.Command
		if e != nil || typ != websocket.MessageBinary || !saaswire.Decode(b, &cmd) || cmd.ID == "" {
			return
		}
		if cmd.Action == "link.cancel" {
			target.Cancel(cmd.ID)
			continue
		}
		if cmd.Action == "control.refused" {
			var refusal saaswire.PiRefusal
			if !saaswire.Decode(cmd.Input, &refusal) || refusal.Error == "" {
				return
			}
			s.gate.answer(cmd.ID, refusal.Error)
			continue
		}
		if cmd.Action == "control.received" && s.gate.answer(cmd.ID, "") {
			continue
		}
		mu.Lock()
		if cmd.Action == "control.received" {
			if ready := receipts[cmd.ID]; ready != nil {
				delete(receipts, cmd.ID)
				close(ready)
			}
			mu.Unlock()
			continue
		}
		if cmd.Action == "control.cancel" {
			if stop := pending[cmd.ID]; stop != nil {
				stop()
			}
			mu.Unlock()
			continue
		}
		if pending[cmd.ID] != nil {
			mu.Unlock()
			return
		}
		watch := cmd.Action == "pi.watch"
		if !watch && len(pending)-watches >= 16 || watch && watches >= 32 {
			mu.Unlock()
			send(saaswire.Reply{ID: cmd.ID, Error: "agent_busy"})
			continue
		}
		call, stop := context.WithTimeout(ctx, saaswire.CommandTimeout(cmd.Action)-5*time.Second)
		pending[cmd.ID] = stop
		if watch {
			watches++
		}
		mu.Unlock()
		wg.Go(func() {
			defer stop()
			var result any
			var code string
			if strings.HasPrefix(cmd.Action, "link.") {
				result, code = target.Command(cmd)
			} else {
				result, code = s.onceStream(call, cmd, func(frame saaswire.Reply) {
					if (frame.Delta != "" || frame.PiTool != nil || frame.PiEvent != nil) && call.Err() == nil {
						frame.ID = cmd.ID
						// A separate one-use receipt gates each local invocation on
						// current platform admission in every execution mode.
						if e := frame.PiTool; e != nil && e.State == "running" {
							e.CallID = rand.Text()
							ready := make(chan struct{})
							mu.Lock()
							receipts[e.CallID] = ready
							mu.Unlock()
							send(frame)
							select {
							case <-ready:
							case <-call.Done():
								mu.Lock()
								delete(receipts, e.CallID)
								mu.Unlock()
							}
							return
						}
						send(frame)
					}
				})
			}
			r := saaswire.Reply{ID: cmd.ID, Error: code}
			if cmd.Action == "ci.takeover" && code != "" {
				r = r.WithTakeoverDiagnostic()
			}
			if code == "" {
				raw, err := saaswire.Marshal(result)
				if err != nil || len(raw) > saaswire.MaxMessage-256 {
					r.Error = "agent_failed"
				} else {
					r.Result = raw
				}
			}
			mu.Lock()
			delete(pending, cmd.ID)
			if watch {
				watches--
			}
			var received chan struct{}
			if code == "" && (cmd.Action == "service.relaunch" || cmd.Action == "update.apply") {
				received = make(chan struct{})
				receipts[cmd.ID] = received
			}
			mu.Unlock()
			send(r)
			if strings.HasPrefix(cmd.Action, "connector.") || strings.HasPrefix(cmd.Action, "config.") {
				select {
				case changed <- struct{}{}:
				default:
				}
			}
			if received != nil {
				// Let the controller consume the final reply before closing the socket.
				// A disconnected controller cannot block a committed local restart.
				select {
				case <-received:
				case <-ctx.Done():
				case <-time.After(3 * time.Second):
				}
				s.restart()
			}
		})
	}
}
