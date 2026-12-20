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

func TestRegisterTaskKeepsXMLPrincipal(t *testing.T) {
	f := &windowsFolder{service: service{name: "task", user: "test-user"}}
	for _, flags := range []int{2, 4} {
		args := f.registerArgs("task document", flags)
		if len(args) != 6 || args[0] != f.name || args[1] != "task document" || args[2] != flags ||
			args[3] != nil || args[4] != nil || args[5] != 3 {
			t.Fatal("interactive registration must preserve the XML principal")
		}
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
