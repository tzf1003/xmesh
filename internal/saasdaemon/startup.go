package saasdaemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/hostwire"
)

// Startup changes only the next login. Never unload the active control process.
func Startup(ctx context.Context, origin, state string, enabled *bool) (map[string]any, error) {
	if !hostwire.ValidOrigin(origin) || !filepath.IsAbs(state) {
		return nil, errConfig
	}
	s, err := currentUser()
	if err != nil {
		return nil, err
	}
	s.platform, s.run = runtime.GOOS, execute
	s.identify(origin, filepath.Clean(state))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.startup(ctx, enabled)
}
func (s service) startup(ctx context.Context, enabled *bool) (map[string]any, error) {
	mode := "startup"
	if enabled != nil {
		mode = "startup_off"
		if *enabled {
			mode = "startup_on"
		}
	}
	unavailable := map[string]any{"supported": false, "recovery": false}
	var on bool
	if s.platform == "windows" {
		b, _ := json.Marshal(taskRequest{operation(mode), s.name, s.user, "", "connector run --server " + s.origin})
		out, err := s.run(ctx, s.tool, base64.StdEncoding.EncodeToString(b), "-NoProfile", "-NonInteractive", "-Command", taskScript)
		if err != nil {
			return nil, errService
		}
		switch out {
		case "absent", "other":
			return unavailable, nil
		case "on":
			on = true
		case "off":
		default:
			return nil, errService
		}
	} else {
		data, err := s.installed()
		if err != nil {
			return nil, err
		}
		if len(data) == 0 {
			return unavailable, nil
		}
		unit := s.name + ".service"
		domain := "gui/" + s.user
		if enabled != nil {
			op := "disable"
			if *enabled {
				op = "enable"
			}
			switch s.platform {
			case "linux":
				err = s.command(ctx, "--user", op, unit)
			case "darwin":
				err = s.command(ctx, op, domain+"/"+s.name)
			default:
				return unavailable, nil
			}
			if err != nil {
				return nil, err
			}
		}
		switch s.platform {
		case "darwin":
			out, err := s.run(ctx, s.tool, "", "print-disabled", domain)
			if err != nil {
				return nil, errService
			}
			on = true
			for line := range strings.SplitSeq(out, "\n") {
				k, v, ok := strings.Cut(line, "=>")
				if ok && strings.Trim(strings.TrimSpace(k), `"`) == s.name {
					v = strings.TrimSpace(v)
					on = v == "enabled" || v == "false"
				}
			}
		case "linux":
			out, err := s.run(ctx, s.tool, "", "--user", "is-enabled", unit)
			if out != "disabled" && (err != nil || out != "enabled") {
				return nil, errService
			}
			on = out == "enabled"
		default:
			return unavailable, nil
		}
	}
	if enabled != nil && *enabled != on {
		return nil, errService
	}
	return map[string]any{"supported": true, "enabled": on, "recovery": on}, nil
}
