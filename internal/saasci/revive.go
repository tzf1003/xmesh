package saasci

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A listener which exits on its own (a network failure, a crash or a runner
// self-update) is started again, waiting longer after each attempt.
const (
	reviveEvery  = 5 * time.Second
	reviveFirst  = 15 * time.Second
	reviveMax    = 5 * time.Minute
	reviveStable = 10 * time.Minute
)

type backoff struct {
	next  time.Time
	delay time.Duration
}

// supervise revives listeners until the manager is closed.
func (m *Manager) supervise() {
	tick := time.NewTicker(reviveEvery)
	defer tick.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case now := <-tick.C:
			m.revive(now)
		}
	}
}

func (m *Manager) revive(now time.Time) {
	f := m.fleet
	select {
	case <-m.ctx.Done():
		return
	case f.gate <- struct{}{}:
		defer func() { <-f.gate }()
	}
	// A planned restart stops listeners on purpose, and an adoption which is
	// waiting for its provider owns the fleet although the gate is free.
	if m.ctx.Err() != nil || m.restarting.Load() || f.transferDone != nil {
		return
	}
	for _, i := range f.items {
		f.revive(i, now)
	}
}

func exitedListener(p *listener) bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// Caller owns the gate.
func (f *fleet) revive(i *instance, now time.Time) {
	if i.rollback != nil || i.Paused {
		return
	}
	// No listener at all means an earlier start failed.
	missing := len(i.processes) == 0 && auto(i.Request)
	if !missing && !slices.ContainsFunc(i.processes, exitedListener) {
		if now.Sub(i.revival.next) >= reviveStable {
			i.revival = backoff{}
		}
		return
	}
	if i.revival.delay == 0 {
		i.revival = backoff{next: now.Add(reviveFirst), delay: reviveFirst}
		return
	}
	if now.Before(i.revival.next) {
		return
	}
	i.revival.delay = min(2*i.revival.delay, reviveMax)
	i.revival.next = now.Add(i.revival.delay)

	var err error
	switch {
	case i.Adopted:
		if !f.vacated(i) {
			return
		}
		i.stop()
		err = f.launch(i)
	case missing:
		for n := range i.Request.Concurrency {
			if f.occupied(i, n) {
				return
			}
		}
		err = f.launch(i)
	default:
		// Leave the other slots alone, as they may be running jobs.
		for n, p := range i.processes {
			if !exitedListener(p) || f.occupied(i, n) {
				continue
			}
			next, e := f.startSlot(i, n)
			if e != nil {
				err = e
				continue
			}
			i.processes[n] = next
		}
	}
	if err != nil {
		slog.Warn("runner restart failed", "runner", i.Request.Name, "error", err)
	}
}

// A Worker can outlive its listener. Never give a slot a second owner. Only
// GitHub runners on the host have processes which can be told apart by slot.
func (f *fleet) occupied(i *instance, n int) bool {
	if i.Request.Source.Provider != "github" || i.Request.Mode != "host" {
		return false
	}
	active, err := f.running(f.ctx, i.slot(n), false)
	return active || err != nil
}

// vacated reports whether an adopted registration may be started again. The
// person who owns the device can have gone back to the original service.
func (f *fleet) vacated(i *instance) bool {
	ctx, cancel := context.WithTimeout(f.ctx, 8*time.Second)
	defer cancel()
	ext, ok := f.findContext(ctx, i.Request.ID)
	if !ok || !matches(ext, i.Request) || f.holds(ctx, ext) {
		return false
	}
	// A busy or unverifiable slot at boot has a saved owner but no lease.
	return i.lease != nil || f.claim(ctx, i, ext) == nil
}

func launchdHolds(ctx context.Context, ext external) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	return serviceLoaded(ctx, ext, func(c context.Context, args ...string) ([]byte, error) {
		return exec.CommandContext(c, "/bin/launchctl", args...).Output()
	})
}

// serviceLoaded reports whether launchd has the runner's original service
// loaded. No runner process is visible between two runs of its listener.
// Anything which cannot be established counts as loaded.
func serviceLoaded(ctx context.Context, ext external, ctl func(context.Context, ...string) ([]byte, error)) bool {
	path := migratedPlist(ext.dir)
	marker := filepath.Join(ext.dir, ".service")
	if !absent(marker) {
		raw, err := os.ReadFile(marker)
		if err != nil {
			return true
		}
		path = strings.TrimSpace(string(raw))
	}
	if path == "" {
		return false
	}
	label := strings.TrimSuffix(filepath.Base(path), ".plist")
	if !agentLabel.MatchString(label) && !migratedLabel.MatchString(label) {
		return true
	}
	// Slot numbers may be reused under a different repository.
	if a, ok := readAgent(ctx, path); ok && a.WorkingDirectory != ext.dir && migratedLabel.MatchString(label) {
		return false
	}
	_, err := ctl(ctx, "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+label)
	return !serviceMissing(err)
}

// Only a service-not-found result proves absence.
func serviceMissing(err error) bool {
	var exit interface{ ExitCode() int }
	return errors.As(err, &exit) && exit.ExitCode() == 113
}
