package hosted

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/mcpmux"
)

type refreshJob struct {
	generation uint64
	cancel     context.CancelFunc
	done       chan struct{}
	dirty      bool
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
		v.refresh(v.tenant.ctx, up)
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
func (v *view) refresh(ctx context.Context, up *mcp.ServerSession) {
	v.refreshMu.Lock()
	devices := v.tenant.devices()
	limit := v.tenant.billing.Snapshot(v.tenant.id).DeviceLimit
	pending, retired := v.schedule(devices[:limit.Eligible(len(devices))], up)
	v.refreshMu.Unlock()
	for _, b := range retired {
		_ = b.Close()
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for _, done := range pending {
		select {
		case <-done:
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		}
	}
}

func (v *view) schedule(devices []deviceView, up *mcp.ServerSession) ([]chan struct{}, []*mcpmux.Bridge) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil, nil
	}
	active := map[string]deviceView{}
	for _, d := range devices {
		active[d.ID] = d
	}
	var retired []*mcpmux.Bridge
	for id, p := range v.peers {
		if d, ok := active[id]; !ok || p.generation != d.Generation || p.session.Closed() {
			retired = append(retired, p.bridge)
			delete(v.peers, id)
		}
	}
	for id, job := range v.jobs {
		if d, ok := active[id]; !ok || !d.Online || job.generation != d.Generation {
			job.cancel()
			delete(v.jobs, id)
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
	var pending []chan struct{}
	for _, d := range devices {
		if !d.Online {
			continue
		}
		job := v.jobs[d.ID]
		if job == nil {
			ctx, cancel := context.WithTimeout(v.tenant.ctx, 10*time.Second)
			job = &refreshJob{d.Generation, cancel, make(chan struct{}), false}
			v.jobs[d.ID] = job
			go v.refreshPeer(ctx, up, d, job, v.peers[d.ID])
		}
		pending = append(pending, job.done)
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
		if fresh && p.bridge != nil {
			_ = p.bridge.Close()
		}
		return
	}
	v.peers[d.ID] = p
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
		go v.refresh(v.tenant.ctx, up)
	}
}
