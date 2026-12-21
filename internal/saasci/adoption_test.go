package saasci

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A registration shared by a service and an adopter. The provider reads
// the current owner. A listener's done event is independent of its logs.
type adoptionLab struct {
	m                 *Manager
	in                request
	dir               string
	old, worker       atomic.Bool
	remoteBusy        bool
	onOnline          func()
	stops, restores   atomic.Int32
	probes            int
	p                 *listener
	onStop, onDisable func() error
}

func newAdoptionLab(t *testing.T) *adoptionLab {
	t.Helper()
	a := &adoptionLab{}
	a.old.Store(true)
	a.m = sandbox(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.URL.Path != "/repos/team/build/actions/runners/51" {
			t.Error("unexpected provider mutation")
			w.WriteHeader(400)
			return
		}
		state := "offline"
		if a.old.Load() || a.p != nil {
			state = "online"
		}
		if a.p != nil && a.onOnline != nil {
			a.onOnline()
		}
		fmt.Fprintf(w, `{"id":51,"name":"handoff","status":%q,"busy":%t}`, state, (a.remoteBusy || a.worker.Load()) && a.p != nil)
	})
	f := a.m.fleet
	a.dir = f.roots[0]
	for file, data := range map[string]string{".service": "fixture", ".runner": `{"agentId":51,"agentName":"handoff","gitHubUrl":"https://github.com/team/build","workFolder":"_work"}`} {
		if err := os.WriteFile(filepath.Join(a.dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e := manage(t, a.m, "discover", struct{}{}, "").External
	if len(e) != 1 {
		t.Fatal("discovery")
	}
	a.in = request{ID: e[0].ID, Source: sample("github").Source, Mode: "host"}
	f.running = func(_ context.Context, _ string, workers bool) (bool, error) {
		if workers && a.old.Load() {
			a.probes++
		}
		if a.worker.Load() {
			return true, nil
		}
		if workers {
			return false, nil
		}
		if a.p != nil {
			select {
			case <-a.p.done:
			default:
				return true, nil
			}
		}
		return a.old.Load(), nil
	}
	f.service = func(context.Context, external, string) (handoff, error) {
		return handoff{stop: func(context.Context) error {
			a.stops.Add(1)
			if a.onStop != nil {
				return a.onStop()
			}
			a.old.Store(false)
			return nil
		}, disable: func(context.Context) error {
			if a.onDisable != nil {
				return a.onDisable()
			}
			return nil
		}, restore: func() error {
			if a.p != nil {
				select {
				case <-a.p.done:
				default:
					t.Error("restored before exit")
				}
			}
			if a.old.Swap(true) || a.worker.Load() {
				t.Error("duplicate owner")
			}
			a.restores.Add(1)
			return nil
		}}, nil
	}
	f.start = func(ctx context.Context, in request, dir string, emit func(string)) (*listener, error) {
		if a.old.Load() || a.worker.Load() {
			t.Fatal("slot still in use")
		}
		p, err := fakeStart(ctx, in, dir, emit)
		a.p = p
		return p, err
	}
	return a
}

func TestAdoptionProgressAndFence(t *testing.T) {
	a := newAdoptionLab(t)
	f := a.m.fleet
	f.gate <- struct{}{}
	err := f.waitForProvider(a.in.ID, func() error {
		if !a.m.Busy() || a.m.PrepareRestart(t.Context()) != ErrBusy {
			t.Fatal("restart allowed during handoff")
		}
		view := manage(t, a.m, "list", struct{}{}, "")
		if len(view.External) != 1 || view.External[0].TakeoverState != "transferring" || len(view.Runners) > 0 {
			t.Fatal("provisional owner reported as committed")
		}
		manage(t, a.m, "takeover", a.in, "ci_busy")
		manage(t, a.m, "remove", map[string]string{"id": a.in.ID}, "ci_busy")
		return ErrBusy
	})
	<-f.gate
	if err != ErrBusy || a.m.Busy() || a.stops.Load() != 0 {
		t.Fatal("provisional ownership leaked")
	}
}

func TestAdoptionRestartChecksLateWorker(t *testing.T) {
	a := newAdoptionLab(t)
	manage(t, a.m, "takeover", a.in, "")
	a.worker.Store(true)
	if a.m.PrepareRestart(t.Context()) != ErrBusy {
		t.Fatal("late worker was missed")
	}
	select {
	case <-a.p.done:
		t.Fatal("busy listener was stopped")
	default:
	}
	a.worker.Store(false)
}

func TestAdoptionStopErrorReconcilesOwner(t *testing.T) {
	for _, exited := range []bool{false, true} {
		t.Run(fmt.Sprintf("exited-%t", exited), func(t *testing.T) {
			a := newAdoptionLab(t)
			a.onStop = func() error { a.old.Store(!exited); return ErrUnavailable }
			manage(t, a.m, "takeover", a.in, "ci_unavailable")
			if !a.old.Load() || (a.restores.Load() == 1) != exited || a.p != nil || len(a.m.fleet.items) != 0 {
				t.Fatal("wrong owner after ambiguous stop")
			}
		})
	}
}

func TestAdoptionDelayedDeparture(t *testing.T) {
	a := newAdoptionLab(t)
	f := a.m.fleet
	service := f.service
	f.service = func(c context.Context, e external, dir string) (handoff, error) {
		h, err := service(c, e, dir)
		h.state = "standalone"
		h.pending = a.old.Load
		return h, err
	}
	a.onStop = func() error { return errHandoffTimeout }
	manage(t, a.m, "takeover", a.in, "ci_handoff_timeout")
	if !a.m.Busy() || a.m.PrepareRestart(t.Context()) != ErrBusy || a.restores.Load() != 0 || a.p != nil {
		t.Fatal("pending departure must hold the slot and block restart")
	}
	manage(t, a.m, "takeover", a.in, "ci_busy")
	a.worker.Store(true)
	a.old.Store(false)
	time.Sleep(350 * time.Millisecond)
	if a.restores.Load() != 0 || !a.m.Busy() {
		t.Fatal("restored over a late worker")
	}
	a.worker.Store(false)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && len(manage(t, a.m, "status", struct{}{}, "").Runners) > 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if !a.old.Load() || a.stops.Load() != 1 || a.restores.Load() != 1 || a.p != nil || a.m.Busy() {
		t.Fatal("old listener was not restored exactly once")
	}
}

func TestAdoptionInterruptedWorkerOnly(t *testing.T) {
	a := newAdoptionLab(t)
	f := a.m.fleet
	service := f.service
	f.service = func(c context.Context, e external, dir string) (handoff, error) {
		h, err := service(c, e, dir)
		h.state = "standalone"
		h.interrupted = func() bool { return true }
		h.pending = func() bool { return false }
		return h, err
	}
	a.onStop = func() error { a.old.Store(false); a.worker.Store(true); return ErrBusy }
	manage(t, a.m, "takeover", a.in, "ci_handoff_timeout")
	time.Sleep(300 * time.Millisecond)
	if !a.m.Busy() || a.restores.Load() != 0 {
		t.Fatal("lost lease during final worker")
	}
	a.worker.Store(false)
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && a.restores.Load() == 0; {
		time.Sleep(20 * time.Millisecond)
	}
	if len(manage(t, a.m, "status", struct{}{}, "").Runners) != 0 || a.restores.Load() != 1 || !a.old.Load() {
		t.Fatal("missing compensation")
	}
}

func TestAdoptionIgnoredInterrupt(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprint(same), func(t *testing.T) {
			a := newAdoptionLab(t)
			f := a.m.fleet
			service := f.service
			f.service = func(c context.Context, e external, dir string) (handoff, error) {
				h, err := service(c, e, dir)
				h.state = "standalone"
				h.pending = func() bool { return true }
				h.sameOwner = func(context.Context) bool { return same }
				h.grace = time.Millisecond
				return h, err
			}
			a.onStop = func() error { return errHandoffTimeout }
			manage(t, a.m, "takeover", a.in, "ci_handoff_timeout")
			for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && a.m.Busy(); {
				time.Sleep(20 * time.Millisecond)
			}
			runners := manage(t, a.m, "status", struct{}{}, "").Runners
			if a.m.Busy() || a.stops.Load() != 1 || a.restores.Load() != 0 || a.p != nil || !a.old.Load() {
				t.Fatal("unresolved handoff or duplicate owner")
			}
			if same && len(runners) != 0 || !same && (len(runners) != 1 || runners[0].Status != "failed") {
				t.Fatal("wrong reservation")
			}
		})
	}
}

