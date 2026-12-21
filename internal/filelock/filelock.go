// Package filelock provides process-scoped locks on local persistent files.
package filelock

import (
	"context"
	"os"
	"time"
)

// Acquire waits for an exclusive lock. Closing the returned file releases it;
// the operating system also releases the lock when the process exits. The lock
// file must remain in place so all contenders continue to lock the same inode.
func Acquire(ctx context.Context, path string) (*os.File, error) {
	return AcquireWithWait(ctx, path, -1)
}

// AcquireWithWait starts the wait budget when the first lock attempt encounters
// contention. A slow file open must not be mistaken for an active owner.
// Zero allows one attempt, a negative duration waits until ctx is canceled.
func AcquireWithWait(ctx context.Context, path string, maxWait time.Duration) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			f.Close()
			return nil, err
		}
		locked, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		if locked {
			return f, nil
		}
		if maxWait == 0 {
			f.Close()
			return nil, context.DeadlineExceeded
		}
		if maxWait > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, maxWait)
			defer cancel()
			maxWait = -1
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			f.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
