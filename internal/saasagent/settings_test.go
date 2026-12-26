package saasagent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/identity"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaslink"
	"github.com/tzf1003/xmesh/internal/saaspi"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func settingsFixture(t *testing.T) Options {
	t.Helper()
	dir := func() string {
		p, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	o := Options{State: dir(), Workspace: dir(), Name: "test-agent", STUN: "local.example:3478"}
	o.Binding.DeviceID = "device-a"
	o.Route.Kind = "private-direct"
	if err := os.MkdirAll(filepath.Join(o.Workspace, "project", "src"), 0700); err != nil {
		t.Fatal(err)
	}
	return o
}

func bootSettings(t *testing.T, o Options) *Service {
	t.Helper()
	s := &Service{opt: o, root: o.State, network: &saaslink.Network{}}
	c, err := s.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	s.log, err = audit.New(filepath.Join(o.State, "audit"), s.startupRetention(c))
	if err != nil {
		t.Fatal(err)
	}
	s.log.MetadataOnly()
	t.Cleanup(func() {
		if s.current != nil {
			s.current.Close()
		}
		s.log.Close()
	})
	if code := s.activate(c, false); code != "" {
		_, err = s.build(c)
		t.Fatalf("startup: %s %v", code, err)
	}
	return s
}

func TestSettingsApplyAndRollback(t *testing.T) {
	o := settingsFixture(t)
	s := bootSettings(t, o)
	original, first := s.settings, s.current
	c := saaswire.Config{Revision: 1, Directory: "project", DefaultCWD: "src", Access: "developer", RetentionDays: 7, DisabledTools: []string{"fs.download", "fs.grep"}, MaxFileSize: "5MiB", CallsPerHour: 25, MaxConcurrent: 2, MaxCallDuration: "5s", SignalTimeoutMS: 3500, DirectTimeoutMS: 1000, RelayTimeoutMS: 5000, StallTimeoutMS: 15000, MaxRTTMS: 350, MaxJitterMS: 100, MaxLossPct: 5, BackoffMS: 2500, MaxBackoffMS: 5000}
	cfg, err := s.build(c)
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Agent
	if a.DefaultCWD != filepath.Join(o.Workspace, "project", "src") || !slices.Equal(a.CWDPolicy.Allow, []string{filepath.Join(o.Workspace, "project")}) || !slices.Equal(a.CWDPolicy.Deny, []string{o.State}) {
		t.Fatal(a.CWDPolicy, a.DefaultCWD)
	}
	grant := a.Authz["tag:ingress"]
	if !slices.Equal(grant.Tools, append(c.Tools(), "exec.run", "exec.output")) || slices.Contains(grant.Tools, "fs.download") || !slices.Contains(grant.Tools, "fs.write") || len(grant.Backends) != 0 || !slices.Equal(a.DisabledTools, c.DisabledTools) {
		t.Fatal(grant, a.DisabledTools)
	}
	h, n, d := a.Quota.Limits()
	size, err := a.FS.Limit()
	if h != 25 || n != 2 || d != 5*time.Second || size != 5<<20 || err != nil || retention(c) != 7*24*time.Hour {
		t.Fatal(h, n, d, size, err)
	}
	plan, code := s.planConfig(c)
	if code != "" || !plan.OK || plan.Mode != "runtime_reload" || plan.RestartRequired || plan.Revision != 2 || len(plan.Changed) != 18 || s.current != first {
		t.Fatal(plan, code)
	}
	if _, err := os.Stat(s.configPath()); !os.IsNotExist(err) {
		t.Fatal("plan wrote configuration")
	}
	got, code := s.applyConfig(c)
	if code != "" || !reflect.DeepEqual(got, plan) || s.current == first {
		t.Fatal(got, code)
	}
	if _, code := s.applyConfig(c); code != "revision_conflict" {
		t.Fatal(code)
	}
	c.Revision = 2
	if !reflect.DeepEqual(s.settings, c) {
		t.Fatal(s.settings)
	}
	c.DisabledTools[0] = "fs.list"
	if s.settings.DisabledTools[0] != "fs.download" {
		t.Fatal("mutable grant")
	}
	same := copyConfig(s.settings)
	slices.Reverse(same.DisabledTools)
	current := s.current
	if plan, code := s.applyConfig(same); code != "" || plan.Mode != "unchanged" || s.current != current || plan.Revision != 2 {
		t.Fatal(plan, code)
	}
	next := bootSettings(t, o)
	if !reflect.DeepEqual(next.settings, s.settings) {
		t.Fatal(next.settings)
	}
	if _, code := next.rollbackConfig(1); code != "revision_conflict" {
		t.Fatal(code)
	}
	plan, code = next.rollbackConfig(2)
	original.Revision = 3
	if code != "" || plan.Revision != 3 || !reflect.DeepEqual(next.settings, original) || !reflect.DeepEqual(bootSettings(t, o).settings, original) {
		t.Fatal(plan, code, next.settings)
	}
}

func TestCloudAccessStartsReadOnlyAndPersistsEachChoice(t *testing.T) {
	o := settingsFixture(t)
	s := bootSettings(t, o)
	if s.settings.Access != "readonly" || slices.Contains(s.settings.Tools(), "fs.write") {
		t.Fatal("expected read-only on first boot", s.settings)
	}
	for _, access := range []string{"developer", "readonly", "developer"} {
		next := s.settings
		next.Access = access
		plan, code := s.planConfig(next)
		if code != "" || plan.Mode != "runtime_reload" || plan.RestartRequired || !slices.Equal(plan.Changed, []string{"access"}) {
			t.Fatal(access, code, plan)
		}
		if _, code = s.applyConfig(next); code != "" {
			t.Fatal(code)
		}
		if s.settings.Access != access || slices.Contains(s.settings.Tools(), "fs.write") != (access == "developer") {
			t.Fatal("runtime mode", s.settings)
		}
		if s.statusSettings(false)["terminal_allowed"] != false {
			t.Fatal("workspace mode enabled PTY")
		}
		s = bootSettings(t, o)
		if s.settings.Access != access || s.settings.Revision != plan.Revision {
			t.Fatal("mode after restart", s.settings)
		}
	}
}

func TestInitializeReadOnlyMigratesExistingReceiptsOnce(t *testing.T) {
	for _, mode := range []string{"fresh", "already-readonly", "masked-developer", "staged-developer"} {
		t.Run(mode, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "platform")
			if err := privdir.Ensure(state); err != nil {
				t.Fatal(err)
			}
			tenant := "t-" + fmt.Sprintf("%032x", 18)
			o := settingsFixture(t)
			o.State = filepath.Join(state, tenant)
			o.Binding.TenantID = tenant
			if err := privdir.Ensure(o.State); err != nil {
				t.Fatal(err)
			}
			before := &Service{root: o.State, opt: o}
			c := saaswire.Config{Revision: 4, Directory: "project", DefaultCWD: "src", Access: "readonly", RetentionDays: 11, DisabledTools: []string{"fs.delete"}}
			if mode == "masked-developer" {
				c.Access = "developer"
			}
			if mode != "fresh" {
				if err := WritePrivate(before.configPath(), c); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "staged-developer" {
				before.settings = c
				staged := c
				staged.Access = "developer"
				staged.DisableUDP = true
				staged.Revision++
				if code := before.stageConfig(staged, fmt.Sprintf("%032x", 1)); code != "" {
					t.Fatal(code)
				}
			}
			for range 2 {
				if err := InitializeReadOnly(state, tenant); err != nil {
					t.Fatal(err)
				}
			}
			if !IsReadOnly(state, tenant) {
				t.Fatal("mode not persisted")
			}
			s := bootSettings(t, o)
			wantRev := uint64(4)
			if mode == "fresh" {
				wantRev = 1
			} else if mode != "already-readonly" {
				wantRev++
			}
			if s.settings.Access != "readonly" || s.settings.Revision != wantRev || s.pendingConfig() != nil || s.settings.DisableUDP {
				t.Fatal(s.settings)
			}
			if mode != "fresh" && (s.settings.Directory != "project" || s.settings.DefaultCWD != "src" || s.settings.RetentionDays != 11 || !slices.Equal(s.settings.DisabledTools, c.DisabledTools)) {
				t.Fatal("custom settings changed")
			}
			next := s.settings
			next.Access = "developer"
			if _, code := s.applyConfig(next); code != "" {
				t.Fatal(code)
			}
			if IsReadOnly(state, tenant) || bootSettings(t, o).settings.Access != "developer" {
				t.Fatal("cloud change lost on restart")
			}
		})
	}
}

