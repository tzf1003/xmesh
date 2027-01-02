package saasagent

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasci"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saaspi"
	"github.com/tzf1003/xmesh/internal/saasupdate"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Keep the active revision, staged config and rollback receipt consistent.
// Runner discovery, Pi and OS service queries can block independently.
func (s *Service) statusSettings(only bool) map[string]any {
	s.management.Lock()
	defer s.management.Unlock()
	status := map[string]any{"config": copyConfig(s.settings)}
	if s.rolledBackAttempt != "" {
		status["rolled_back_attempt"] = s.rolledBackAttempt
	}
	if !only {
		status["started_at"] = s.started
		status["tools"] = s.settings.Tools()
		status["device_files"] = s.opt.DeviceFiles
		status["terminal_approved"] = s.opt.Terminal
		status["terminal_allowed"] = s.opt.Terminal && s.settings.Access == "developer"
		status["pending_config"] = s.pendingConfig()
	}
	return status
}

func (s *Service) dispatch(ctx context.Context, cmd saaswire.Command) (out any, code string) {
	return s.dispatchStream(ctx, cmd, nil)
}
func (s *Service) dispatchStream(ctx context.Context, cmd saaswire.Command, emit func(saaswire.Reply)) (out any, code string) {
	if cmd.Action == "update.apply" || strings.HasPrefix(cmd.Action, "config.") || strings.HasPrefix(cmd.Action, "service.") {
		s.management.Lock()
		defer s.management.Unlock()
	}
	in := cmd.Parse()
	if in == nil || len(cmd.ID) != 32 {
		return nil, "invalid_request"
	}
	if ctx.Err() != nil {
		return nil, "agent_unavailable"
	}
	// Chunks of an upload and repeated downloads are not logged one by one.
	if saaswire.PiAttachAction(cmd.Action) && s.pi != nil && s.pi.Quiet(cmd) {
		return s.managePi(ctx, cmd, in, emit)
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
			if code == "" && s.ci != nil && (cmd.Action == "update.apply" || cmd.Action == "service.relaunch") {
				s.ci.CancelRestart()
			}
			out = nil
			code = "audit_unavailable"
		}
	}()
	switch cmd.Action {
	case "status":
		only := in.(saaswire.StatusInput).ConfigOnly
		status := s.statusSettings(only)
		if only {
			return status, ""
		}
		provider, model := s.pi.Model()
		runners := []saasci.Runner{}
		if s.ci != nil {
			runners = s.ci.Status()
		}
		status["role"], status["version"] = "agent", s.opt.Version
		status["route"], status["direction"] = s.opt.Route.Kind, "outbound"
		status["runners"] = runners
		status["pi"] = saaswire.Model{Provider: provider, Model: model}
		status["connector"] = s.connectorStatus()
		status["platform"] = runtime.GOOS
		status["arch"] = runtime.GOARCH
		status["workspace"] = s.opt.Workspace
		status["certificate_fingerprint"] = s.opt.Binding.FP
		if info, err := saasdaemon.Startup(ctx, s.opt.Binding.Server, s.opt.State, nil); err == nil {
			status["startup"] = info
		}
		status["device_id"] = s.opt.Binding.DeviceID
		status["capabilities"] = []string{"config.v2", "connector.v2", "pi.v2", "pi.v3", "ci.v2", "update.v2"}
		if outcome := saasupdate.Activation(); outcome != nil {
			status["update_outcome"] = outcome
		}
		return status, ""
	case "config.preview":
		return s.planConfig(in.(saaswire.Config))
	case "config.apply":
		return s.applyConfigAttempt(in.(saaswire.Config), cmd.ID)
	case "config.rollback":
		return s.rollbackConfig(in.(saaswire.Revision).Value)
	case "service.startup":
		value, err := saasdaemon.Startup(ctx, s.opt.Binding.Server, s.opt.State, in.(saaswire.Startup).Enabled)
		if err != nil {
			return nil, "apply_failed"
		}
		return value, ""
	case "update.check":
		b := s.opt.Binding
		link := hostwire.Link{Server: b.Server, FP: b.FP}
		result, err := saasupdate.Managed(ctx, s.opt.Version, "", in.(saaswire.UpdateInput).Version, b.Server, link.TLSConfig(nil), nil)
		if err != nil {
			return nil, "update_failed"
		}
		return result, ""
	case "service.relaunch", "update.apply":
		if s.restart == nil {
			return nil, "agent_unavailable"
		}
		if cmd.Action == "update.apply" && (s.pendingConfig() != nil || s.pi != nil && s.pi.Busy()) {
			return nil, "agent_busy"
		}
		if cmd.Action == "update.apply" && s.current != nil {
			sessions := s.current.Sessions()
			if len(sessions.PTY) > 0 || len(sessions.Exec) > 0 {
				return nil, "agent_busy"
			}
		}
		if code := s.prepareRestart(ctx); code != "" {
			return nil, code
		}
		if cmd.Action == "update.apply" {
			target := in.(saaswire.UpdateInput).Version
			b := s.opt.Binding
			var progress func(string, int)
			if target != "" && emit != nil {
				progress = func(phase string, pct int) {
					msg, _ := json.Marshal(saaswire.UpdateProgress{Phase: phase, Percent: pct})
					emit(saaswire.Reply{Delta: string(msg)})
				}
			}
			link := hostwire.Link{Server: b.Server, FP: b.FP}
			result, err := saasupdate.Managed(ctx, s.opt.Version, cmd.ID, target, b.Server, link.TLSConfig(nil), progress)
			if err != nil {
				if s.ci != nil {
					s.ci.CancelRestart()
				}
				return nil, "update_failed"
			}
			return result, ""
		}
		return map[string]bool{"ok": true, "restarting": true}, ""
	case "service.restart", "service.reload":
		if code := s.activate(s.settings, false); code != "" {
			return nil, code
		}
	case "ci.bind", "ci.unbind":
		if s.ci == nil {
			return nil, "ci_unavailable"
		}
		if _, ok := in.(saaswire.Repository); !ok {
			return nil, "invalid_request"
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
		if strings.HasPrefix(cmd.Action, "connector.") {
			return s.manageConnector(ctx, cmd)
		}
		if strings.HasPrefix(cmd.Action, "pi.") {
			return s.managePi(ctx, cmd, in, emit)
		}
		if strings.HasPrefix(cmd.Action, "ci.") {
			if s.ci == nil {
				return nil, "ci_unavailable"
			}
			return s.ci.Manage(ctx, cmd)
		}
		return nil, "invalid_request"
	}
	return map[string]bool{"ok": true}, ""
}
