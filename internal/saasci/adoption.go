package saasci

import (
	"context"
	"time"
)

// The slot stays visible, fenced and leased while an uncommitted listener
// finishes a job. Only the local service callback survives the request.
type adoptionRollback struct {
	restore func() error
	failed  bool
}

func (i *instance) adoptionReady() bool {
	return !i.Paused && i.lease != nil && len(i.processes) == 1 && i.processes[0].ready()
}

// adopt runs under the fleet gate. Each callback may fail after making
// changes, so compensate according to observed activity, not just exit codes.
func (f *fleet) adopt(ctx context.Context, i *instance, in request, ext external) (code string) {
	if err := f.verifyExternal(ctx, in, ext, "idle"); err != nil {
		return ciCode(err)
	}
	if err := f.claim(ctx, i, ext); err != nil {
		return ciCode(err)
	}
	var old handoff
	var restore func() error
	committed := false
	defer func() {
		if !committed && f.rollbackAdoption(i, restore) != nil {
			code = "ci_failed"
		}
	}()
	if ext.service {
		var err error
		old, err = f.service(ctx, ext, f.dir)
		if err != nil {
			return ciCode(err)
		}
		if err = f.beforeBootout(ctx, i, in, ext); err != nil {
			return ciCode(err)
		}
		if err = old.stop(ctx); err != nil {
			// Cancellation of bootout does not tell us whether the service exited.
			// Probe independently of the cancelled request. Never bootstrap over a
			// surviving listener or worker.
			c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			active, probeErr := f.running(c, i.dir, false)
			cancel()
			if probeErr != nil {
				// Keep the reservation if the independent check during
				// compensation also cannot establish a safe restart.
				restore = old.restore
				return "ci_failed"
			}
			if !active {
				restore = old.restore
			}
			return ciCode(err)
		}
		restore = old.restore
	}
	if err := f.verifyExternal(ctx, in, ext, "offline"); err != nil {
		return ciCode(err)
	}
	if err := ctx.Err(); err != nil {
		return ciCode(err)
	}
	if err := f.launch(i); err != nil {
		return ciCode(err)
	}
	if err := f.awaitAdoption(ctx, in, ext, i.processes[0]); err != nil {
		return ciCode(err)
	}
	if !i.adoptionReady() {
		return "ci_failed"
	}
	if ext.service {
		if err := old.disable(ctx); err != nil {
			return ciCode(err)
		}
	}
	if err := ctx.Err(); err != nil {
		return ciCode(err)
	}
	if !i.ownsRegistration() || !i.adoptionReady() {
		return "ci_failed"
	}
	f.items[in.ID] = i
	if err := f.publish(func() bool { return ctx.Err() == nil && i.adoptionReady() }); err != nil {
		delete(f.items, in.ID)
		if ctx.Err() != nil {
			return ciCode(ctx.Err())
		}
		return "ci_failed"
	}
	committed = true
	if !i.adoptionReady() {
		// The process exited across rename. Keep the durable owner if even the
		// compensating write fails, so a restart cannot launch two owners.
		delete(f.items, in.ID)
		if f.save() == nil {
			committed = false
		} else {
			f.items[in.ID] = i
		}
		return "ci_failed"
	}
	return ""
}

// Observe both ends of startup. A provider assignment can precede the
// Worker and local log. Never overwrite a completion received during the GET.
func (f *fleet) awaitAdoption(ctx context.Context, in request, ext external, p *listener) error {
	online := false
	for {
		if p.state() == "failed" || p.exited.Load() {
			return errState
		}
		delay := 20 * time.Millisecond
		if !online {
			p.mu.Lock()
			before := p.completions
			p.mu.Unlock()
			r, err := f.externalActivity(ctx, in, ext)
			if err != nil {
				return err
			}
			online = r.Status == "online"
			if online && r.Busy {
				p.mu.Lock()
				p.remoteBusy = p.completions == before
				p.mu.Unlock()
			}
			if !online {
				delay = time.Second
			}
		}
		if online && p.ready() {
			return ctx.Err()
		}
		select {
		case <-p.done:
			return errState
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (f *fleet) rollbackAdoption(i *instance, restore func() error) error {
	if len(i.processes) == 0 && restore == nil {
		i.close()
		return nil
	}
	i.rollback = &adoptionRollback{restore: restore}
	f.items[i.Request.ID] = i
	if len(i.processes) > 0 {
		p := i.processes[0]
		active, err := f.running(f.ctx, i.dir, true)
		if p.drainRollback(active || err != nil) {
			go f.waitForRollback(i, p)
			return nil
		}
	}
	return f.finishRollback(i)
}

// Keep the gate available to status, other slots and shutdown. A worker may
// appear before its log or exit without producing a start/finish pair.
func (f *fleet) waitForRollback(i *instance, p *listener) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	done := p.done
	for {
		select {
		case <-f.ctx.Done():
			return // fleet.close owns cleanup
		case <-done:
			done = nil
		case <-ticker.C:
		}
		if done != nil {
			p.mu.Lock()
			logged := p.status == "busy" || p.remoteBusy
			p.mu.Unlock()
			if logged {
				continue
			}
		}
		// A surviving Worker may outlive its listener. Keep the lease until
		// it exits. finishRollback also checks for competing processes.
		active, err := f.running(f.ctx, i.dir, true)
		if active {
			continue
		}
		if done == nil {
			break
		}
		if err == nil {
			p.drainRollback(false)
		}
	}
	select {
	case <-f.ctx.Done():
	case f.gate <- struct{}{}:
		defer func() { <-f.gate }()
		if f.items[i.Request.ID] == i && i.rollback != nil {
			_ = f.finishRollback(i)
		}
	}
}

// Caller owns the gate. A failed restore remains visible and retryable,
// excluded from instances.json. Release the lease only after restoration.
func (f *fleet) finishRollback(i *instance) error {
	i.stop()
	if restore := i.rollback.restore; restore != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if f.checkStopped(ctx, i) != nil || restore() != nil {
			i.rollback.failed = true
			return errState
		}
	}
	delete(f.items, i.Request.ID)
	i.close()
	return nil
}
