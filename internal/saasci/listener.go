package saasci

import (
	"bytes"
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"sync"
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
	mu       sync.Mutex
	status   string
	emit     func(string)
	pending  []byte
	draining bool
	cancel   context.CancelFunc
	done     chan struct{}
}

func (p *listener) state() string { p.mu.Lock(); defer p.mu.Unlock(); return p.status }
func (p *listener) stop()         { p.cancel(); <-p.done }
func (p *listener) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	size := len(data)
	for len(data) != 0 {
		line, rest, found := bytes.Cut(data, []byte{'\n'})
		p.pending = append(p.pending, line[:min(len(line), 8192-len(p.pending))]...)
		if found {
			p.line(strings.ToLower(string(p.pending)))
			p.pending = nil
		}
		data = rest
	}
	return size, nil
}
func (p *listener) line(line string) {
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
		p.emit(status)
		p.status = "online"
		if p.draining {
			p.cancel()
		}
	case strings.Contains(line, "running job:"), strings.Contains(line, "checking for jobs... received"), strings.Contains(line, "received task"), strings.Contains(line, "received job"):
		p.status = "busy"
		p.emit("busy")
	case strings.Contains(line, "listening for jobs"), strings.Contains(line, "configuration loaded"), strings.Contains(line, "runner registered successfully"), strings.Contains(line, "starting runner daemon"), strings.Contains(line, "declare successfully"):
		if p.status != "busy" {
			p.status = "online"
		}
	}
}
func startListener(parent context.Context, in request, dir string, emit func(string)) (*listener, error) {
	ctx, cancel := context.WithCancel(parent)
	cmd, cleanup, err := command(ctx, in, dir, daemon(in))
	if err != nil {
		cancel()
		return nil, err
	}
	p := &listener{status: "starting", emit: emit, cancel: cancel, done: make(chan struct{})}
	cmd.Stdout = p
	cmd.Stderr = p
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, ErrUnavailable
	}
	go func() {
		defer close(p.done)
		_ = cmd.Wait()
		if ctx.Err() != nil {
			cleanup()
		}
		cancel()
		p.mu.Lock()
		defer p.mu.Unlock()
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
	if p.status != "busy" {
		p.cancel()
	}
}
