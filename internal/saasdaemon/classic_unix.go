//go:build !windows

package saasdaemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

func (s service) classicNames(_ context.Context) ([]string, error) {
	ext := ".service"
	if s.platform == "darwin" {
		ext = ".plist"
	}
	entries, err := os.ReadDir(s.directory)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, errFile
	}
	var names []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), ext); ok && !entry.IsDir() {
			names = append(names, name)
		}
	}
	return names, nil
}

func (s service) classicInfo(ctx context.Context) (Classic, error) {
	var c Classic
	st, err := os.Lstat(s.path())
	if err != nil || !st.Mode().IsRegular() || st.Size() > 128<<10 || st.Mode().Perm()&0022 != 0 {
		return c, errClassicChanged
	}
	raw, err := os.ReadFile(s.path())
	if err != nil {
		return c, errFile
	}
	c.Name = s.name
	c.Digest = fmt.Sprintf("%x", sha256.Sum256(raw))
	switch s.platform {
	case "darwin":
		out, err := s.run(ctx, "/usr/bin/plutil", string(raw), "-convert", "json", "-o", "-", "--", "-")
		var def struct {
			Label, Program   string
			ProgramArguments []string
			RunAtLoad        bool
		}
		if err != nil || json.Unmarshal([]byte(out), &def) != nil || def.Label != s.name {
			return c, errClassicChanged
		}
		err = c.matchArgs(def.ProgramArguments, s.platform)
		if err != nil {
			return c, err
		}
		if def.Program != "" && def.Program != def.ProgramArguments[0] {
			return c, errClassicChanged
		}
		domain := "gui/" + s.user
		info, err := s.run(ctx, s.tool, "", "print", domain+"/"+c.Name)
		if err != nil {
			var status interface{ ExitCode() int }
			if !errors.As(err, &status) || status.ExitCode() != 113 {
				return c, errClassicState
			}
		} else {
			c.Loaded = true
			props := serviceFields(info, " = ")
			if props["path"] != s.path() || props["program"] != def.ProgramArguments[0] {
				return c, errClassicChanged
			}
			switch props["state"] {
			case "running":
				c.Running = true
			case "not running", "waiting", "exited":
				if def.RunAtLoad {
					return c, errTransition
				}
			case "spawn scheduled", "spawned", "starting", "terminating", "SIGTERMed", "exiting", "waiting for fork", "throttled":
				return c, errTransition
			default:
				return c, errClassicState
			}
		}
		flags, err := s.run(ctx, s.tool, "", "print-disabled", domain)
		if err != nil || !strings.Contains(flags, "disabled services") {
			return c, errClassicState
		}
		c.Enabled = true
		for line := range strings.SplitSeq(flags, "\n") {
			k, v, ok := strings.Cut(line, "=>")
			if !ok || strings.Trim(strings.TrimSpace(k), `"`) != s.name {
				continue
			}
			switch strings.TrimSpace(v) {
			case "enabled", "false":
				c.Enabled = true
			case "disabled", "true":
				c.Enabled = false
			default:
				return c, errClassicState
			}
		}
	case "linux":
		// The Linux distribution installs a separate Node.js web panel.
		// Its systemd arguments are not in the classic node's quoted format.
		// Keep the unit in the sharing check (it may set XMESH_BIN).
		if s.name == "xmesh-webui" && bytes.HasPrefix(raw, []byte("# Written by `xmesh-webui install`")) &&
			bytes.Count(raw, []byte("ExecStart=")) == 1 && bytes.Contains(raw, []byte("/xmesh-webui.js")) {
			return c, errNotNode
		}
		args, err := systemdArgs(raw)
		if err != nil {
			return c, err
		}
		err = c.matchArgs(args, s.platform)
		if err != nil {
			return c, err
		}
		out, err := s.run(ctx, s.tool, "", "--user", "show", "--property=FragmentPath,DropInPaths,NeedDaemonReload,ActiveState,UnitFileState,OOMPolicy", s.name+".service")
		if err != nil {
			return c, errClassicState
		}
		props := serviceFields(out, "=")
		if props["FragmentPath"] != s.path() || props["NeedDaemonReload"] != "no" {
			return c, errClassicChanged
		}
		c.DropInDigest, err = s.classicDropIn(props)
		if err != nil {
			return c, errClassicChanged
		}
		switch props["ActiveState"] {
		case "active":
			c.Running = true
		case "inactive", "failed":
		case "activating", "deactivating", "reloading":
			return c, errTransition
		default:
			return c, errClassicState
		}
		switch props["UnitFileState"] {
		case "enabled":
			c.Enabled = true
		case "disabled":
		default:
			return c, errClassicState
		}
	default:
		return c, errService
	}
	return c, nil
}

func serviceFields(output, separator string) map[string]string {
	props := map[string]string{}
	for line := range strings.SplitSeq(output, "\n") {
		if k, v, found := strings.Cut(strings.TrimSpace(line), separator); found {
			if _, seen := props[k]; !seen {
				props[k] = v
			}
		}
	}
	return props
}

// The classic Linux installer escapes spaces in the executable and quotes
// each argument. Reject expansion and overrides instead of running a shell.
func systemdArgs(raw []byte) ([]string, error) {
	var args []string
	for _, line := range bytes.Split(raw, []byte("\n")) {
		value, ok := strings.CutPrefix(strings.TrimSpace(string(line)), "ExecStart=")
		if !ok {
			continue
		}
		if len(args) != 0 || strings.ContainsAny(value, "$%") {
			return nil, errClassicChanged
		}
		exe, rest, ok := strings.Cut(value, " ")
		if !ok {
			return nil, errClassicChanged
		}
		args = append(args, strings.ReplaceAll(exe, `\x20`, " "))
		for rest != "" {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil || quoted[0] != '"' {
				return nil, errClassicChanged
			}
			arg, err := strconv.Unquote(quoted)
			if err != nil {
				return nil, errClassicChanged
			}
			args = append(args, arg)
			rest = strings.TrimSpace(rest[len(quoted):])
		}
	}
	return args, nil
}

func (s service) changeClassic(ctx context.Context, live, want Classic) error {
	action := "disable"
	if want.Enabled {
		action = "enable"
	}
	if s.platform == "linux" {
		unit := s.name + ".service"
		if live.Enabled != want.Enabled {
			if err := s.command(ctx, "--user", action, unit); err != nil {
				return err
			}
		}
		if live.Running != want.Running {
			op := "stop"
			if want.Running {
				op = "start"
			}
			return s.command(ctx, "--user", op, unit)
		}
		return nil
	}
	domain := "gui/" + s.user
	target := domain + "/" + s.name
	if !want.Loaded {
		if live.Enabled != want.Enabled {
			if err := s.command(ctx, action, target); err != nil {
				return err
			}
		}
		if live.Loaded {
			return s.command(ctx, "bootout", target)
		}
		return nil
	}
	// A manually loaded, disabled service needs to be enabled for bootstrap.
	if !live.Enabled && (want.Enabled || !live.Loaded) {
		if err := s.command(ctx, "enable", target); err != nil {
			return err
		}
	}
	if !live.Loaded {
		if err := s.command(ctx, "bootstrap", domain, s.path()); err != nil {
			return err
		}
	}
	if want.Running && !live.Running {
		if err := s.command(ctx, "kickstart", target); err != nil {
			return err
		}
	}
	if !want.Enabled {
		return s.command(ctx, "disable", target)
	}
	return nil
}
