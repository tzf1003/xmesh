package hosted

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/mcpmux"
)

const (
	listWait      = time.Second
	firstListWait = 8 * time.Second // below the 10 second limit of a refresh job
	missedFor     = time.Minute     // then an unanswered device is worth the long wait again
)

type refreshJob struct {
	generation uint64
	cancel     context.CancelFunc
	done       chan struct{}
	dirty      bool
	patient    bool // worth the long wait: the device has not answered on this connection
}

func (v *view) close() {
	v.mu.Lock()
	v.closed = true
	peers := v.peers
	for _, job := range v.jobs {
		job.cancel()
	}
	v.peers, v.jobs, v.catalog = nil, nil, nil
	v.mu.Unlock()
	for _, p := range peers {
		_ = p.bridge.Close()
	}
}

func (v *view) connect(ctx context.Context, d deviceView, up *mcp.ServerSession) (downstream, error) {
	return v.tenant.openPeer(ctx, d, v.token.ClientID, mcpmux.Options{Reverse: func() *mcp.ServerSession { return up }, Changed: func() {
		v.mu.Lock()
		if job := v.jobs[d.ID]; job != nil {
			job.dirty = true
			v.mu.Unlock()
			return
		}
		v.mu.Unlock()
		v.refresh(v.tenant.ctx, up, nil)
	}})
}

func (t *tenant) openPeer(ctx context.Context, d deviceView, client string, opts mcpmux.Options) (downstream, error) {
	tr, err := t.links.Open(ctx, d.ID, client)
	if err != nil {
		return downstream{}, err
	}
	b, err := mcpmux.Connect(ctx, tr, opts)
	if err != nil {
		_ = tr.Session.Close()
		return downstream{}, err
	}
	return downstream{d.Generation, b, tr.Session}, nil
}

// Like the local Gateway, each view coalesces in-flight work by public key.
// The short list wait keeps an unresponsive peer off the critical path. A late
// response publishes its own entries and generates tools/list_changed.
//
// Clients such as claude.ai keep a list without acting on list_changed. A list
// therefore waits longer for a device that has not answered yet, in a new
// session or after its connection was replaced, so devices behind a slow relay
// are not reported as having no tools. A device that outlasts that wait only
// gets the short one until it answers, reconnects or missedFor passes.
// ready, if set, ends the wait as soon as the caller has what it needs.
func (v *view) refresh(ctx context.Context, up *mcp.ServerSession, ready func() bool) {
	v.await(ctx, func() []deviceView {
		devices := v.tenant.devices()
		limit := v.tenant.billing.Snapshot(v.tenant.id).DeviceLimit
		return devices[:limit.Eligible(len(devices))]
	}, up, ready)
}

// The snapshot is taken under the lock, so an older one cannot be scheduled
// after a newer one.
func (v *view) await(ctx context.Context, snapshot func() []deviceView, up *mcp.ServerSession, ready func() bool) {
	v.refreshMu.Lock()
	jobs, retired := v.schedule(snapshot(), up)
	v.refreshMu.Unlock()
	for _, b := range retired {
		_ = b.Close()
	}
	wait := listWait
	v.mu.Lock()
	for _, job := range jobs {
		if job.patient {
			wait = firstListWait
		}
	}
	v.mu.Unlock()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	settled := make(chan struct{}, len(jobs))
	for _, job := range jobs {
		// Every job has its own deadline, so these goroutines always end.
		go func() { <-job.done; settled <- struct{}{} }()
	}
	for range jobs {
		if ready != nil && ready() {
			return
		}
		select {
		case <-settled:
		case <-ctx.Done():
			return
		case <-timer.C:
			if wait == firstListWait {
				v.giveUp(jobs)
			}
			return
		}
	}
}

// forget drops what was learned about a connection that is gone.
func (v *view) forget(id string) {
	delete(v.answered, id)
	delete(v.missed, id)
}

// giveUp stops later lists from waiting long for devices that did not answer.
func (v *view) giveUp(jobs map[string]*refreshJob) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for id, job := range jobs {
		// A job that has finished is no longer in v.jobs.
		if job.patient && v.jobs[id] == job {
			job.patient = false
			v.missed[id] = time.Now()
		}
	}
}

