package saasagent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/tzf1003/xmesh/internal/identity"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/saaspi"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

const piClient = "xmesh:account-pi:v1"

func (s *Service) managePi(ctx context.Context, cmd saaswire.Command, in any, emit func(saaswire.Reply)) (any, string) {
	var text func(string)
	if emit != nil {
		text = func(delta string) { emit(saaswire.Reply{Delta: delta}) }
	}
	if cmd.Action == "pi.watch" {
		if emit == nil {
			return nil, "invalid_request"
		}
		return s.pi.Watch(ctx, cmd, func(event saaswire.PiEvent) { emit(saaswire.Reply{PiEvent: &event}) })
	}
	if send, ok := in.(saaswire.PiSend); ok && cmd.Action == "pi.start" && send.DeviceMode != "" {
		if len(send.Tools) == 0 {
			return nil, "pi_tools_unavailable"
		}
		// The tool session lives as long as the turn, not this request.
		device, closeSession, err := s.piSession(context.WithoutCancel(ctx), cmd.ID, send)
		if err != nil {
			return nil, "pi_tools_unavailable"
		}
		device.Admit, device.Close = s.gate.admit(cmd.ID, send.DeviceMode, send.ModeRevision), closeSession
		// Only a watched turn: older platforms check every call of pi.send by name.
		saaspi.WithShowFile(device)
		out, code := s.pi.ManageWithTools(ctx, cmd, nil, device)
		if code != "" {
			closeSession()
		}
		return out, code
	}
	if send, ok := in.(saaswire.PiSend); ok && cmd.Action == "pi.send" && send.DeviceMode != "" {
		if emit == nil || len(send.Tools) == 0 {
			return nil, "pi_tools_unavailable"
		}
		device, closeSession, err := s.piSession(ctx, cmd.ID, send)
		if err != nil {
			return nil, "pi_tools_unavailable"
		}
		defer closeSession()
		device.Notify = func(event saaswire.PiToolEvent) { emit(saaswire.Reply{PiTool: &event}) }
		return s.pi.ManageWithTools(ctx, cmd, text, device)
	}
	out, code := s.pi.Manage(ctx, cmd, text)
	if cmd.Action == "pi.profiles" && code == "" {
		s.mu.RLock()
		out.(map[string]any)["device_tools"] = s.settings.PiTools(s.opt.Terminal)
		out.(map[string]any)["device_files"] = s.opt.DeviceFiles
		out.(map[string]any)["supports_full_access"] = true
		out.(map[string]any)["live_turns"] = true
		s.mu.RUnlock()
	}
	return out, code
}

// Each turn owns one session on the selected device's active runtime. A config
// change closes it. A pending approval cannot migrate to a replacement runtime.
func (s *Service) piSession(ctx context.Context, trace string, send saaswire.PiSend) (*saaspi.DeviceTools, func() error, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	current := s.current
	p := identity.Principal{Node: s.opt.Binding.Peer.DeviceID, OAuthClient: piClient, Tags: []string{"tag:ingress"}}
	execution := saaswire.PiExecutionMode(send.DeviceMode)
	if execution {
		p.Tags = append(p.Tags, "tag:pi")
	}
	tr, err := current.Transport(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	bridge, err := mcpmux.Connect(ctx, tr, mcpmux.Options{})
	if err != nil {
		return nil, nil, err
	}
	tools, err := bridge.Tools(ctx)
	if err != nil {
		bridge.Close()
		return nil, nil, err
	}
	local := s.settings.PiTools(s.opt.Terminal)
	d := &saaspi.DeviceTools{Platform: runtime.GOOS, DeviceFiles: s.opt.DeviceFiles && execution}
	d.CWD = filepath.Join(s.opt.Workspace, filepath.FromSlash(s.settings.Directory), filepath.FromSlash(s.settings.DefaultCWD))
	allowed := func(name string) bool {
		return saaswire.PiModeAllows(send.DeviceMode, name) && slices.Contains(local, name) && slices.Contains(send.Tools, name)
	}
	for _, tool := range tools {
		if mcpmux.ToolBackend(tool) == "" && allowed(tool.Name) {
			d.Specs = append(d.Specs, saaspi.ToolSpec{Name: tool.Name, Description: tool.Description, Parameters: tool.InputSchema})
		}
	}
	d.Call = func(ctx context.Context, name string, args json.RawMessage) (any, bool) {
		// Not held across the call: a long command must not stall a
		// configuration save and every reader queued behind it.
		s.mu.RLock()
		replaced := current != s.current
		s.mu.RUnlock()
		if replaced || ctx.Err() != nil || !allowed(name) {
			return map[string]string{"error": "policy_denied"}, true
		}
		r, err := bridge.Call(mcpmux.WithTraceID(ctx, trace), name, args, mcpmux.Progress{})
		if err != nil || r == nil || r.StructuredContent == nil {
			return map[string]string{"error": "device_unavailable"}, true
		}
		out := r.StructuredContent
		if fields, ok := out.(map[string]any); ok && !r.IsError {
			switch name {
			case "sys_info":
				out = map[string]any{"hostname": fields["hostname"], "os": fields["os"], "arch": fields["arch"], "path_sep": fields["path_sep"], "shells": fields["shells"]}
			case "exec_run":
				return out, fields["exit_code"] != float64(0)
			}
		}
		return out, r.IsError
	}
	return d, bridge.Close, nil
}
