package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/identity"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/role/agent"
)

func connectHome(t *testing.T) (string, string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("XDG_CONFIG_HOME", "")
	root, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(root, home+string(filepath.Separator)) {
		t.Fatal("test configuration escaped temporary HOME")
	}
	return home, root
}

func TestConnectArguments(t *testing.T) {
	var out bytes.Buffer
	if err := connectCommand(t.Context(), []string{"--help"}, nil, &out, nil); err != nil || !strings.Contains(usage, "connect ") || !strings.Contains(out.String(), "--workspace") {
		t.Fatal("connect help missing", err)
	}
	for _, origin := range []string{"https://example.test", "https://127.0.0.1:7433", "https://[::1]:9443"} {
		opts, err := parseConnect([]string{"--server=" + origin + "/", "--workspace", "a b"})
		if err != nil || opts.server != origin || opts.workspace != "a b" {
			t.Fatal("valid arguments", err)
		}
	}
	for _, args := range [][]string{
		nil, {"--server", "http://example.test"}, {"--server", "https://user@example.test"},
		{"--server", "https://example.test/path"}, {"--server", "https://example.test?opaque"},
		{"--server", "https://example.test/#opaque"}, {"--server", "https://example.test:65536"},
		{"--server", "https://example.test", "opaque"}, {"--server", "https://example.test", "--yes"},
		{"--server", "https://example.test", "--server", "https://two.test"},
		{"--server", "https://example.test", "--workspace="}, {"--state-dir", "opaque"},
		{"--device-code=opaque"}, {"--insecure"}, {"--config", "opaque"},
	} {
		if _, err := parseConnect(args); err == nil || strings.Contains(err.Error(), "opaque") {
			t.Fatal("expected a sanitized argument error")
		}
	}
}

func TestConnectPrivateStateAndGrant(t *testing.T) {
	home, root := connectHome(t)
	service := filepath.Join(root, "xmesh", "existing")
	if err := os.MkdirAll(service, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(service, "xmesh.yaml")
	if err := os.WriteFile(marker, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	opts := connectOptions{server: "https://mesh.example.test"}
	node, err := opts.prepareNode(&out)
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(home, "XMesh Share")
	if !strings.Contains(out.String(), "已创建只读工作区: "+workspace) || filepath.Dir(node.state) != filepath.Join(root, "xmesh-connect") || privdir.Verify(node.state) != nil {
		t.Fatal("unexpected workspace or state directory", out.String(), node.state)
	}
	cfg := node.cfg
	if cfg.SchemaVersion != 2 || !slices.Equal(cfg.Node.Roles, []string{"agent"}) || cfg.Mesh.NetworkMode() != "offline" || cfg.Mesh.LAN.MDNS || cfg.Mesh.Mode != "" ||
		cfg.Agent.DefaultCWD != workspace || !slices.Equal(cfg.Agent.CWDPolicy.Allow, []string{workspace}) || len(cfg.Agent.Authz) != 1 || len(cfg.Agent.Backends) != 0 || cfg.Agent.Computer.Enabled || cfg.Agent.Delegate.Enabled {
		t.Fatal("expected a static Agent scoped to a single workspace")
	}
	for _, tag := range []string{"tag:ingress", "tag:peer", "tag:device", "tag:ingress-extra"} {
		caller := identity.Caller{Tags: []string{tag}}
		for _, tool := range []string{"fs.read", "fs_read", "sys.info", "sys_info", "fs_list", "fs.write", "fs_upload", "exec_run", "pty_open", "computer_open", "delegate_run"} {
			want := tag == "tag:ingress" && slices.Contains([]string{"fs.read", "fs_read", "sys.info", "sys_info"}, tool)
			if agent.Allowed(cfg, caller, tool, "") != want {
				t.Errorf("unexpected grant for %s / %s", tag, tool)
			}
		}
	}
	otherWork := filepath.Join(home, "project")
	if err := os.Mkdir(otherWork, 0700); err != nil {
		t.Fatal(err)
	}
	opts.workspace = otherWork
	out.Reset()
	again, err := opts.prepareNode(&out)
	if err != nil || again.state != node.state || again.cfg.Agent.DefaultCWD != otherWork || out.Len() != 0 {
		t.Fatal("changing the workspace should preserve device identity", err)
	}
	opts.server += ":8443"
	other, err := opts.prepareNode(io.Discard)
	if err != nil || other.state == node.state {
		t.Fatal("different origins must have different identities", err)
	}
	for _, path := range []string{service, marker, home, root, node.state, filepath.Dir(node.state), filepath.Join(home, "missing")} {
		opts.workspace = path
		if _, err := opts.prepareNode(io.Discard); err == nil {
			t.Errorf("unexpected workspace %s", path)
		}
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "original" {
		t.Fatal("existing service was modified")
	}
}

func TestConnectRejectsDirectoryLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symbolic links requires Windows privileges")
	}
	home, root := connectHome(t)
	service := filepath.Join(root, "xmesh", "existing")
	if err := os.MkdirAll(service, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(service, filepath.Join(home, "XMesh Share")); err != nil {
		t.Fatal(err)
	}
	opts := connectOptions{server: "https://mesh.example.test"}
	if _, err := opts.prepareNode(io.Discard); err == nil {
		t.Fatal("accepted a symlinked default share")
	}
	if err := os.Symlink(service, filepath.Join(root, "xmesh-connect")); err != nil {
		t.Fatal(err)
	}
	opts.workspace = t.TempDir()
	if _, err := opts.prepareNode(io.Discard); err == nil {
		t.Fatal("accepted a symlinked state root")
	}
	if files, err := os.ReadDir(service); err != nil || len(files) > 0 {
		t.Fatal("existing node received new files")
	}
}

func TestConnectLocalConsent(t *testing.T) {
	for _, answer := range []string{"y\n", " YES\r\n", "n\n", "\n", "", "yes?\n", "y" + strings.Repeat(" ", 64) + "no\n"} {
		var out bytes.Buffer
		err := confirmConnect(t.Context(), bufio.NewReaderSize(strings.NewReader(answer), 64), &out, "fingerprint")
		if (err == nil) != (answer == "y\n" || answer == " YES\r\n") {
			t.Fatal("wrong consent decision", err)
		}
		for _, text := range []string{"fingerprint", "tag:ingress", "fs.read", "sys.info", "Shell", "PTY", "[y/N]"} {
			if !strings.Contains(out.String(), text) {
				t.Fatal("missing permission preview", text)
			}
		}
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		reader, writer := io.Pipe()
		defer writer.Close()
		done := make(chan error, 1)
		go func() { done <- confirmConnect(ctx, bufio.NewReader(reader), io.Discard, "fp") }()
		synctest.Wait()
		cancel()
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("interrupt during local confirmation")
		}
	})
}

