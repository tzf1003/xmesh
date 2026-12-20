package saasagent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tzf1003/xmesh/internal/saasci"
)

// Only pass fixed operational messages. This filter never touches s.log.
func (s *Service) logMessage(level, message string) {
	s.mu.RLock()
	enabled := s.settings.LogEnabled(level)
	s.mu.RUnlock()
	if enabled && s.opt.Output != nil {
		fmt.Fprintln(s.opt.Output, message)
	}
}

// Call under management before service.relaunch or update.apply. A successful
// preparation holds the CI fence until shutdown or an explicit CancelRestart.
// Use the active timeout even when the staged snapshot includes another one.
func (s *Service) prepareRestart(ctx context.Context) string {
	if ctx.Err() != nil {
		return "agent_unavailable"
	}
	if s.ci == nil {
		return ""
	}
	code := waitForCI(ctx, s.settings.CIDrainTimeout(), s.ci.PrepareRestart)
	switch code {
	case "":
		s.logMessage("debug", "CI 运行器已排空。")
	case "ci_busy":
		s.logMessage("warn", "CI 排空超时，已保留当前作业。")
	case "ci_unavailable":
		s.logMessage("error", "CI 运行器无法准备重启。")
	}
	return code
}

func waitForCI(parent context.Context, timeout time.Duration, prepare func(context.Context) error) string {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		err := prepare(ctx)
		if err == nil {
			return ""
		}
		if ctx.Err() != nil {
			break
		}
		if !errors.Is(err, saasci.ErrBusy) {
			return "ci_unavailable"
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	if parent.Err() != nil {
		return "agent_unavailable"
	}
	return "ci_busy"
}
