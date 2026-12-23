//go:build !windows

package saasci

import (
	"context"
	"os/exec"
)

func (f *fleet) platformTakeover(func(context.Context, string) bool) {}

func startRunnerCommand(_ context.Context, cmd *exec.Cmd, _ request, _ *listener) (func() error, error) {
	return cmd.Wait, cmd.Start()
}
