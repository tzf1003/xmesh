package saasagent

import (
	"context"
	"errors"
	"time"

	"github.com/tzf1003/xmesh/internal/saasci"
	"github.com/tzf1003/xmesh/internal/saaspi"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func (s *Service) dispatch(ctx context.Context, cmd saaswire.Command) (out any, code string) {
	s.management.Lock()
	defer s.management.Unlock()
	in := cmd.Parse()
	if in == nil || len(cmd.ID) != 32 {
		return nil, "invalid_request"
	}
	if ctx.Err() != nil {
		return nil, "agent_unavailable"
	}
	started := time.Now()
	// Record intent before side effects. Neither side logs arguments, credentials,
	// repository names, conversation contents or response bodies.
	event := map[string]any{"event": "control_call", "caller": "control:" + s.opt.Binding.TenantID, "actor": "control", "device": s.opt.Binding.DeviceID, "time": started.UTC().Format(time.RFC3339Nano), "status": "ok", "trace_id": cmd.ID, "tool": "agent." + cmd.Action + ".requested", "duration_ms": 0}
	if err := s.log.Write(event); err != nil {
		return nil, "audit_unavailable"
	}
	defer func() {
		event["tool"] = "agent." + cmd.Action
		event["time"] = time.Now().UTC().Format(time.RFC3339Nano)
		event["duration_ms"] = time.Since(started).Milliseconds()
		if code != "" {
			event["status"] = "error"
			event["error"] = code
		}
		if err := s.log.Write(event); err != nil {
			out = nil
			code = "audit_unavailable"
		}
	}()
	switch cmd.Action {
	case "status":
		provider, model := s.pi.Model()
		runners := []saasci.Runner{}
		if s.ci != nil {
			runners = s.ci.Status()
		}
		status := map[string]any{"role": "agent", "version": s.opt.Version, "started_at": s.started, "route": s.opt.Route.Kind, "direction": "outbound", "config": s.settings, "runners": runners, "pi": saaswire.Model{Provider: provider, Model: model}}
		if s.opt.Login != nil {
			status["connector"] = s.path.Status()
		}
		return status, ""
	case "config.apply":
		if code := s.activate(in.(saaswire.Config), true); code != "" {
			return nil, code
		}
	case "service.restart":
		if code := s.activate(s.settings, false); code != "" {
			return nil, code
		}
	case "ci.bind", "ci.unbind":
		if s.ci == nil {
			return nil, "ci_unavailable"
		}
		op := s.ci.Bind
		if cmd.Action == "ci.unbind" {
			op = s.ci.Unbind
		}
		err := op(ctx, in.(saaswire.Repository).Repo)
		if errors.Is(err, saasci.ErrNotAllowed) {
			return nil, "ci_not_allowed"
		}
		if errors.Is(err, saasci.ErrUnavailable) {
			return nil, "ci_unavailable"
		}
		if err != nil {
			return nil, "ci_failed"
		}
	case "pi.configure":
		m := in.(saaswire.Model)
		if err := s.pi.Configure(m.Provider, m.Model); err != nil {
			if errors.Is(err, saaspi.ErrInvalid) {
				return nil, "invalid_request"
			}
			return nil, "pi_failed"
		}
	case "pi.chat":
		if provider, model := s.pi.Model(); provider == "" || model == "" {
			return nil, "pi_not_configured"
		}
		text, err := s.pi.Chat(ctx, in.(saaswire.Chat).Text)
		if errors.Is(err, saaspi.ErrNotConfigured) {
			return nil, "pi_not_configured"
		}
		if err != nil {
			return nil, "pi_failed"
		}
		return saaswire.Chat{Text: text}, ""
	case "pi.reset":
		if err := s.pi.Reset(); err != nil {
			return nil, "pi_failed"
		}
	default:
		return nil, "invalid_request"
	}
	return map[string]bool{"ok": true}, ""
}