func TestAdoptionUnloadedRollback(t *testing.T) {
	a := newAdoptionLab(t)
	a.old.Store(false)
	var disabled bool
	a.m.fleet.service = func(context.Context, external, string) (handoff, error) {
		return handoff{state: "stopped", disable: func(context.Context) error {
			disabled = true
			return ErrUnavailable
		}, restore: func() error {
			disabled = false
			a.restores.Add(1)
			return nil
		}}, nil
	}
	manage(t, a.m, "takeover", a.in, "ci_unavailable")
	if disabled || a.restores.Load() != 1 || a.old.Load() || len(a.m.fleet.items) != 0 {
		t.Fatal("staged startup override was not restored")
	}
}

func TestAdoptionLateWorker(t *testing.T) {
	a := newAdoptionLab(t)
	f := a.m.fleet
	probe := f.running
	f.running = func(ctx context.Context, dir string, workers bool) (bool, error) {
		active, err := probe(ctx, dir, workers)
		if workers && a.probes == 1 {
			a.worker.Store(true)
		}
		return active, err
	}
	manage(t, a.m, "takeover", a.in, "ci_busy")
	if a.stops.Load() != 0 || !a.old.Load() || a.restores.Load() != 0 || a.p != nil {
		t.Fatal("interrupted worker")
	}
}

