package saasagent

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tzf1003/xmesh/internal/saaslogin"
)

func TestConnectorLoginRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c connectorControl
		start := time.Now()
		calls := 0
		expected := new(saaslogin.Session)
		got, err := c.restore(t.Context(), func() (*saaslogin.Session, error) {
			calls++
			if calls <= 7 {
				return nil, saaslogin.ErrStorageUnavailable
			}
			return expected, nil
		})
		if err != nil || got != expected || time.Since(start) != 182*time.Second || c.status.State != "starting" {
			t.Fatal("keyring retry", err, calls, time.Since(start), c.status.State)
		}
	})
	for _, terminal := range []error{saaslogin.ErrLoginRequired, errors.New("invalid")} {
		var c connectorControl
		calls := 0
		_, err := c.restore(t.Context(), func() (*saaslogin.Session, error) {
			calls++
			return nil, terminal
		})
		if err != terminal || calls != 1 {
			t.Fatal("retried a missing or invalid grant")
		}
	}
}

func TestConnectorLoginDiagnosisAndStop(t *testing.T) {
	for _, unlock := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := connectorControl{diagnose: make(chan chan struct{})}
			calls := 0
			done := make(chan error, 1)
			go func() {
				_, err := c.restore(ctx, func() (*saaslogin.Session, error) {
					calls++
					if unlock && calls == 2 {
						return new(saaslogin.Session), nil
					}
					return nil, saaslogin.ErrStorageUnavailable
				})
				done <- err
			}()
			synctest.Wait()
			if c.status.Error != "keyring_unavailable" || !c.status.Enabled || c.status.Running || c.status.Authorized {
				t.Fatal("unavailable keyring reported ready")
			}
			reply := make(chan struct{})
			c.diagnose <- reply
			<-reply
			cancel()
			if err := <-done; calls != 2 || (unlock && err != nil) || (!unlock && !errors.Is(err, context.Canceled)) {
				t.Fatal("diagnosis or cancellation failed", err, calls)
			}
		})
	}
}
