package saasci

import (
	"bytes"
	"context"
	"encoding/json"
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
	ctl := func(c context.Context, args ...string) *exec.Cmd {
		return exec.CommandContext(c, "/bin/launchctl", args...)
	}
	status, err := ctl(ctx, "print", target).Output()
	if err != nil || !bytes.Contains(status, []byte("path = "+path+"\n")) {
		return none, ErrNotAllowed
	}
	data, err := os.ReadFile(path)
	if err != nil || saveJSON(backup, ext.ID+".launch.json", map[string]any{"label": a.Label, "plist": data}) != nil {
		return none, errState
	}
	unchanged := func() bool { current, err := os.ReadFile(path); return err == nil && bytes.Equal(data, current) }
	disabled := false
	return handoff{
		stop: func(c context.Context) error {
			if !unchanged() {
				return ErrNotAllowed
			}
			return ctl(c, "bootout", target).Run()
		},
		disable: func(c context.Context) error {
			if !unchanged() {
				return ErrNotAllowed
			}
			disabled = true
			return ctl(c, "disable", target).Run()
		},
		restore: func() error {
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if !unchanged() {
				return ErrNotAllowed
			}
			if disabled {
				if err := ctl(c, "enable", target).Run(); err != nil {
					return err
				}
			}
			return ctl(c, "bootstrap", domain, path).Run()
		},
	}, nil
}
