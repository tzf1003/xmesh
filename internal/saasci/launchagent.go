package saasci

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var agentLabel = regexp.MustCompile(`^actions\.runner\.[A-Za-z0-9_.-]{1,200}$`)

var migratedLabel = regexp.MustCompile(`^app\.xmesh\.legacy-ci\.[1-9][0-9]{0,5}$`)

// A migration LaunchAgent belongs to the current login and points to a
// numbered slot under the classic per-device CI tree. Its runner has no
// upstream .service marker. Do not accept arbitrary launchd jobs or scripts.
func migratedPlist(dir string) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	root := filepath.Join(home, "Library", "Application Support", "xmesh")
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) || filepath.Clean(dir) != dir {
		return ""
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 4 || parts[1] != "ci" {
		return ""
	}
	label := "app.xmesh.legacy-ci." + parts[3]
	if !migratedLabel.MatchString(label) {
		return ""
	}
	return filepath.Join(agentRoot(), label+".plist")
}

type launchAgent struct {
	Label, WorkingDirectory, Program, UserName string
	ProgramArguments                           []string
}

func agentRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "LaunchAgents")
}
func readAgent(ctx context.Context, path string) (launchAgent, bool) {
	var a launchAgent
	label := strings.TrimSuffix(filepath.Base(path), ".plist")
	if runtime.GOOS != "darwin" || os.Getuid() <= 0 || (!agentLabel.MatchString(label) && !migratedLabel.MatchString(label)) || path != filepath.Join(agentRoot(), label+".plist") || !regular(path, 64<<10) {
		return a, false
	}
	raw, err := exec.CommandContext(ctx, "/usr/bin/plutil", "-convert", "json", "-o", "-", "--", path).Output()
	if err != nil || json.Unmarshal(raw, &a) != nil || a.Label != label || a.Program != "" || len(a.ProgramArguments) != 1 || !filepath.IsAbs(a.WorkingDirectory) {
		return a, false
	}
	if migratedLabel.MatchString(label) {
		if migratedPlist(a.WorkingDirectory) != path || a.UserName != "" && a.UserName != account("host") || a.ProgramArguments[0] != filepath.Join(a.WorkingDirectory, "run.sh") {
			return a, false
		}
	} else if a.UserName != account("host") || a.ProgramArguments[0] != filepath.Join(a.WorkingDirectory, "runsvc.sh") {
		return a, false
	}
	return a, true
}
func launchAgentDirs(ctx context.Context) []string {
	paths, _ := filepath.Glob(filepath.Join(agentRoot(), "actions.runner.*.plist"))
	migrated, _ := filepath.Glob(filepath.Join(agentRoot(), "app.xmesh.legacy-ci.*.plist"))
	paths = append(migrated, paths...)
	var dirs []string
	for _, path := range paths[:min(len(paths), 64)] {
		if a, ok := readAgent(ctx, path); ok {
			dirs = append(dirs, a.WorkingDirectory)
		}
	}
	return dirs
}

// handoff only controls the verified per-user service. Never invoke a service
// script from the runner directory or signal a process by a discovered PID.
type handoff struct {
	stop, disable func(context.Context) error
	restore       func() error
}

func oldService(ctx context.Context, ext external, backup string) (handoff, error) {
	return serviceWithControl(ctx, ext, backup, func(c context.Context, args ...string) ([]byte, error) {
		return exec.CommandContext(c, "/bin/launchctl", args...).Output()
	}, runnerProcess)
}

func serviceWithControl(ctx context.Context, ext external, backup string,
	ctl func(context.Context, ...string) ([]byte, error),
	running func(context.Context, string, bool) (bool, error),
) (handoff, error) {
	var none handoff
	marker := filepath.Join(ext.dir, ".service")
	path := migratedPlist(ext.dir)
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		if !regular(marker, 4096) {
			return none, ErrNotAllowed
		}
		raw, err := os.ReadFile(marker)
		if err != nil {
			return none, errState
		}
		path = strings.TrimSpace(string(raw))
		if !agentLabel.MatchString(strings.TrimSuffix(filepath.Base(path), ".plist")) {
			return none, ErrNotAllowed
		}
	}
	a, ok := readAgent(ctx, path)
	if !ok || a.WorkingDirectory != ext.dir {
		return none, ErrNotAllowed
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	target := domain + "/" + a.Label
	loaded := func(c context.Context) (bool, error) {
		status, err := ctl(c, "print", target)
		if err != nil {
			// As in saasdaemon.query, only a service-not-found result
			// proves absence. A failed observation cannot authorize bootstrap.
			var exit interface{ ExitCode() int }
			if errors.As(err, &exit) && exit.ExitCode() == 113 {
				return false, nil
			}
			return false, err
		}
		for line := range strings.SplitSeq(string(status), "\n") {
			if entry, ok := strings.CutPrefix(strings.TrimSpace(line), "path = "); ok {
				if entry == path {
					return true, nil
				}
				break
			}
		}
		return false, ErrNotAllowed
	}
	if ok, _ := loaded(ctx); !ok {
		return none, ErrNotAllowed
	}
	data, err := os.ReadFile(path)
	if err != nil || saveJSON(backup, ext.ID+".launch.json", map[string]any{"label": a.Label, "plist": data}) != nil {
		return none, errState
	}
	unchanged := func() bool {
		if !regular(path, 64<<10) {
			return false
		}
		current, err := os.ReadFile(path)
		return err == nil && bytes.Equal(data, current)
	}
	disabled := false
	return handoff{
		stop: func(c context.Context) error {
			if ok, _ := loaded(c); !ok || !unchanged() {
				return ErrNotAllowed
			}
			// launchd has no conditional bootout tied to GitHub job assignment.
			if active, err := running(c, ext.dir, true); err != nil || active {
				return ErrBusy
			}
			_, err := ctl(c, "bootout", target)
			if err != nil {
				return err
			}
			if present, err := loaded(c); err != nil || present {
				return ErrUnavailable
			}
			return nil
		},
		disable: func(c context.Context) error {
			if !unchanged() {
				return ErrNotAllowed
			}
			if present, err := loaded(c); err != nil || present {
				return ErrUnavailable
			}
			_, err := ctl(c, "disable", target)
			disabled = err == nil
			return err
		},
		restore: func() error {
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if !unchanged() {
				return ErrNotAllowed
			}
			present, err := loaded(c)
			if err != nil {
				return err
			}
			if disabled {
				if _, err := ctl(c, "enable", target); err != nil {
					return err
				}
				disabled = false
			}
			if present {
				return nil
			}
			if active, err := running(c, ext.dir, false); err != nil || active {
				return ErrBusy
			}
			// A failing bootstrap can also mean the original service has
			// already returned. Confirm the loaded path in both cases.
			_, _ = ctl(c, "bootstrap", domain, path)
			if present, err := loaded(c); err != nil || !present {
				return ErrUnavailable
			}
			return nil
		},
	}, nil
}
