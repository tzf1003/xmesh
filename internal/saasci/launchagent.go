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
		if ctx.Err() != nil {
			break
		}
		if a, ok := readAgent(ctx, path); ok {
			dirs = append(dirs, a.WorkingDirectory)
		}
	}
	return dirs
}

// All callbacks are scoped to a registration verified under its directory
// lease. Inventory uses the same plan but never executes its callbacks.
type handoff struct {
	state         string
	pending       func() bool
	interrupted   func() bool
	sameOwner     func(context.Context) bool
	grace         time.Duration
	stop, disable func(context.Context) error
	beforeStart   func(context.Context) error
	restore       func() error
}

func takeoverState(ctx context.Context, ext external) string {
	if runtime.GOOS == "linux" {
		if ext.service {
			return "unverified"
		}
		active, err := runnerProcess(ctx, ext.dir, false)
		if err != nil {
			return "unverified"
		}
		if active {
			return "busy"
		}
		return "stopped"
	}
	if runtime.GOOS != "darwin" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	h, err := oldService(ctx, ext, "")
	switch {
	case ctx.Err() != nil:
		return "unavailable"
	case errors.Is(err, ErrBusy):
		return "busy"
	case errors.Is(err, errServiceUnavailable), errors.Is(err, ErrUnavailable):
		return "unavailable"
	case err != nil:
		return "unverified"
	}
	if h.state == "service" {
		active, err := runnerProcess(ctx, ext.dir, true)
		if err != nil {
			return "unavailable"
		}
		if active {
			return "busy"
		}
	}
	return h.state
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
	} else if !ext.service && (path == "" || absent(path)) {
		return independentPlan(ctx, ext, marker, path)
	}
	a, ok := readAgent(ctx, path)
	if ok && a.WorkingDirectory != ext.dir && !ext.service && migratedLabel.MatchString(a.Label) && absent(marker) {
		// Slot numbers may be reused under a different repository. Never
		// unload, disable or back up the other repository's login entry.
		return independentPlan(ctx, ext, marker, path)
	}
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
	present, err := loaded(ctx)
	if err != nil || !present && !migratedLabel.MatchString(a.Label) {
		return none, errServiceUnavailable
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return none, errState
	}
	var independent handoff
	if !present {
		independent, err = standalonePlan(ctx, ext)
		if err != nil {
			return none, err
		}
	}
	if backup != "" && saveJSON(backup, ext.ID+".launch.json", map[string]any{"label": a.Label, "plist": data}) != nil {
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
	h := handoff{
		state: "service",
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
	}
	if !present {
		// A migration plist may have been staged while run.sh was still
		// active. Reject a concurrent login loading it during the handoff.
		check := func(c context.Context) error {
			if yes, e := loaded(c); e != nil || yes || !unchanged() {
				return errServiceUnavailable
			}
			return nil
		}
		if stop := independent.stop; stop != nil {
			independent.stop = func(c context.Context) error {
				if err := check(c); err != nil {
					return err
				}
				return stop(c)
			}
		}
		guard := independent.beforeStart
		independent.beforeStart = func(c context.Context) error {
			if err := check(c); err != nil {
				return err
			}
			return guard(c)
		}
		// Preserve any previous disabled override on rollback.
		out, err := ctl(ctx, "print-disabled", domain)
		if err != nil {
			return none, errServiceUnavailable
		}
		wasDisabled := false
		for line := range strings.SplitSeq(string(out), "\n") {
			if name, value, found := strings.Cut(line, "=>"); found && strings.TrimSpace(name) == strconv.Quote(a.Label) {
				wasDisabled = strings.TrimSpace(value) == "disabled"
			}
		}
		if !wasDisabled {
			independent.disable = func(c context.Context) error {
				if err := check(c); err != nil {
					return err
				}
				// A timeout can arrive after launchd applied the override.
				// Restore the previously enabled state in either case.
				disabled = true
				_, err := ctl(c, "disable", target)
				return err
			}
		}
		restore := independent.restore
		independent.restore = func() error {
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := check(c); err != nil {
				return err
			}
			if disabled {
				if _, err := ctl(c, "enable", target); err != nil {
					return err
				}
				disabled = false
			}
			if restore != nil {
				return restore()
			}
			return nil
		}
		return independent, nil
	}
	return h, nil
}

func independentPlan(ctx context.Context, ext external, marker, path string) (handoff, error) {
	check := func(c context.Context) error {
		if !absent(marker) {
			return errServiceUnavailable
		}
		if path == "" || absent(path) {
			return nil
		}
		a, ok := readAgent(c, path)
		if !ok || !migratedLabel.MatchString(a.Label) {
			return errServiceUnavailable
		}
		other, err := filepath.EvalSymlinks(a.WorkingDirectory)
		if err != nil || other == ext.dir {
			return errRunnerUnverified
		}
		return nil
	}
	if err := check(ctx); err != nil {
		return handoff{}, err
	}
	h, err := standalonePlan(ctx, ext)
	if err != nil {
		return handoff{}, err
	}
	guard := func(fn func(context.Context) error) func(context.Context) error {
		return func(c context.Context) error {
			if err := check(c); err != nil {
				return err
			}
			return fn(c)
		}
	}
	if h.stop != nil {
		h.stop = guard(h.stop)
	}
	h.beforeStart = guard(h.beforeStart)
	if restore := h.restore; restore != nil {
		h.restore = func() error {
			c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := check(c); err != nil {
				return err
			}
			return restore()
		}
	}
	return h, nil
}

func absent(path string) bool {
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
}
