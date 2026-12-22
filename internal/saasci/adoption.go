package saasci

import (
	"context"
	"errors"
	"runtime"
	"time"
)

var (
	errRunnerUnverified   = errors.New("runner process ownership could not be verified")
	errServiceUnavailable = errors.New("runner service state unavailable")
	errHandoffTimeout     = errors.New("previous runner did not finish shutting down")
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

// Keep the lease and the mutation fence, but allow inventory reads while
// waiting for the provider. The callback must not access the fleet map.
func (f *fleet) waitForProvider(id string, fn func() error) error {
	f.transferID = id
	f.transferDone = make(chan struct{})
	<-f.gate
	defer func() {
		f.gate <- struct{}{}
		close(f.transferDone)
		f.transferDone = nil
		f.transferID = ""
	}()
	return fn()
}

// adopt runs under the fleet gate. Each callback may fail after making
// changes, so compensate according to observed activity, not just exit codes.
func (f *fleet) adopt(ctx context.Context, i *instance, in request, ext external) (code string) {
	before, err := f.externalActivity(ctx, in, ext)
	if err != nil {
		return ciCode(err)
	}
	if before.Busy {
		return "ci_busy"
	}
	if err := f.claim(ctx, i, ext); err != nil {
		return ciCode(err)
	}
	var old handoff
	var restore func() error
	committed := false
	defer func() {
		if !committed && i.rollback == nil && f.rollbackAdoption(i, restore) != nil {
			code = "ci_failed"
		}
	}()
	if ext.service || runtime.GOOS == "darwin" {
		old, err = f.service(ctx, ext, f.dir)
		if err != nil {
			return ciCode(err)
		}
	}
	if old.state == "standalone" && before.Status != "online" {
		return ciCode(errRunnerUnverified)
	}
	if old.stop != nil {
		if err := f.beforeBootout(ctx, i, in, ext, old.state == "standalone"); err != nil {
			return ciCode(err)
		}
		if err := old.stop(ctx); err != nil {
			if old.pending != nil && (old.pending() || old.interrupted != nil && old.interrupted()) {
				// The listener may have exited before its last Worker. Keep
				// the reservation even when only the Worker survived.
				i.rollback = &adoptionRollback{restore: old.restore}
				f.items[i.Request.ID] = i
				go f.waitForDeparture(i, old)
				return "ci_handoff_timeout"
			}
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
	}
	restore = old.restore
	if err := f.waitForProvider(ext.ID, func() error { return f.waitOffline(ctx, in, ext, old.stop != nil) }); err != nil {
		return ciCode(err)
	}
	if err := ctx.Err(); err != nil {
		return ciCode(err)
	}
	if old.beforeStart != nil {
		if err := old.beforeStart(ctx); err != nil {
			return ciCode(err)
		}
	}
	if err := f.launch(i); err != nil {
		return ciCode(err)
	}
	if err := f.waitForProvider(ext.ID, func() error { return f.awaitAdoption(ctx, in, ext, i.processes[0]) }); err != nil {
		return ciCode(err)
	}
	if !i.adoptionReady() {
		return "ci_failed"
	}
	if old.disable != nil {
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
	var finalErr error
	if err := f.publish(func() bool {
		// Recheck after fsync. A provider session alone could belong to
		// another machine. Require the listener started by this transaction.
		if f.classic != nil {
			if pid := i.processes[0].pid; pid <= 0 {
				finalErr = errRunnerUnverified
			} else {
				_, finalErr = f.classic.probe(ctx, ext, pid)
			}
		}
		return finalErr == nil && i.ownsRegistration() && ctx.Err() == nil && i.adoptionReady()
	}); err != nil {
		delete(f.items, in.ID)
		if finalErr != nil {
			return ciCode(finalErr)
		}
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

// The original listener may still be deleting its provider session after
// the request timed out. Retain the directory lock. Never send another
// signal or race its launcher by starting a replacement.
func (f *fleet) waitForDeparture(i *instance, old handoff) {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	grace := old.grace
	if grace <= 0 {
		grace = time.Minute
	}
	deadline := time.Now().Add(grace)
	for {
		select {
		case <-f.ctx.Done():
			return
		case <-tick.C:
		}
		if old.pending() && time.Now().Before(deadline) {
			continue
		}
		active, probeErr := f.running(f.ctx, i.dir, true)
		if active || probeErr != nil && time.Now().Before(deadline) {
			continue
		}
		select {
		case <-f.ctx.Done():
			return
		case f.gate <- struct{}{}:
			defer func() { <-f.gate }()
			if f.items[i.Request.ID] == i && i.rollback != nil {
				if old.pending() || probeErr != nil {
					// The original process ignored the interrupt. Release
					// back to that exact idle owner only. If its identity is
					// uncertain, leave repair available without signalling.
					c, cancel := context.WithTimeout(f.ctx, 4*time.Second)
					defer cancel()
					if probeErr == nil && old.sameOwner != nil && i.ownsRegistration() && old.sameOwner(c) {
						delete(f.items, i.Request.ID)
						i.close()
					} else {
						i.rollback.failed = true
					}
					return
				}
				_ = f.finishRollback(i)
			}
			return
		}
	}
}

// Observe both ends of startup. A provider assignment can precede the
// Worker and local log. Never overwrite a completion received during the GET.
func (f *fleet) awaitAdoption(ctx context.Context, in request, ext external, p *listener) error {
	online := false
	failures := 0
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
			if errors.Is(err, ErrUnavailable) && failures < 3 && ctx.Err() == nil {
				failures++
				select {
				case <-p.done:
					return errState
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(failures) * time.Second):
					continue
				}
			}
			if err != nil {
				return err
			}
			failures = 0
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
	if len(i.processes) == 0 && restore != nil {
		if active, err := f.running(f.ctx, i.dir, true); err == nil && active {
			go f.waitForDeparture(i, handoff{pending: func() bool { return false }})
			return nil
		}
	}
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
