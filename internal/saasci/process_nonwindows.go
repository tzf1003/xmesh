//go:build !windows

package saasci

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func (f *fleet) platformTakeover(func(context.Context, string) bool) {}

func startRunnerCommand(_ context.Context, cmd *exec.Cmd, _ request, _ *listener) (func() error, error) {
	return cmd.Wait, cmd.Start()
}

func runnerProcess(ctx context.Context, dir string, workerOnly bool) (bool, error) {
	if runtime.GOOS == "darwin" {
		return macRunnerActive(ctx, dir, workerOnly)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// Request executable names only, never arguments or process environments.
	out, err := exec.CommandContext(ctx, "ps", "-axww", "-o", "comm=").Output()
	if err != nil {
		return false, ErrUnavailable
	}
	for _, line := range strings.Split(string(out), "\n") {
		path := strings.TrimSpace(line)
		name := filepath.Base(path)
		if name != "Runner.Worker" && (workerOnly || name != "Runner.Listener") {
			continue
		}
		if !filepath.IsAbs(path) {
			return false, ErrUnavailable
		}
		if filepath.Clean(filepath.Dir(filepath.Dir(path))) == dir {
			return true, nil
		}
	}
	return false, nil
}
