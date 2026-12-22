package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
)

func installFixture(t *testing.T, bound bool) *switchTest {
	t.Helper()
	f := newSwitchTest(t, "https://example.invalid")
	f.old.Executable = filepath.Join(f.old.Source, "bin", "xmesh")
	if bound {
		f.bindLocal(t)
	}
	f.ops.installOps = installOps{
		check: func(_ context.Context, dir string) error {
			if dir != "verified" {
				t.Fatal("unverified release")
			}
			f.actions = append(f.actions, "signature")
			return nil
		},
		install: func(context.Context, string) (string, error) {
			f.actions = append(f.actions, "publish")
			return filepath.Join(filepath.Dir(f.state), "bin", "xmesh-saas"), nil
		},
		launch: func(ctx context.Context, o options, _ io.Reader, _ io.Writer) error {
			if !o.readOnly || o.route.Kind != "relay" || !o.background || !filepath.IsAbs(o.installed) {
				t.Fatal("clean installation flags")
			}
			l, e := acquireSwitchLock(ctx, f.state+".switch.lock", 0)
			if e != nil {
				t.Fatal("installer still owns the service lock", e)
			}
			l.Close()
			f.actions = append(f.actions, "launch")
			return nil
		},
		planRemoval: func(c saasdaemon.Classic, _ context.Context) (saasdaemon.Removal, error) {
			f.actions = append(f.actions, "preview")
			return saasdaemon.Removal{Programs: []saasdaemon.ClassicProgram{{Path: c.Executable}}}, nil
		},
		startInstalled: func(ctx context.Context, s, state, exe string) error {
			if exe != filepath.Join(filepath.Dir(f.state), "bin", "xmesh-saas") {
				t.Fatal("temporary executable scheduled")
			}
			return f.ops.start(ctx, s, state)
		},
		backup: func(r *saasdaemon.Removal, _ context.Context, _ saasdaemon.Classic, _ string) error {
			f.actions = append(f.actions, "backup")
			r.Definition = strings.Repeat("b", 64)
			return nil
		},
		uninstall: func(r saasdaemon.Removal, _ context.Context, c saasdaemon.Classic, state string) error {
			record, err := readSwitch(state, f.server)
			if err != nil || record.Phase != retiring || record.Removal == nil || record.Removal.Definition != r.Definition || record.Old != c {
				t.Fatal("missing durable recovery record", err)
			}
			f.actions = append(f.actions, "uninstall")
			return nil
		},
		verifyBackup: func(r saasdaemon.Removal, _ context.Context, c saasdaemon.Classic, _ string) error {
			if r.Definition == "" || c != f.old {
				return errSwitchRecord
			}
			return nil
		},
		reinstall: func(saasdaemon.Removal, context.Context, saasdaemon.Classic, string) error {
			f.actions = append(f.actions, "reinstall")
			return nil
		},
	}
	return f
}

func (f *switchTest) install(ctx context.Context, input string, args ...string) (string, error) {
	return f.run(ctx, input, append([]string{"install", "--offline", "verified"}, args...)...)
}

func TestInstallTakeoverConsentBeforeChanges(t *testing.T) {
	for _, bound := range []bool{true, false} {
		f := installFixture(t, bound)
		for _, input := range []string{"n\n", "\n", "", "y", "ok\n"} {
			f.actions = nil
			out, err := f.install(t.Context(), input)
			if !errors.Is(err, errCanceledInstall) || !strings.Contains(out, takeoverPrompt) || !strings.Contains(out, f.old.Executable) ||
				!slices.Equal(f.actions, []string{"signature", "preview"}) || f.oldLock == nil {
				t.Fatal("consent", bound, input, err, f.actions)
			}
			if _, err := os.Stat(f.state + ".switch.json"); !os.IsNotExist(err) {
				t.Fatal("decline wrote recovery state")
			}
		}
		if !bound {
			expired := errors.New("pairing expired")
			f.ops.pair = func(context.Context, string, io.Writer) (hostwire.Link, string, error) {
				return hostwire.Link{}, "", expired
			}
			if _, err := f.install(t.Context(), "y\n"); !errors.Is(err, expired) || slices.Contains(f.actions, "publish") {
				t.Fatal("expired pairing", err)
			}
			f.ops.pair = func(context.Context, string, io.Writer) (hostwire.Link, string, error) {
				return hostwire.Link{Server: f.server}, "test@example.invalid", nil
			}
			if _, err := f.install(t.Context(), "y\nn\n"); !errors.Is(err, errCanceledInstall) || slices.Contains(f.actions, "publish") {
				t.Fatal("grant declined", err)
			}
		}
	}
}