// routable reports whether the device or tool that a call names is published.
// A unified list keeps its names when devices join or reconnect, so a client can
// name a device that this view has not loaded on its current connection.
func (v *view) routable(name string, raw json.RawMessage) bool {
	var in struct{ Device string }
	_ = json.Unmarshal(raw, &in)
	v.mu.Lock()
	defer v.mu.Unlock()
	if in.Device != "" {
		return slices.ContainsFunc(v.catalog, func(r target) bool { return r.device.Name == in.Device && !r.peer.session.Closed() })
	}
	_, ok := v.exposed[name]
	return ok
}

func (v *view) schedule(devices []deviceView, up *mcp.ServerSession) (map[string]*refreshJob, []*mcpmux.Bridge) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil, nil
	}
	active := map[string]deviceView{}
	for _, d := range devices {
		active[d.ID] = d
	}
	// Whatever comes back after being offline is a new connection.
	for id := range v.missed {
		if !active[id].Online {
			v.forget(id)
		}
	}
	for id := range v.answered {
		if !active[id].Online {
			v.forget(id)
		}
	}
	var retired []*mcpmux.Bridge
	for id, p := range v.peers {
		if d, ok := active[id]; !ok || p.generation != d.Generation || p.session.Closed() {
			retired = append(retired, p.bridge)
			delete(v.peers, id)
			v.forget(id)
		}
	}
	for id, job := range v.jobs {
		if d, ok := active[id]; !ok || !d.Online || job.generation != d.Generation {
			job.cancel()
			delete(v.jobs, id)
			v.forget(id)
		}
	}
	keep := make([]target, 0, len(v.catalog))
	for _, r := range v.catalog {
		if p, ok := v.peers[r.device.ID]; ok && p.bridge == r.peer.bridge && active[r.device.ID].Online {
			keep = append(keep, r)
		}
	}
	if len(keep) != len(v.catalog) {
		v.publish(keep)
	}
	pending := map[string]*refreshJob{}
	for _, d := range devices {
		if !d.Online {
			continue
		}
		job := v.jobs[d.ID]
		if job == nil {
			ctx, cancel := context.WithTimeout(v.tenant.ctx, 10*time.Second)
			job = &refreshJob{generation: d.Generation, cancel: cancel, done: make(chan struct{}), patient: !v.answered[d.ID] && time.Since(v.missed[d.ID]) > missedFor}
			v.jobs[d.ID] = job
			go v.refreshPeer(ctx, up, d, job, v.peers[d.ID])
		}
		pending[d.ID] = job
	}
	return pending, retired
}

func (v *view) refreshPeer(ctx context.Context, up *mcp.ServerSession, d deviceView, job *refreshJob, p downstream) {
	defer close(job.done)
	defer job.cancel()
	var err error
	fresh := p.bridge == nil
	if fresh {
		p, err = v.connect(ctx, d, up)
	}
	var tools []*mcp.Tool
	if err == nil {
		tools, err = p.bridge.Tools(ctx)
	}
	v.mu.Lock()
	current := v.jobs[d.ID] == job
	if current {
		delete(v.jobs, d.ID)
	}
	if !current || err != nil || ctx.Err() != nil || p.session.Closed() {
		v.mu.Unlock()
		if current && err != nil {
			slog.Warn("device tool list failed", "device", d.ID, "error", err)
		}
		if fresh && p.bridge != nil {
			_ = p.bridge.Close()
		}
		return
	}
	v.peers[d.ID] = p
	delete(v.missed, d.ID)
	v.answered[d.ID] = true
	// Make a new slice: callers may still hold pointers into the last snapshot.
	next := make([]target, 0, len(v.catalog)+len(tools))
	for _, existing := range v.catalog {
		if existing.device.ID != d.ID {
			next = append(next, existing)
		}
	}
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		backend := mcpmux.ToolBackend(tool)
		if allowed(v.token.Scopes, d.Name, tool.Name, backend) {
			next = append(next, target{d, p, tool, backend})
		}
	}
	slices.SortStableFunc(next, func(a, b target) int { return strings.Compare(a.device.ID, b.device.ID) })
	v.publish(next)
	dirty := job.dirty
	v.mu.Unlock()
	if dirty {
		go v.refresh(v.tenant.ctx, up, nil)
	}
}
