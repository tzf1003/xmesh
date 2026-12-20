package saasdaemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-ole/go-ole"
)

func TestSchedulerDiagnostics(t *testing.T) {
	e := ole.NewErrorWithDescription(0x80070002, "private description")
	if !hasHRESULT(e, 0x80070002) || hasHRESULT(e, 1) || hasHRESULT(errOther, 1) {
		t.Fatal("incorrect HRESULT match")
	}
	err := schedulerError("GetTask", e)
	if !errors.Is(err, errService) || !strings.Contains(err.Error(), "GetTask 0x80070002") || strings.Contains(err.Error(), "private") {
		t.Fatal("diagnostic must contain only a sanitized scheduler error")
	}
}

func TestRegisterTaskUsesEmptyInteractivePasswordVariant(t *testing.T) {
	f := &windowsFolder{service: service{name: "task", user: "test-user"}}
	args := f.registerArgs("task document", 2)
	if len(args) != 6 || args[0] != "task" || args[1] != "task document" || args[2] != 2 || args[3] != f.user || args[5] != 3 {
		t.Fatal("invalid interactive-token task registration arguments")
	}
	password, ok := args[4].(*ole.VARIANT)
	if !ok || password.VT != ole.VT_EMPTY {
		t.Fatal("interactive-token registration must pass an empty VARIANT")
	}
}

func TestSchedulerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f := &windowsFolder{ctx: ctx}
	if _, err := f.invoke(nil, ole.DISPATCH_METHOD, "Run"); !errors.Is(err, context.Canceled) {
		t.Fatal("dispatch after cancellation", err)
	}
	schedulerSlot <- struct{}{}
	defer func() { <-schedulerSlot }()
	wait, stop := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer stop()
	if _, err := runWindowsTask(wait, service{}, enable); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("scheduler queue did not respect deadline", err)
	}
}
