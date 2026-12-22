package saasmigrate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/tzf1003/xmesh/internal/filelock"
)

func TestSwitchRootPolicyBoundaries(t *testing.T) {
	f := setup(t)
	classicConfig(t, f)
	drive := filepath.VolumeName(f.home) + string(filepath.Separator)
	input := read(t, filepath.Join(f.classic, configFile))
	put(t, f.classic, configFile, bytes.ReplaceAll(input, encode(t, f.work), encode(t, drive)))
	share := filepath.Join(f.home, "XMesh Share")
	p, err := PlanSwitch(f.classic, f.dst, origin)
	if err != nil || !p.RootToShare || p.Workspace != share {
		t.Fatal("root preview", err)
	}
	if _, err := os.Lstat(share); !os.IsNotExist(err) {
		t.Fatal("preview created workspace")
	}
	for _, rule := range []string{"~", "~/XMesh Share", "~/XMesh Share/private"} {
		put(t, f.classic, denyFile, []byte("- '"+rule+"'\n"))
		if err := p.Recheck(); !errors.Is(err, errWorkspace) {
			t.Fatal("deny rule ignored", rule, err)
		}
	}
	put(t, f.classic, denyFile, []byte("- '~/.ssh'\n"))
	if err := p.Recheck(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(share, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Recheck(); !errors.Is(err, errWorkspace) {
		t.Fatal("accepted non-directory", err)
	}
	if err := os.Remove(share); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.work, share); err == nil {
		if err := p.Recheck(); !errors.Is(err, errWorkspace) {
			t.Fatal("share redirected", err)
		}
	}
}

func TestSwitchPreviewAndRepeatedActivation(t *testing.T) {
	f := setup(t)
	classicConfig(t, f)
	bound(t, f.classic)
	// Windows enforces byte-range locks on reads, even for the owner.
	// Compare the entire tree on either side of the locked preview.
	put(t, f.classic, "device-runtime.lock", nil)
	before := contents(t, f.classic)
	lock, err := filelock.Acquire(t.Context(), filepath.Join(f.classic, "device-runtime.lock"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := PlanSwitch(f.classic, f.dst, origin)
	if closeErr := lock.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || p.Workspace != f.work || !p.Bound || p.Reuse || p.Node != "demo" || !p.Gateway {
		t.Fatal(p, err)
	}
	if _, err := os.Lstat(f.dst); !os.IsNotExist(err) || !reflect.DeepEqual(before, contents(t, f.classic)) {
		t.Fatal("preview changed local files")
	}
	for i := 0; i < 2; i++ {
		release, err := p.Activate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if unexpected, err := LockSource(t.Context(), f.dst); err == nil {
			unexpected()
			t.Fatal("source released before handoff")
		}
		release()
		p, err = PlanSwitch(f.classic, f.dst, origin)
		if err != nil || !p.Reuse {
			t.Fatal("resume", err)
		}
	}
	if !reflect.DeepEqual(before, contents(t, f.classic)) {
		t.Fatal("source changed during switch")
	}
	put(t, f.classic, denyFile, []byte("- '~/.aws'\n"))
	if _, err := PlanSwitch(f.classic, f.dst, origin); !errors.Is(err, errChanged) {
		t.Fatal("changed policy accepted", err)
	}
}

func TestSwitchRefusesOtherPlatformAndChangedInputs(t *testing.T) {
	f := setup(t)
	classicConfig(t, f)
	p, err := PlanSwitch(f.classic, f.dst, origin)
	if err != nil || p.Bound {
		t.Fatal(err)
	}
	// A new binding arrives between preview and the user's confirmation.
	bound(t, f.classic)
	if _, err := p.Activate(t.Context()); !errors.Is(err, errChanged) {
		t.Fatal("unexpected binding", err)
	}
	if _, err := os.Lstat(f.dst); !os.IsNotExist(err) {
		t.Fatal("published unconfirmed source")
	}
	other := "https://other.example.test"
	if _, err := PlanSwitch(f.classic, filepath.Join(filepath.Dir(f.dst), connectKey(other)), other); !errors.Is(err, errServer) {
		t.Fatal("unexpected origin", err)
	}
	mkdir(t, f.dst)
	if _, err := PlanSwitch(f.classic, f.dst, origin); !errors.Is(err, errDestination) {
		t.Fatal("independent destination selected", err)
	}
}
