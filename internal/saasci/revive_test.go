package saasci

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReviveExitedSlot(t *testing.T) {
	m := sandbox(t, nil)
	f := m.fleet
	var starts int
	f.start = func(ctx context.Context, in request, dir string, emit func(string)) (*listener, error) {
		starts++
		return fakeStart(ctx, in, dir, emit)
	}
	occupied := false
	f.running = func(context.Context, string, bool) (bool, error) { return occupied, nil }
	in := sample("github")
	in.Mode, in.Concurrency = "host", 2
	manage(t, m, "install", in, "")
	i := f.items[in.ID]
	first, second := i.processes[0], i.processes[1]
	second.Write([]byte("Running job: build\n"))
	first.cancel()

	now := time.Now()
	after := func(d time.Duration) int {
		now = now.Add(d)
		m.revive(now)
		return starts - 2
	}
	if after(0) != 0 || after(reviveFirst-time.Second) != 0 {
		t.Fatal("restarted without waiting")
	}
	occupied = true // a Worker outlived its listener
	if after(time.Second) != 0 {
		t.Fatal("second owner of a slot")
	}
	occupied = false
	if after(2*reviveFirst) != 1 || i.processes[0] == first || i.processes[1] != second || second.state() != "busy" {
		t.Fatal("only the exited slot is restarted")
	}
	i.processes[0].cancel()
	if after(2*reviveFirst) != 1 || after(2*reviveFirst) != 2 {
		t.Fatal("the wait must grow")
	}
	if after(reviveMax+reviveStable) != 2 || i.revival.delay != 0 {
		t.Fatal("a stable runner starts over")
	}
}

func TestReviveLeavesStoppedRunners(t *testing.T) {
	m := sandbox(t, nil)
	f := m.fleet
	in := sample("github")
	manage(t, m, "install", in, "")
	i := f.items[in.ID]
	now := time.Now()
	for _, action := range []string{"pause", "drain"} {
		manage(t, m, action, map[string]string{"id": in.ID}, "")
		m.revive(now)
		m.revive(now.Add(reviveMax))
		if i.state() != "paused" {
			t.Fatal("revived", action)
		}
		manage(t, m, "resume", map[string]string{"id": in.ID}, "")
	}
	if err := m.PrepareRestart(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.revive(now)
	m.revive(now.Add(reviveMax))
	if !exitedListener(i.processes[0]) {
		t.Fatal("revived during a planned restart")
	}
}

func TestReviveAdoptedAfterOriginalServiceStops(t *testing.T) {
	a := newAdoptionLab(t)
	f := a.m.fleet
	manage(t, a.m, "takeover", a.in, "")
	i := f.items[a.in.ID]
	exited := a.p
	exited.cancel()
	held := true
	f.holds = func(context.Context, external) bool { return held }
	now := time.Now()
	m := a.m
	m.revive(now)
	now = now.Add(reviveFirst)
	m.revive(now)
	if a.p != exited {
		t.Fatal("started beside the original service")
	}
	// The service is unloaded but its listener is still on the way out.
	held = false
	a.old.Store(true)
	now = now.Add(reviveMax)
	m.revive(now)
	if a.p != exited {
		t.Fatal("started beside a running listener")
	}
	a.old.Store(false)
	now = now.Add(reviveMax)
	m.revive(now)
	if a.p == exited || i.state() != "online" {
		t.Fatal("not restarted")
	}
}

func TestIsolatedSlotKeepsOneContainerName(t *testing.T) {
	t.Setenv("XMESH_SAAS_CI_GITHUB_IMAGE", "ci@sha256:"+strings.Repeat("b", 64))
	in := sample("github")
	name := func(dir string) string {
		cmd, _, err := command(t.Context(), in, dir, daemon(in))
		if err != nil {
			t.Fatal(err)
		}
		return cmd.Args[slices.Index(cmd.Args, "--name")+1]
	}
	first, other := t.TempDir(), t.TempDir()
	if name(first) != name(first) || name(first) == name(other) {
		t.Fatal("a replacement must collide with a surviving container of its own slot only")
	}
}