func TestInitializeReadOnlyRejectsInvalidState(t *testing.T) {
	state := filepath.Join(t.TempDir(), "platform")
	if err := privdir.Ensure(state); err != nil {
		t.Fatal(err)
	}
	tenant := "t-" + fmt.Sprintf("%032x", 19)
	if InitializeReadOnly(state, "../invalid") == nil {
		t.Fatal("invalid tenant")
	}
	root := filepath.Join(state, tenant)
	if err := privdir.Ensure(root); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(root, "agent.json")
	if err := os.WriteFile(filename, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if InitializeReadOnly(state, tenant) == nil || IsReadOnly(state, tenant) {
		t.Fatal("invalid settings replaced")
	}
	if raw, err := os.ReadFile(filename); err != nil || string(raw) != "{" {
		t.Fatal("corrupt state changed")
	}
}

func TestSettingsLocalCeiling(t *testing.T) {
	o := settingsFixture(t)
	s := bootSettings(t, o)
	if s.settings.Access != "readonly" {
		t.Fatal(s.settings)
	}
	c := s.settings
	c.Access = "developer"
	if _, code := s.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	if err := os.WriteFile(filepath.Join(o.Workspace, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../outside", "missing", "file", "/", "c:/other", `a\b`, "$HOME", "%USERPROFILE%", "project/../project", "project\n"} {
		c = s.settings
		c.Directory = path
		if _, code := s.applyConfig(c); code != "invalid_config" {
			t.Fatal(path, code)
		}
		c = s.settings
		c.DefaultCWD = path
		if _, code := s.applyConfig(c); code != "invalid_config" {
			t.Fatal(path, code)
		}
	}
	c = s.settings
	c.DisabledTools = c.Tools()
	cfg, err := s.build(c)
	if err != nil || !slices.Equal(cfg.Agent.Authz["tag:ingress"].Tools, []string{"exec.run", "exec.output"}) {
		t.Fatal("disable all", err)
	}
	if err := os.Symlink(o.State, filepath.Join(o.Workspace, "project", "alias")); err != nil {
		t.Skip(err)
	}
	c = s.settings
	c.Directory = "project"
	c.DefaultCWD = "alias"
	if _, code := s.applyConfig(c); code != "invalid_config" {
		t.Fatal(code)
	}
	c.Directory = "project/alias"
	c.DefaultCWD = ""
	if _, code := s.applyConfig(c); code != "invalid_config" {
		t.Fatal(code)
	}
	s.opt.Workspace = o.State
	if _, err := s.build(s.settings); err == nil {
		t.Fatal("state directory exposed")
	}
}

func TestSettingsTrialRecovery(t *testing.T) {
	o := settingsFixture(t)
	s := bootSettings(t, o)
	c := s.settings
	c.RetentionDays = 12
	if _, code := s.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	old := s.settings
	c = old
	c.Directory = "project"
	c.Route = "relay"
	c.STUN = "off"
	c.ConnectorPort = 22345
	c.DisableUDP = true
	plan, code := s.applyConfig(c)
	if code != "" || !plan.RestartRequired || plan.Mode != "process_restart" || plan.Revision != 3 || s.pendingConfig() == nil || !reflect.DeepEqual(old, s.settings) {
		t.Fatal(plan, code)
	}
	if err := s.confirmSettings(); err != nil || s.trialSettings() || s.pendingConfig() == nil {
		t.Fatal("reconnect committed candidate", err)
	}
	if _, code = s.applyConfig(c); code != "agent_busy" {
		t.Fatal(code)
	}
	trial := bootSettings(t, o)
	if !trial.trialSettings() || trial.settings.Revision != 3 || trial.opt.STUN != "" || trial.opt.Route.Kind != "relay" || trial.settings.ConnectorPort != 22345 || !trial.settings.DisableUDP {
		t.Fatal(trial.settings)
	}
	restored := bootSettings(t, o)
	if !reflect.DeepEqual(restored.settings, old) || restored.opt.Route.Kind != o.Route.Kind || restored.opt.STUN != o.STUN || restored.pendingConfig() != nil || restored.trialSettings() {
		t.Fatal(restored.settings)
	}
	if _, code = restored.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	if _, code = restored.rollbackConfig(old.Revision); code != "" || restored.pendingConfig() != nil {
		t.Fatal(code)
	}
	if _, code = restored.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	accepted := bootSettings(t, o)
	if err := accepted.confirmSettings(); err != nil {
		t.Fatal(err)
	}
	if err := accepted.confirmSettings(); err != nil || accepted.trialSettings() {
		t.Fatal(err)
	}
	c.Revision = 3
	again := bootSettings(t, o)
	if !reflect.DeepEqual(again.settings, c) || again.opt.STUN != "" || again.opt.Route.Kind != "relay" {
		t.Fatal(again.settings)
	}
	if plan, code := again.rollbackConfig(3); code != "" || !plan.RestartRequired || plan.Revision != 4 {
		t.Fatal(plan, code)
	}
	rolled := bootSettings(t, o)
	old.Revision = 4
	if err := rolled.confirmSettings(); err != nil || !reflect.DeepEqual(rolled.settings, old) || rolled.opt.STUN != o.STUN || rolled.opt.Route.Kind != o.Route.Kind {
		t.Fatal(err, rolled.settings)
	}
}

func TestSettingsPublicationFailure(t *testing.T) {
	o := settingsFixture(t)
	s := bootSettings(t, o)
	old := s.current
	if err := os.Mkdir(s.configPath(), 0700); err != nil {
		t.Fatal(err)
	}
	c := s.settings
	c.RetentionDays = 10
	if _, code := s.applyConfig(c); code != "apply_failed" || s.current != old || s.settings.Revision != 1 {
		t.Fatal(code, s.settings)
	}
	if err := os.Remove(s.configPath()); err != nil {
		t.Fatal(err)
	}
	if _, code := s.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	if err := os.Mkdir(s.previousPath(3), 0700); err != nil {
		t.Fatal(err)
	}
	c = s.settings
	c.RetentionDays = 11
	if _, code := s.applyConfig(c); code != "apply_failed" || s.settings.RetentionDays != 10 {
		t.Fatal(code)
	}
	if err := os.Remove(s.previousPath(3)); err != nil {
		t.Fatal(err)
	}
	if _, code := s.rollbackConfig(2); code != "" || s.settings.RetentionDays != 30 {
		t.Fatal(code)
	}
}

func TestSettingsValidation(t *testing.T) {
	base := saaswire.Config{Revision: 1, Directory: ".", Access: "developer", RetentionDays: 30}
	raw, err := json.Marshal(base)
	if err != nil || string(raw) != `{"revision":1,"directory":".","access":"developer","retention_days":30}` || !base.Valid() {
		t.Fatal(string(raw), err)
	}
	for _, fields := range []string{
		`"log_level":"silent"`, `"log_level":"DEBUG"`, `"ci_drain_seconds":-1`, `"ci_drain_seconds":76`, `"directory":" "`, `"default_cwd":" "`,
		`"revision":0`, `"revision":9007199254740992`, `"access":"admin"`, `"retention_days":366`, `"default_cwd":"../other"`,
		`"disabled_tools":["fs.write","fs.write"]`, `"disabled_tools":["pty.open"]`, `"disabled_tools":["fs_read"]`,
		`"max_file_size":"unlimited"`, `"max_file_size":"0"`, `"max_file_size":"01B"`, `"max_file_size":"999999999TiB"`,
		`"calls_per_hour":1000001`, `"max_concurrent":1025`, `"max_call_duration":"999ms"`, `"max_call_duration":"25h"`, `"max_call_duration":"+1s"`,
		`"signal_timeout_ms":999`, `"signal_timeout_ms":30001`, `"direct_timeout_ms":249`, `"direct_timeout_ms":4001`,
		`"relay_timeout_ms":999`, `"relay_timeout_ms":30001`, `"stall_timeout_ms":999`, `"stall_timeout_ms":45001`,
		`"max_rtt_ms":49`, `"max_rtt_ms":2001`, `"max_jitter_ms":9`, `"max_jitter_ms":2001`, `"max_loss_pct":26`, `"max_loss_pct":-1`,
		`"backoff_ms":999`, `"backoff_ms":300001`, `"max_backoff_ms":14999`, `"max_backoff_ms":1800001`, `"backoff_ms":2000,"max_backoff_ms":1500`,
		`"connector_port":1023`, `"connector_port":65536`, `"route":"udp"`, `"stun":"127.0.0.1:3478"`, `"stun":"10.0.0.2:3478"`,
		`"stun":"[::1]:3478"`, `"stun":"[::ffff:127.0.0.1]:3478"`, `"stun":"localhost:3478"`, `"stun":"foo..example:3478"`, `"stun":"user@stun.example:3478"`, `"stun":"stun.example:53"`, `"stun":"stun.example:65536"`, `"stun":"stun.example:03478"`,
	} {
		c := base
		if err := json.Unmarshal([]byte("{"+fields+"}"), &c); err != nil {
			t.Fatal(fields, err)
		}
		if c.Valid() {
			t.Errorf("accepted %s", fields)
		}
	}
	for _, field := range []string{`"workspace":"/"`, `"readonly_lock":false`, `"access":"readonly"`} {
		cmd := saaswire.Command{Action: "config.apply", Input: []byte(string(raw[:len(raw)-1]) + "," + field + "}")}
		if cmd.Parse() != nil {
			t.Error(field)
		}
	}
	service := bootSettings(t, settingsFixture(t))
	for _, fields := range []string{
		`"max_file_size":"1B","max_concurrent":1,"calls_per_hour":1,"max_call_duration":"1s","connector_port":1024,"stun":"stun.example.org:3478","max_loss_pct":1,"max_jitter_ms":10,"max_rtt_ms":50,"backoff_ms":1000,"max_backoff_ms":1000`,
		`"max_file_size":"1TiB","max_concurrent":1024,"calls_per_hour":1000000,"max_call_duration":"24h","connector_port":65535,"stun":"[2606:4700:4700::1111]:3478","max_loss_pct":25,"max_jitter_ms":2000,"max_rtt_ms":2000,"backoff_ms":1800000,"max_backoff_ms":1800000`,
	} {
		c := base
		if err := json.Unmarshal([]byte("{"+fields+"}"), &c); err != nil {
			t.Fatal(err)
		}
		if _, err := service.build(c); err != nil {
			t.Error(fields, err)
		}
	}
}

func TestSettingsRestartPlan(t *testing.T) {
	s := bootSettings(t, settingsFixture(t))
	for key, v := range map[string]any{"route": "relay", "disable_udp": true, "stun": "off", "connector_port": 22222} {
		c := s.settings
		raw, err := json.Marshal(map[string]any{key: v})
		if err != nil || json.Unmarshal(raw, &c) != nil {
			t.Fatal(key)
		}
		plan, code := s.planConfig(c)
		if code != "" || !plan.RestartRequired || plan.Mode != "process_restart" || plan.Revision != 2 || !slices.Equal(plan.Changed, []string{key}) || s.pendingConfig() != nil {
			t.Error(key, plan, code)
		}
		if code = s.activate(c, true); code != "restart_required" {
			t.Fatal(code)
		}
	}
	s.settings.Revision = 1<<53 - 1
	c := s.settings
	c.RetentionDays++
	if _, code := s.applyConfig(c); code != "revision_conflict" {
		t.Fatal(code)
	}
}

func TestSettingsRevalidateOnStartup(t *testing.T) {
	for _, name := range []string{"device", "peer", "server", "workspace", "symlink", "invalid_pending"} {
		t.Run(name, func(t *testing.T) {
			o := settingsFixture(t)
			s := bootSettings(t, o)
			c := s.settings
			c.RetentionDays = 7
			if _, code := s.applyConfig(c); code != "" {
				t.Fatal(code)
			}
			c = s.settings
			c.Directory = "project"
			c.DefaultCWD = "src"
			c.Route = "relay"
			if _, code := s.applyConfig(c); code != "" {
				t.Fatal(code)
			}
			switch name {
			case "device":
				o.Binding.DeviceID = "device-b"
			case "peer":
				o.Binding.Peer.DeviceID = "new-peer"
			case "server":
				o.Binding.Server = "https://new.example.org"
			case "workspace":
				o.Workspace = settingsFixture(t).Workspace
			case "symlink":
				src := filepath.Join(o.Workspace, "project", "src")
				if err := os.Remove(src); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(o.State, src); err != nil {
					t.Skip(err)
				}
			case "invalid_pending":
				if err := os.WriteFile(s.pendingPath(), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			reboot := bootSettings(t, o)
			if reboot.trialSettings() || reboot.pendingConfig() != nil || reboot.settings.Revision != 2 || reboot.opt.Route.Kind != o.Route.Kind || reboot.settings.Directory != "." {
				t.Fatal(reboot.settings)
			}
			if _, err := os.Lstat(reboot.pendingPath()); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			switch name {
			case "device", "peer", "server", "workspace":
				if _, code := reboot.rollbackConfig(2); code != "revision_conflict" {
					t.Fatal(code)
				}
			}
		})
	}
}

func TestSettingsCorruptFiles(t *testing.T) {
	o := settingsFixture(t)
	s := &Service{opt: o, root: o.State}
	for _, bad := range []string{`{`, `{"revision":0}`, `{"revision":1,"directory":".","access":"developer","retention_days":30,"other":true}`} {
		if err := os.WriteFile(s.configPath(), []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.loadSettings(); err == nil {
			t.Fatal("corrupt committed config accepted")
		}
	}
	if err := os.Remove(s.configPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.pendingPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadSettings(); err == nil {
		t.Fatal("unexpected directory accepted")
	}
	if st, err := os.Stat(s.pendingPath()); err != nil || !st.IsDir() {
		t.Fatal("unexpected directory was removed")
	}
}

func TestSettingsRuntimePermissions(t *testing.T) {
	o := settingsFixture(t)
	s := bootSettings(t, o)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	connect := func(write, download bool) *mcpmux.Bridge {
		t.Helper()
		tr, err := s.current.Transport(ctx, identity.Principal{Node: "peer", Tags: []string{"tag:ingress"}, OAuthClient: "test"})
		if err != nil {
			t.Fatal(err)
		}
		b, err := mcpmux.Connect(ctx, tr, mcpmux.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { b.Close() })
		tools, err := b.Tools(ctx)
		if err != nil {
			t.Fatal(err)
		}
		have := map[string]bool{}
		for _, tool := range tools {
			have[tool.Name] = true
		}
		if !have["fs_read"] || have["exec_run"] != (s.settings.Access == "developer") || have["fs_write"] != write || have["fs_download"] != download {
			t.Fatal(have)
		}
		return b
	}
	c := s.settings
	c.Directory, c.DefaultCWD = "project", "src"
	c.Access = "developer"
	if _, code := s.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	writable := connect(true, true)
	write := func(b *mcpmux.Bridge, name string) bool {
		t.Helper()
		out, err := b.Call(ctx, "fs_write", map[string]any{"path": name, "content": "settings"}, mcpmux.Progress{})
		if err != nil {
			t.Fatal(err)
		}
		return !out.IsError
	}
	if !write(writable, "first.txt") {
		t.Fatal("write denied")
	}
	root := filepath.Join(o.Workspace, "project", "src")
	if data, err := os.ReadFile(filepath.Join(root, "first.txt")); err != nil || string(data) != "settings" {
		t.Fatal(string(data), err)
	}
	c = s.settings
	c.Access = "readonly"
	c.DisabledTools = []string{"fs.download"}
	if _, code := s.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	if _, err := writable.Tools(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("old session was not closed promptly", err)
	}
	readonly := connect(false, false)
	if write(readonly, "denied.txt") {
		t.Fatal("readonly write succeeded")
	}
	if _, err := os.Stat(filepath.Join(root, "denied.txt")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, code := s.rollbackConfig(s.settings.Revision); code != "" {
		t.Fatal(code)
	}
	if !write(connect(true, true), "restored.txt") {
		t.Fatal("write after rollback denied")
	}
}

func TestSettingsTrialAudit(t *testing.T) {
	o := settingsFixture(t)
	s := bootSettings(t, o)
	c := s.settings
	c.Route = "relay"
	c.RetentionDays = 1
	if _, code := s.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	path := filepath.Join(o.State, "audit", "old.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	trial := bootSettings(t, o)
	check := func(kept bool) {
		t.Helper()
		if err := trial.log.Prune(time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); kept && err != nil || !kept && !os.IsNotExist(err) {
			t.Fatalf("retained=%t, err=%v", kept, err)
		}
	}
	check(true)
	if err := os.Mkdir(trial.previousPath(2), 0700); err != nil {
		t.Fatal(err)
	}
	if err := trial.confirmSettings(); err == nil || !trial.trialSettings() {
		t.Fatal("confirmation should fail")
	}
	check(true)
	if err := os.Remove(trial.previousPath(2)); err != nil {
		t.Fatal(err)
	}
	if err := trial.confirmSettings(); err != nil {
		t.Fatal(err)
	}
	check(false)
}

// A template readback must work before Pi, runners and the OS service
// manager are available. It must also retain the trial rollback receipt.
func TestSettingsOnlyStatus(t *testing.T) {
	s := bootSettings(t, settingsFixture(t))
	cmd := saaswire.Command{ID: fmt.Sprintf("%032x", 1), Action: "status", Input: json.RawMessage(`{"config_only":true}`)}
	for _, attempt := range []string{"", fmt.Sprintf("%032x", 2)} {
		s.rolledBackAttempt = attempt
		result, code := s.once(t.Context(), cmd)
		info, ok := result.(map[string]any)
		want := map[string]any{"config": s.settings}
		if attempt != "" {
			want["rolled_back_attempt"] = attempt
		}
		if code != "" || !ok || !reflect.DeepEqual(info, want) {
			t.Fatalf("unexpected template status, error=%q", code)
		}
	}
}

func TestSettingsDispatch(t *testing.T) {
	s := bootSettings(t, settingsFixture(t))
	s.pi = saaspi.New(s.root)
	command := func(id int, action string, input any) saaswire.Command {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		return saaswire.Command{ID: fmt.Sprintf("%032x", id), Action: action, Input: raw}
	}
	send := func(cmd saaswire.Command) any {
		t.Helper()
		out, code := s.dispatch(t.Context(), cmd)
		if code != "" {
			t.Fatalf("%s: %s", cmd.Action, code)
		}
		return out
	}
	c := s.settings
	c.Access = "developer"
	plan := send(command(1, "config.preview", c)).(ConfigPlan)
	if plan.Mode != "runtime_reload" || plan.Revision != 2 || s.settings.Revision != 1 {
		t.Fatal(plan)
	}
	// Two workers can receive a valid snapshot based on the same old revision.
	results := make(chan string, 2)
	for _, id := range []int{2, 3} {
		cmd := command(id, "config.apply", c)
		go func() { _, code := s.dispatch(t.Context(), cmd); results <- code }()
	}
	got := []string{<-results, <-results}
	slices.Sort(got)
	if !slices.Equal(got, []string{"", "revision_conflict"}) || s.settings.Revision != 2 {
		t.Fatal(got, s.settings)
	}
	old := s.current
	send(command(4, "service.reload", struct{}{}))
	if old == s.current || s.settings.Revision != 2 {
		t.Fatal("runtime reload changed revision or retained old runtime")
	}
	c = s.settings
	c.DisableUDP = true
	plan = send(command(5, "config.apply", c)).(ConfigPlan)
	status := send(command(6, "status", struct{}{})).(map[string]any)
	if !plan.RestartRequired || plan.Revision != 3 || status["config"].(saaswire.Config).Revision != 2 || status["pending_config"].(*saaswire.Config).Revision != 3 {
		t.Fatal(plan)
	}
	cancel := send(command(7, "config.rollback", saaswire.Revision{Value: 2})).(ConfigPlan)
	if cancel.Revision != 2 || s.pendingConfig() != nil || s.settings.DisableUDP {
		t.Fatal(cancel)
	}
	undo := send(command(8, "config.rollback", saaswire.Revision{Value: 2})).(ConfigPlan)
	if undo.Revision != 3 || s.settings.Access != "readonly" || undo.RestartRequired {
		t.Fatal(undo)
	}
}

func TestSettingsTransferAndQuota(t *testing.T) {
	o := settingsFixture(t)
	s := bootSettings(t, o)
	c := s.settings
	c.MaxFileSize = "2B"
	c.CallsPerHour = 2
	if _, code := s.applyConfig(c); code != "" {
		t.Fatal(code)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tr, err := s.current.Transport(ctx, identity.Principal{Node: "peer", Tags: []string{"tag:ingress"}, OAuthClient: "client"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := mcpmux.Connect(ctx, tr, mcpmux.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, tc := range []struct{ name, body, code string }{{"big", "123", "too_large"}, {"limit", "12", ""}, {"quota", "1", "policy_denied"}} {
		if err := os.WriteFile(filepath.Join(o.Workspace, tc.name), []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := b.Call(ctx, "fs_download", map[string]any{"path": tc.name}, mcpmux.Progress{})
		if err != nil {
			t.Fatal(err)
		}
		obj, _ := out.StructuredContent.(map[string]any)
		if out.IsError != (tc.code != "") || out.IsError && obj["error"] != tc.code || tc.name == "quota" && obj["rule"] != "quota.exceeded" {
			t.Fatal(tc.name, out.StructuredContent)
		}
	}
}