func TestConnectRelayDeadlineAndRecovery(t *testing.T) {
	state := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		n := &connectNode{state: state}
		changes := make(chan string)
		done := make(chan error, 1)
		var out bytes.Buffer
		go func() { done <- n.watchRelay(t.Context(), changes, &out) }()
		changes <- "device_link_online"
		time.Sleep(time.Minute)
		changes <- "device_link_reconnecting"
		time.Sleep(5 * time.Second)
		changes <- "device_link_online"
		time.Sleep(time.Minute)
		changes <- "device_link_offline"
		start := time.Now()
		err := <-done
		if time.Since(start) != 30*time.Second || err == nil || !strings.Contains(err.Error(), "connect --forget --server") || strings.Count(out.String(), "已连接平台") != 2 {
			t.Fatal("expected a bounded retry window with scoped recovery instructions", err, out.String())
		}
	})
}

func TestConnectConcurrentAndDamagedBinding(t *testing.T) {
	connectHome(t)
	opts := connectOptions{server: "https://mesh.example.test"}
	node, err := opts.prepareNode(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := filelock.Acquire(t.Context(), filepath.Join(node.state, "connect.lock"))
	if err != nil {
		t.Fatal(err)
	}
	refuse := connectTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected pairing request")
		return nil, nil
	})
	err = opts.run(t.Context(), strings.NewReader("y\n"), io.Discard, refuse)
	lock.Close()
	if err == nil || !strings.Contains(err.Error(), "已在运行") {
		t.Fatal("second process did not stop", err)
	}
	dir := filepath.Join(node.state, "hosted")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "binding.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	err = opts.run(t.Context(), strings.NewReader("y\n"), io.Discard, refuse)
	if err == nil || !strings.Contains(err.Error(), "connect --forget --server") {
		t.Fatal("damaged binding did not fail closed", err)
	}
}
