package hostclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/filelock"
)

// Start follows the local authorization for one Agent. Network retries and
// logical session recovery belong to the manager for that binding generation.
func Start(parent context.Context, stateDir string, id *device.Identity, accept Accept, log *audit.Logger) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		dir := hostedDir(stateDir)
		tick := time.NewTicker(150 * time.Millisecond)
		defer tick.Stop()
		warned := false
		var refused *record
		for ctx.Err() == nil {
			r, err := readRecord(dir, bindingFile)
			if refused != nil && !reflect.DeepEqual(*refused, r) {
				refused = nil
			}
			switch {
			case errors.Is(err, os.ErrNotExist):
				err = nil
			case err != nil || !r.valid():
				err = errState
			case r.Enabled && refused == nil:
				err = runBinding(ctx, stateDir, id, r, accept, log, tick.C)
				if errors.Is(err, errRefused) {
					fmt.Fprintln(os.Stderr, errRefused)
					refused, err = &r, nil
				}
			}
			if err != nil && !warned && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "无法启用平台连接，请检查本机绑定状态和设备身份")
			}
			warned = err != nil
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

var errRefused = errors.New("平台已拒绝设备连接，请重新绑定")

func runBinding(ctx context.Context, stateDir string, id *device.Identity, r record, accept Accept, log *audit.Logger, tick <-chan time.Time) error {
	dir := hostedDir(stateDir)
	acquire, stop := context.WithTimeout(ctx, time.Second)
	lock, err := filelock.Acquire(acquire, filepath.Join(dir, runtimeLock))
	stop()
	if err != nil {
		return err
	}
	defer lock.Close()
	// Recheck under the relay lock. Unbind can have finished since the first read.
	current := func() bool {
		next, err := readRecord(dir, bindingFile)
		return err == nil && reflect.DeepEqual(next, r)
	}
	if !current() {
		return nil
	}
	active, cancel := context.WithCancel(ctx)
	defer cancel()
	closeRelay, err := startRelay(active, stateDir, id, r.Binding, accept, log, cancel)
	if err != nil {
		return err
	}
	defer closeRelay()
	for {
		select {
		case <-active.Done():
			if ctx.Err() != nil {
				return nil
			}
			return errRefused
		case <-tick:
			if !current() {
				return nil
			}
		}
	}
}
