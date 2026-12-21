package saasupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// The process that initiated the first live update remains the service's
// parent. Further replacements return to this same supervisor, so repeated
// updates don't accumulate processes or depend on a graphical login.
const RelaunchExit = 82
const parentKey = "XMESH_SAAS_SERVICE_PARENT"
const bootTimeout = 90 * time.Second

func Supervised() bool {
	return os.Getenv(parentKey) == strconv.Itoa(os.Getppid())
}

// Recover a trial interrupted by a host restart. Called with the platform
// instance lock held, before the candidate can open its management channel.
func RecoverInterrupted(exe, server string) (bool, error) {
	if Supervised() || publisherFingerprint() == "" {
		return false, nil
	}
	t, err := readTrial(exe, publisherFingerprint())
	if err != nil || t == nil || t.Owner != ownerID(server) {
		return false, nil
	}
	return true, t.finish(context.Background(), false)
}

func ready(path string, pid int, version string) bool {
	var r struct {
		Online  bool   `json:"online"`
		PID     int    `json:"pid"`
		Version string `json:"version"`
	}
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, &r) == nil && r.Online && r.PID == pid && r.Version == version
}

// Monitor the authenticated runtime, not the candidate's version command.
// A stale runtime file or an unrelated process cannot acknowledge a trial.
func waitHealthy(ctx context.Context, ended <-chan error, online func() bool, stable, timeLimit time.Duration) bool {
	deadline := time.NewTimer(timeLimit)
	defer deadline.Stop()
	tick := time.NewTicker(min(250*time.Millisecond, stable))
	defer tick.Stop()
	var since time.Time
	for {
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-ended:
			return false
		case now := <-tick.C:
			if !online() {
				since = time.Time{}
				continue
			}
			if since.IsZero() {
				since = now
			}
			if now.Sub(since) >= stable {
				return true
			}
		}
	}
}

// Supervise starts only the existing local service entry point. The controller
// cannot supply its arguments, executable, health signal or recovery path.
func Supervise(ctx context.Context, exe, state, server string) (bool, error) {
	key := publisherFingerprint()
	if key == "" {
		return false, nil
	}
	t, err := readTrial(exe, key)
	if t == nil || t.Owner != ownerID(server) {
		return false, err
	}
	for {
		if t != nil && (t.Owner != ownerID(server) || !matches(exe, t.Pending.Asset)) {
			return true, errConflict
		}
		child := exec.Command(exe, "connector", "run", "--server", server)
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		child.Env = append(os.Environ(), parentKey+"="+strconv.Itoa(os.Getpid()))
		ended := make(chan error, 1)
		err = child.Start()
		if err == nil {
			go func() { ended <- child.Wait(); close(ended) }()
		} else if t == nil {
			return true, err
		}
		if t != nil {
			healthy := err == nil && waitHealthy(ctx, ended, func() bool {
				return ready(filepath.Join(state, "runtime.json"), child.Process.Pid, t.Pending.Version)
			}, 3*time.Second, bootTimeout)
			if !healthy && err == nil {
				_ = child.Process.Kill()
				<-ended
			}
			if finishErr := t.finish(context.Background(), healthy); finishErr != nil {
				if healthy {
					_ = child.Process.Kill()
					<-ended
				}
				return true, fmt.Errorf("确认客户端版本失败: %w", finishErr)
			}
			if !healthy {
				if ctx.Err() != nil {
					return true, ctx.Err()
				}
				fmt.Fprintln(os.Stderr, "新版本启动未通过检查，正在恢复上一版本。")
				t = nil
				continue
			}
		}
		select {
		case <-ctx.Done():
			stopService(child, ended)
			return true, ctx.Err()
		case err = <-ended:
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != RelaunchExit {
				return true, err
			}
		}
		t, err = readTrial(exe, key)
		if err != nil {
			return true, err
		}
	}
}

func stopService(child *exec.Cmd, ended <-chan error) {
	if err := child.Process.Signal(os.Interrupt); err == nil {
		select {
		case <-ended:
			return
		case <-time.After(8 * time.Second):
		}
	}
	_ = child.Process.Kill()
	<-ended
}
