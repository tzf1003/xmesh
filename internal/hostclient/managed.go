package hostclient

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"time"

	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

// RunManaged holds the relay lease across both the tool and management
// channels. Neither may follow a new local authorization without fresh consent.
func RunManaged(ctx context.Context, state string, b hostwire.Binding, id *device.Identity, accept Accept, log *audit.Logger, manage func(context.Context) error) error {
	dir := hostedDir(state)
	wait, stop := context.WithTimeout(ctx, time.Second)
	lock, err := filelock.Acquire(wait, filepath.Join(dir, runtimeLock))
	stop()
	if err != nil {
		return errBusy
	}
	defer lock.Close()
	r, err := readRecord(dir, bindingFile)
	if err != nil || !r.valid() || !r.Enabled || !reflect.DeepEqual(b, r.Binding) {
		return errChanged
	}
	active, cancel := context.WithCancel(ctx)
	defer cancel()
	closeRelay, err := startRelay(active, state, id, b, accept, log, cancel)
	if err != nil {
		return err
	}
	defer closeRelay()
	done := make(chan error, 1)
	go func() { done <- manage(active) }()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-active.Done():
			<-done
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errRefused
		case err := <-done:
			cancel()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == nil || errors.Is(err, context.Canceled) {
				return errRefused
			}
			return err
		case <-tick.C:
			next, err := readRecord(dir, bindingFile)
			if err != nil || !reflect.DeepEqual(next, r) {
				cancel()
				<-done
				return errChanged
			}
		}
	}
}