func TestInstallRootToShare(t *testing.T) {
	f := installFixture(t, true)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.VolumeName(home) + string(filepath.Separator)
	path := filepath.Join(f.old.Source, "xmesh.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	updated := bytes.ReplaceAll(raw, []byte(fmt.Sprintf("%q", f.work)), []byte(fmt.Sprintf("%q", root)))
	if err := os.WriteFile(path, updated, 0600); err != nil {
		t.Fatal(err)
	}
	share := filepath.Join(home, "XMesh Share")
	out, err := f.install(t.Context(), "n\n")
	if !errors.Is(err, errCanceledInstall) || !strings.Contains(out, share) || !strings.Contains(out, "磁盘根目录") {
		t.Fatal("missing consent for narrower grant", out, err)
	}
	if _, err := os.Lstat(share); !os.IsNotExist(err) || f.oldLock == nil {
		t.Fatal("changed state on cancellation")
	}
	out, err = f.install(t.Context(), "y\n")
	if err != nil || !strings.Contains(out, "SaaS 管理连接在线") || !strings.Contains(out, "控制台终端已关闭") {
		t.Fatal("root switch", out, err)
	}
	c, err := readConsent(f.state, f.server)
	if err != nil || c.Workspace != share || c.DeviceFiles || c.Terminal {
		t.Fatal("wrong share consent", err)
	}
	if _, err := f.run(t.Context(), "y\n", "rollback"); err != nil {
		t.Fatal("rollback", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, updated) {
		t.Fatal("changed classic directory policy", err)
	}
}

func TestInstallTakeoverAndRollback(t *testing.T) {
	f := installFixture(t, true)
	ctx := t.Context()
	out, err := f.install(ctx, "y\n", "--readonly", "--route", "relay")
	expected := []string{"signature", "preview", "publish", "suspend", "start", "ready", "backup", "ready", "uninstall", "ready"}
	if err != nil || !slices.Equal(f.actions, expected) || !strings.Contains(out, "SaaS 管理连接在线") || strings.Count(out, "[y/N]") != 1 {
		t.Fatal(out, err, f.actions)
	}
	f.actions = nil
	if _, err := f.install(ctx, ""); err != nil || !slices.Equal(f.actions, []string{"signature", "ready", "publish"}) {
		t.Fatal("repeat", err, f.actions)
	}
	f.actions = nil
	if _, err := f.run(ctx, "", "rollback", "--dry-run"); err != nil || len(f.actions) != 0 {
		t.Fatal("preview", err)
	}
	if _, err := f.run(ctx, "y\n", "rollback"); err != nil || !slices.Equal(f.actions, []string{"stop", "reinstall", "restore"}) || f.oldLock == nil {
		t.Fatal("rollback", err, f.actions)
	}
	f.actions = nil
	if _, err := f.install(ctx, "yes\n"); err != nil || !slices.Equal(f.actions, expected) {
		t.Fatal("retry", err, f.actions)
	}
}

func TestInstallTakeoverFailureRecovery(t *testing.T) {
	for _, step := range []string{"signature", "publish", "ready", "backup", "uninstall", "interrupted", "conflict"} {
		t.Run(step, func(t *testing.T) {
			f := installFixture(t, true)
			failure := errors.New("injected " + step)
			switch step {
			case "signature":
				f.ops.check = func(context.Context, string) error { return failure }
			case "publish":
				f.ops.install = func(context.Context, string) (string, error) { return "", failure }
			case "ready":
				f.ops.ready = func(context.Context, string, string) error { return failure }
			case "backup":
				f.ops.backup = func(*saasdaemon.Removal, context.Context, saasdaemon.Classic, string) error { return failure }
			default:
				f.ops.uninstall = func(saasdaemon.Removal, context.Context, saasdaemon.Classic, string) error { return failure }
			}
			restore := f.ops.reinstall
			validated := f.ops.verifyBackup
			if step == "interrupted" {
				f.ops.reinstall = func(saasdaemon.Removal, context.Context, saasdaemon.Classic, string) error { return failure }
			}
			if step == "conflict" {
				f.ops.verifyBackup = func(saasdaemon.Removal, context.Context, saasdaemon.Classic, string) error { return failure }
			}
			if _, err := f.install(t.Context(), "y\n"); !errors.Is(err, failure) {
				t.Fatal(err)
			}
			if step == "interrupted" || step == "conflict" {
				if f.oldLock != nil || step == "conflict" && slices.Contains(f.actions, "stop") {
					t.Fatal("conflict ignored", f.actions)
				}
				f.ops.reinstall, f.ops.verifyBackup = restore, validated
				if _, err := f.install(t.Context(), "y\n"); err == nil || !strings.Contains(err.Error(), "rollback") {
					t.Fatal("interruption lost", err)
				}
				if _, err := f.run(t.Context(), "y\n", "rollback"); err != nil {
					t.Fatal(err)
				}
			}
			if f.oldLock == nil {
				t.Fatal("missing classic process", f.actions)
			}
			if step == "signature" || step == "publish" {
				if slices.Contains(f.actions, "suspend") {
					t.Fatal("premature outage", f.actions)
				}
			} else if !slices.Contains(f.actions, "restore") {
				t.Fatal("missing restore", f.actions)
			}
		})
	}
}

func TestInstallDiscovery(t *testing.T) {
	f := installFixture(t, false)
	f.ops.find = saasdaemon.FindClassic
	if _, err := f.install(t.Context(), "", "--source", f.old.Source); err == nil || slices.Contains(f.actions, "publish") {
		t.Fatal("explicit source silently ignored", err)
	}
	f.actions = nil
	if _, err := f.install(t.Context(), "", "--background", "--readonly", "--route", "relay"); err != nil || !slices.Equal(f.actions, []string{"signature", "publish", "launch"}) {
		t.Fatal("new install", err, f.actions)
	}
	f.actions = nil
	ambiguous := errors.New("multiple nodes")
	f.ops.find = func(context.Context, string) (saasdaemon.Classic, error) { return saasdaemon.Classic{}, ambiguous }
	if _, err := f.install(t.Context(), "y\n"); !errors.Is(err, ambiguous) || slices.Contains(f.actions, "publish") {
		t.Fatal("ambiguous service", err)
	}
}

func TestInstallAfterLegacySwitch(t *testing.T) {
	f := installFixture(t, true)
	if _, err := f.run(t.Context(), "y\n", "switch"); err != nil {
		t.Fatal(err)
	}
	r, err := readSwitch(f.state, f.server)
	if err != nil {
		t.Fatal(err)
	}
	r.Old.Executable = ""
	if err := r.save(f.state, active); err != nil {
		t.Fatal(err)
	}
	f.ops.validate = func(saasdaemon.Classic, context.Context) error { return nil }
	f.ops.find = func(context.Context, string) (saasdaemon.Classic, error) {
		c := f.old
		c.Running, c.Loaded, c.Enabled = false, false, false
		return c, nil
	}
	f.actions = nil
	if _, err := f.install(t.Context(), "n\n"); !errors.Is(err, errCanceledInstall) || slices.Contains(f.actions, "publish") {
		t.Fatal(err)
	}
	f.actions = nil
	if _, err := f.install(t.Context(), "y\n"); err != nil || !slices.Contains(f.actions, "uninstall") || slices.Contains(f.actions, "suspend") {
		t.Fatal(err, f.actions)
	}
	if _, err := f.run(t.Context(), "y\n", "rollback"); err != nil || f.oldLock == nil {
		t.Fatal(err, f.actions)
	}
}