func TestAdoptionExitDuringDisable(t *testing.T) {
	a := newAdoptionLab(t)
	a.onDisable = func() error { a.p.cancel(); return nil }
	manage(t, a.m, "takeover", a.in, "ci_failed")
	if _, err := os.Stat(filepath.Join(a.m.dir, fleetFile)); !os.IsNotExist(err) || a.restores.Load() != 1 || len(a.m.fleet.items) != 0 {
		t.Fatal("published exited listener")
	}
}

func TestAdoptionRollbackDrains(t *testing.T) {
	for _, stage := range []string{"disable", "save", "worker-only", "provider-only"} {
		t.Run(stage, func(t *testing.T) {
			a := newAdoptionLab(t)
			f := a.m.fleet
			state := filepath.Join(a.m.dir, fleetFile)
			a.remoteBusy = stage == "provider-only"
			a.onDisable = func() error {
				a.worker.Store(!a.remoteBusy)
				if stage != "worker-only" && !a.remoteBusy {
					a.p.Write([]byte("Running job: build\n"))
				}
				if stage == "save" {
					if err := os.Mkdir(state, 0700); err != nil {
						t.Fatal(err)
					}
					return nil
				}
				return ErrUnavailable
			}
			code := "ci_unavailable"
			if stage == "save" {
				code = "ci_failed"
			}
			manage(t, a.m, "takeover", a.in, code)
			if stage == "save" {
				if err := os.Remove(state); err != nil {
					t.Fatal(err)
				}
			}
			view := manage(t, a.m, "list", struct{}{}, "")
			if len(view.Runners) != 1 || view.Runners[0].Status != "draining" || len(view.External) != 0 || !a.m.Busy() || a.m.PrepareRestart(t.Context()) != ErrBusy || a.restores.Load() != 0 {
				t.Fatal("lost draining owner")
			}
			select {
			case <-a.p.done:
				t.Fatal("interrupted job")
			default:
			}
			manage(t, a.m, "unbind", map[string]string{"id": a.in.ID}, "ci_busy")
			manage(t, a.m, "takeover", a.in, "ci_busy")
			if err := f.save(); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(state); err != nil || string(data) != `{"items":[]}` {
				t.Fatal("published provisional owner")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
			defer cancel()
			ext, _ := f.find(a.in.ID)
			if f.claim(ctx, &instance{record: f.items[a.in.ID].record}, ext) == nil {
				t.Fatal("lease not retained")
			}
			if stage == "worker-only" || a.remoteBusy {
				a.p.Write([]byte("Running job: build\n"))
			}
			a.worker.Store(false)
			a.p.Write([]byte("Job build completed with result: Succeeded\n"))
			deadline := time.Now().Add(3 * time.Second)
			for {
				view = manage(t, a.m, "list", struct{}{}, "")
				if len(view.External) == 1 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("restore timeout")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if a.restores.Load() != 1 || !a.old.Load() || a.m.Busy() || len(view.Jobs) != 1 || view.Jobs[0].Status != "succeeded" || view.Jobs[0].RunnerID != a.in.ID {
				t.Fatal("wrong terminal state")
			}
		})
	}
}

func TestAdoptionCompletionDuringLookup(t *testing.T) {
	a := newAdoptionLab(t)
	a.remoteBusy = true
	a.onOnline = func() {
		a.p.Write([]byte("Running job: build\nJob build completed with result: Succeeded\n"))
	}
	a.onDisable = func() error { return ErrUnavailable }
	manage(t, a.m, "takeover", a.in, "ci_unavailable")
	out := manage(t, a.m, "list", struct{}{}, "")
	if len(out.External) != 1 || a.restores.Load() != 1 || len(out.Jobs) != 1 || out.Jobs[0].Status != "succeeded" {
		t.Fatal("stale assignment kept a finished job busy")
	}
}

func TestAdoptionRecoveryRetry(t *testing.T) {
	a := newAdoptionLab(t)
	f := a.m.fleet
	service := f.service
	f.service = func(ctx context.Context, ext external, dir string) (handoff, error) {
		old, err := service(ctx, ext, dir)
		restore := old.restore
		attempts := 0
		old.restore = func() error {
			attempts++
			if attempts == 1 {
				return ErrUnavailable
			}
			return restore()
		}
		return old, err
	}
	a.onDisable = func() error { return ErrUnavailable }
	manage(t, a.m, "takeover", a.in, "ci_failed")
	out := manage(t, a.m, "list", struct{}{}, "")
	if len(out.Runners) != 1 || out.Runners[0].Status != "failed" || len(out.External) != 0 || f.items[a.in.ID].lease == nil {
		t.Fatal("failed restore lost the reservation")
	}
	manage(t, a.m, "takeover", a.in, "ci_busy")
	manage(t, a.m, "resume", map[string]string{"id": a.in.ID}, "ci_busy")
	manage(t, a.m, "repair", map[string]string{"id": a.in.ID}, "")
	if !a.old.Load() || a.restores.Load() != 1 || len(f.items) != 0 {
		t.Fatal("repair did not restore the prior owner")
	}
}

func TestAdoptionCloseDuringRollback(t *testing.T) {
	a := newAdoptionLab(t)
	a.onDisable = func() error {
		a.p.Write([]byte("Running job: build\n"))
		return ErrUnavailable
	}
	manage(t, a.m, "takeover", a.in, "ci_unavailable")
	i := a.m.fleet.items[a.in.ID]
	if i == nil || i.lease == nil {
		t.Fatal("expected pending rollback")
	}
	if err := a.m.Close(); err != nil {
		t.Fatal(err)
	}
	if !a.old.Load() || a.restores.Load() != 1 || i.lease != nil || len(a.m.fleet.items) != 0 {
		t.Fatal("manager shutdown left pending handoff")
	}
}

func TestAdoptionPublishChecksAfterSync(t *testing.T) {
	dir := t.TempDir()
	if err := saveJSON(dir, fleetFile, []int{1}); err != nil {
		t.Fatal(err)
	}
	checked := false
	if err := saveJSONIf(dir, fleetFile, []int{2}, func() bool {
		checked = true
		tmp, err := filepath.Glob(filepath.Join(dir, ".bindings-*"))
		if err != nil || len(tmp) != 1 {
			t.Fatal("missing staged write")
		}
		data, err := os.ReadFile(tmp[0])
		if err != nil || string(data) != "[2]" {
			t.Fatal("staged state missing")
		}
		return false
	}); err == nil || !checked {
		t.Fatal("missing commit check")
	}
	data, err := os.ReadFile(filepath.Join(dir, fleetFile))
	if err != nil || string(data) != "[1]" {
		t.Fatal("rejected write replaced the current state")
	}
}

func TestAdoptionRepeatedAfterExit(t *testing.T) {
	a := newAdoptionLab(t)
	manage(t, a.m, "takeover", a.in, "")
	a.p.mu.Lock()
	a.p.status = "failed"
	a.p.mu.Unlock()
	a.p.cancel()
	manage(t, a.m, "takeover", a.in, "ci_failed")
}

func TestAdoptionWorkerBeforeLog(t *testing.T) {
	a := newAdoptionLab(t)
	manage(t, a.m, "takeover", a.in, "")
	a.worker.Store(true)
	for _, action := range []string{"drain", "pause", "restart", "repair", "unbind", "remove"} {
		manage(t, a.m, action, map[string]string{"id": a.in.ID}, "ci_busy")
	}
	select {
	case <-a.p.done:
		t.Fatal("stopped an active Worker before listener output arrived")
	default:
	}
	a.worker.Store(false)
	manage(t, a.m, "unbind", map[string]string{"id": a.in.ID}, "")
}

func TestAdoptionUncertainStopKeepsLease(t *testing.T) {
	a := newAdoptionLab(t)
	f := a.m.fleet
	probe := f.running
	f.running = func(ctx context.Context, dir string, workers bool) (bool, error) {
		if !a.old.Load() {
			return false, ErrUnavailable
		}
		return probe(ctx, dir, workers)
	}
	a.onStop = func() error { a.old.Store(false); return ErrUnavailable }
	manage(t, a.m, "takeover", a.in, "ci_failed")
	i := f.items[a.in.ID]
	if a.restores.Load() != 0 || i == nil || i.lease == nil || i.state() != "failed" {
		t.Fatal("unverified stop did not retain a recoverable reservation")
	}
	f.running = probe
	manage(t, a.m, "repair", map[string]string{"id": a.in.ID}, "")
	if !a.old.Load() || a.restores.Load() != 1 || i.lease != nil {
		t.Fatal("wrong owner after retry")
	}
}

func TestAdoptionWaitsForSurvivingWorker(t *testing.T) {
	a := newAdoptionLab(t)
	a.onDisable = func() error {
		a.worker.Store(true)
		a.p.Write([]byte("Running job: build\n"))
		return ErrUnavailable
	}
	manage(t, a.m, "takeover", a.in, "ci_unavailable")
	a.p.Write([]byte("Job build completed with result: Succeeded\n"))
	<-a.p.done
	view := manage(t, a.m, "list", struct{}{}, "")
	if len(view.Runners) != 1 || view.Runners[0].Status != "draining" || a.restores.Load() != 0 {
		t.Fatal("released slot with active worker")
	}
	a.worker.Store(false)
	deadline := time.Now().Add(3 * time.Second)
	for len(manage(t, a.m, "list", struct{}{}, "").External) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("late worker prevented recovery")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.restores.Load() != 1 || !a.old.Load() {
		t.Fatal("recovery should run once")
	}
}
