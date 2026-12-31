package saasci

import (
	"bytes"
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tzf1003/xmesh/internal/ci"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Keep bounded job metadata. Listener output and job names may contain secrets.
type jobHistory struct {
	mu   sync.Mutex
	rows []saaswire.CIJob
}

func (h *jobHistory) list() []saaswire.CIJob {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]saaswire.CIJob{}, h.rows...)
}
func (h *jobHistory) handler(in request) func(string) {
	var id string
	var start time.Time
	var release func()
	return func(state string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if state == "busy" {
			if id != "" {
				return
			}
			if in.KeepAwake {
				release = ci.SystemInhibitor()()
			}
			id = rand.Text()
			start = time.Now()
			j := saaswire.CIJob{ID: id, RunnerID: in.ID, SourceName: in.Source.Name, RunnerName: in.Name, Provider: in.Source.Provider, Target: in.Target, SourceID: in.Source.ID, Status: "running", StartedAt: start.UTC().Format(time.RFC3339Nano)}
			if in.Scope == "repo" {
				j.LogURL = strings.TrimRight(in.Source.BaseURL, "/") + "/" + in.Target + "/actions"
			}
			h.rows = slices.Insert(h.rows, 0, j)
			if len(h.rows) > 64 {
				h.rows = h.rows[:64]
			}
			return
		}
		if id == "" {
			return
		}
		if release != nil {
			release()
			release = nil
		}
		for n := range h.rows {
			j := &h.rows[n]
			if j.ID == id {
				j.Status = state
				j.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
				j.DurationMS = time.Since(start).Milliseconds()
				break
			}
		}
		id = ""
	}
}

type listener struct {
	mu          sync.Mutex
	pid         int
	provider    string
	forgejo     forgejoTask
	giteaTaskID string
	status      string
	emit        func(string)
	pending     []byte
	overflow    bool
	draining    bool
	rollback    bool
	remoteBusy  bool
	completions uint64
	exited      atomic.Bool
	cancel      context.CancelFunc
	done        chan struct{}
}

func (p *listener) state() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rollback || p.remoteBusy && p.status == "online" {
		// Fence planned restarts until the old service owns the slot again.
		return "busy"
	}
	return p.status
}

// A successful provider lookup may be stale. Require evidence from this child
// as well, including the interval between Wait returning and log finalization.
func (p *listener) ready() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.done:
		return false
	default:
		return !p.exited.Load() && !p.draining && (p.status == "online" || p.status == "busy")
	}
}

// Worker discovery can precede the listener's first job log. Keep the slot
// reserved in that interval, without manufacturing a job record.
func (p *listener) drainRollback(worker bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rollback, p.draining = true, true
	if worker || p.status == "busy" || p.remoteBusy {
		return true
	}
	p.cancel()
	return false
}
func (p *listener) stop() { p.cancel(); <-p.done }
func (p *listener) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	size := len(data)
	for len(data) != 0 {
		line, rest, found := bytes.Cut(data, []byte{'\n'})
		if len(p.pending)+len(line) > 8192 {
			p.overflow = true
			p.pending = nil
		}
		if !p.overflow {
			p.pending = append(p.pending, line...)
		}
		if found {
			if !p.overflow {
				p.line(string(p.pending))
			}
			p.pending = nil
			p.overflow = false
		}
		data = rest
	}
	return size, nil
}
func (p *listener) line(line string) {
	if p.provider == "gitea" && p.giteaLine(line) {
		return
	}
	if p.provider == "forgejo" {
		p.forgejoLine(line)
		return
	}
	line = strings.ToLower(line)
	switch {
	case strings.Contains(line, "completed with result:"), strings.Contains(line, "job succeeded"), strings.Contains(line, "job failed"), strings.Contains(line, "task completed"), strings.Contains(line, "task finished"):
		status := "completed"
		switch {
		case strings.Contains(line, "fail"):
			status = "failed"
		case strings.Contains(line, "cancel"):
			status = "cancelled"
		case strings.Contains(line, "succeeded"):
			status = "succeeded"
		}
		p.finishJob(status)
	case strings.Contains(line, "running job:"), strings.Contains(line, "checking for jobs... received"), strings.Contains(line, "received task"), strings.Contains(line, "received job"):
		p.status = "busy"
		p.emit("busy")
	case strings.Contains(line, "listening for jobs"), strings.Contains(line, "configuration loaded"), strings.Contains(line, "runner registered successfully"), strings.Contains(line, "starting runner daemon"), strings.Contains(line, "declare successfully"):
		if p.status != "busy" {
			p.status = "online"
		}
	}
}

// Called with mu held, after the runner has finished reporting the job.
func (p *listener) finishJob(status string) {
	p.completions++
	p.remoteBusy = false
	p.emit(status)
	p.status = "online"
	if p.draining {
		p.cancel()
	}
}

func startListener(parent context.Context, in request, dir string, emit func(string)) (*listener, error) {
	run := daemon(in)
	if in.Source.Provider == "forgejo" {
		if err := forgejoEvents(in, dir, &run); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(parent)
	cmd, cleanup, err := command(ctx, in, dir, run)
	if err != nil {
		cancel()
		return nil, err
	}
	p := &listener{provider: in.Source.Provider, status: "starting", emit: emit, cancel: cancel, done: make(chan struct{})}
	if p.provider == "forgejo" {
		// Only the daemon's stderr carries structured events. Job stdout is untrusted.
		p.forgejo.base = strings.TrimRight(in.Source.BaseURL, "/")
		if in.Mode == "isolated" {
			cmd.Args = slices.Insert(cmd.Args, 2, "--log-driver=none")
		}
	} else if p.provider != "gitea" {
		cmd.Stdout = p
	}
	cmd.Stderr = p
	wait, err := startRunnerCommand(ctx, cmd, in, p)
	if err != nil {
		cancel()
		return nil, ErrUnavailable
	}
	p.pid = cmd.Process.Pid
	go func() {
		defer close(p.done)
		_ = wait()
		p.exited.Store(true)
		// A client which died by itself can leave its container running,
		// and the replacement listener would share its directory.
		cleanup()
		cancel()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.pending = nil
		p.status = "failed"
		p.emit("cancelled")
	}()
	return p, nil
}

// drain stops an idle slot now and a busy slot on the completion event.
func (p *listener) drain() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.draining = true
	if p.status != "busy" && !p.remoteBusy {
		p.cancel()
	}
}
