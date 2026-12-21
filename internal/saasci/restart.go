package saasci

import (
	"context"
	"errors"
)

var ErrBusy = errors.New("CI runner is busy")

// Busy is a conservative snapshot. Changes in flight also block a restart.
func (m *Manager) Busy() bool {
	if m == nil || m.fleet == nil {
		return false
	}
	select {
	case m.edits <- struct{}{}:
		defer func() { <-m.edits }()
	default:
		return true
	}
	select {
	case m.fleet.gate <- struct{}{}:
		defer func() { <-m.fleet.gate }()
	default:
		return true
	}
	return m.busyLocked()
}
func (m *Manager) busyLocked() bool {
	if m.fleet.transferDone != nil {
		return true
	}
	if m.core != nil {
		for _, b := range m.core.Bindings() {
			for _, in := range b.Instances {
				if in.Job != nil || string(in.State) == "busy" {
					return true
				}
			}
		}
	}
	for _, i := range m.fleet.items {
		if i.rollback != nil && !i.rollback.failed {
			return true
		}
		for _, p := range i.processes {
			if p.state() == "busy" {
				return true
			}
		}
	}
	return false
}

// PrepareRestart fences new mutations and stops idle listeners without changing
// the saved autostart policy. On ErrBusy no runner is stopped. After success
// the caller must close the manager or call CancelRestart if restart is aborted.
func (m *Manager) PrepareRestart(ctx context.Context) error {
	if m == nil || m.fleet == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m.edits <- struct{}{}:
		defer func() { <-m.edits }()
	default:
		return ErrBusy
	}
	f := m.fleet
	select {
	case f.gate <- struct{}{}:
		defer func() { <-f.gate }()
	default:
		return ErrBusy
	}
	if err := m.ctx.Err(); err != nil {
		return err
	}
	if m.restarting.Load() {
		return nil
	}
	if m.busyLocked() {
		return ErrBusy
	}
	for _, i := range f.items {
		if i.Adopted && len(i.processes) > 0 {
			if worker, err := f.running(ctx, i.dir, true); err != nil || worker {
				return ErrBusy
			}
		}
	}
	if m.core != nil {
		m.core.SetDraining(true)
	}
	// Recheck all slots under the same locks used by job notifications before
	// cancelling even the first listener. Never wait for exit holding these locks.
	var listeners []*listener
	for _, i := range f.items {
		for _, p := range i.processes {
			p.mu.Lock()
			listeners = append(listeners, p)
		}
	}
	var err error
	for _, p := range listeners {
		if p.status == "busy" || p.remoteBusy {
			err = ErrBusy
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil {
		m.restarting.Store(true)
		for _, p := range listeners {
			p.cancel()
		}
	} else if m.core != nil {
		m.core.SetDraining(false)
	}
	for _, p := range listeners {
		p.mu.Unlock()
	}
	if err != nil {
		return err
	}
	for _, p := range listeners {
		select {
		case <-p.done:
		case <-ctx.Done():
			go m.CancelRestart()
			return ctx.Err()
		}
	}
	return nil
}

// CancelRestart resumes only previously active bindings.
func (m *Manager) CancelRestart() {
	if m == nil || m.fleet == nil || !m.restarting.Load() {
		return
	}
	f := m.fleet
	select {
	case f.gate <- struct{}{}:
		defer func() { <-f.gate }()
	case <-m.ctx.Done():
		return
	}
	if !m.restarting.Load() || m.ctx.Err() != nil {
		return
	}
	for _, i := range f.items {
		if !i.Paused && len(i.processes) > 0 {
			i.stop()
			_ = f.launch(i)
		}
	}
	if m.core != nil {
		m.core.SetDraining(false)
	}
	m.restarting.Store(false)
}
