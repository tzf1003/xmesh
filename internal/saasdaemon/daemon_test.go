package saasdaemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const testOrigin = "https://[::1]:8443"

type missingJob struct{}

func (missingJob) Error() string { return "service not found" }
func (missingJob) ExitCode() int { return 113 }

type step struct {
	args []string
	out  string
	err  error
}

// Execute only the prescribed sequence in a temporary service directory.
func expect(t *testing.T, s service, op operation, steps ...step) (bool, error) {
	t.Helper()
	s.run = func(_ context.Context, tool, stdin string, args ...string) (string, error) {
		t.Helper()
		if tool != s.tool || stdin != "" || len(steps) == 0 || !slices.Equal(steps[0].args, args) {
			t.Fatalf("unexpected %s command %q", op, args)
		}
		next := steps[0]
		steps = steps[1:]
		return next.out, next.err
	}
	ok, err := s.manage(t.Context(), op)
	if len(steps) != 0 {
		t.Fatalf("%s skipped %q, err %v", op, steps[0].args, err)
	}
	return ok, err
}

func sample(t *testing.T, platform string) service {
	t.Helper()
	s := service{platform: platform, user: "501", directory: t.TempDir(), tool: "test-manager", executable: `/Applications/测试 & "X" 100% $HOME\app/xmesh-saas`}
	s.identify(testOrigin, "individual-state")
	return s
}

func TestLaunchAgent(t *testing.T) {
	s := sample(t, "darwin")
	target := "gui/501/" + s.name
	print := []string{"print", target}
	absent := step{print, "", missingJob{}}
	active := step{print, "job = {\n\tstate = running\n}", nil}
	waiting := step{print, "state = waiting\n", nil}
	allow := step{args: []string{"enable", target}}
	start := step{args: []string{"bootstrap", "gui/501", s.path()}}
	stop := step{args: []string{"bootout", target}}
	if ok, err := expect(t, s, status, absent); ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := expect(t, s, enable, absent, allow, start); err != nil {
		t.Fatal(err)
	}
	data, err := s.installed()
	var plist struct {
		Args []string `xml:"dict>array>string"`
		Path string   `xml:"dict>dict>string"`
	}
	if err != nil || xml.Unmarshal(data, &plist) != nil || !slices.Equal(plist.Args, []string{s.executable, "connector", "run", "--server", testOrigin}) {
		t.Fatalf("invalid program arguments %q, %v", plist.Args, err)
	}
	if plist.Path != "/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin:/usr/local/bin" {
		t.Fatal("launchd needs the standard package manager paths for Pi and native runners")
	}
	if runtime.GOOS == "darwin" {
		if err := exec.CommandContext(t.Context(), "/usr/bin/plutil", "-lint", s.path()).Run(); err != nil {
			t.Fatal("invalid plist", err)
		}
	}
	if ok, err := expect(t, s, status, active); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := expect(t, s, status, waiting); ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := expect(t, s, enable, active, allow); err != nil {
		t.Fatal(err)
	}
	if _, err := expect(t, s, enable, waiting, allow, step{args: []string{"kickstart", target}}); err != nil {
		t.Fatal(err)
	}
	s.executable = "/opt/xmesh-saas"
	if _, err := expect(t, s, enable, active, stop, allow, start); err != nil {
		t.Fatal(err)
	}
	if _, err := expect(t, s, disable, active, stop); err != nil {
		t.Fatal(err)
	}
	if _, err := expect(t, s, disable); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
		t.Fatal("plist still present")
	}
}

func TestSystemdUser(t *testing.T) {
	s := sample(t, "linux")
	unit := s.name + ".service"
	show := []string{"--user", "show", "--property=LoadState,ActiveState", unit}
	absent := step{show, "LoadState=not-found\nActiveState=inactive", errors.New("exit 4")}
	active := step{show, "ActiveState=active\nLoadState=loaded", nil}
	failed := step{show, "LoadState=loaded\nActiveState=failed", nil}
	reload := step{args: []string{"--user", "daemon-reload"}}
	start := step{args: []string{"--user", "enable", "--now", unit}}
	stop := step{args: []string{"--user", "disable", "--now", unit}}
	if _, err := expect(t, s, enable, absent, reload, start); err != nil {
		t.Fatal(err)
	}
	data, err := s.installed()
	want := `ExecStart=:"/Applications/测试 & \"X\" 100%% $HOME\\app/xmesh-saas" connector run --server ` + testOrigin
	if err != nil || !strings.Contains(string(data), want+"\n") || !bytes.Contains(data, []byte("WantedBy=default.target")) {
		t.Fatalf("unexpected unit %q, %v", data, err)
	}
	if ok, err := expect(t, s, status, active); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := expect(t, s, status, failed); ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := expect(t, s, enable, active, reload, start); err != nil {
		t.Fatal(err)
	}
	s.executable = "/opt/xmesh-saas"
	if _, err := expect(t, s, enable, active, reload, start, step{args: []string{"--user", "restart", unit}}); err != nil {
		t.Fatal(err)
	}
	if _, err := expect(t, s, disable, active, stop, reload); err != nil {
		t.Fatal(err)
	}
	if ok, err := expect(t, s, status, absent); ok || err != nil {
		t.Fatal(ok, err)
	}
	start.err = errors.New("process diagnostic")
	if _, err := expect(t, s, enable, absent, reload, start, stop); !errors.Is(err, errService) {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
		t.Fatal("failed install retained the unit")
	}
}

func TestProtectExistingFiles(t *testing.T) {
	s := sample(t, "darwin")
	changed := append(s.definition(), 'x')
	if err := os.WriteFile(s.path(), changed, 0600); err != nil {
		t.Fatal(err)
	}
	for _, op := range []operation{enable, disable} {
		if _, err := expect(t, s, op); !errors.Is(err, errOther) {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(s.path()); err != nil || !bytes.Equal(data, changed) {
		t.Fatal("edited service was replaced")
	}
	if runtime.GOOS != "windows" {
		if err := os.Rename(s.path(), s.path()+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(s.path()+".old", s.path()); err != nil {
			t.Fatal(err)
		}
		if _, err := expect(t, s, enable); !errors.Is(err, errOther) {
			t.Fatal(err)
		}
	}
}

func TestUserTask(t *testing.T) {
	s := sample(t, "windows")
	s.executable = `C:\测试 & X\xmesh-saas.exe`
	for _, tc := range []struct {
		op   operation
		out  string
		want bool
		err  error
	}{
		{enable, "ok", false, nil}, {disable, "ok", false, nil}, {disable, "absent", false, nil},
		{status, "absent", false, nil}, {status, "4", true, nil}, {status, "2", false, nil}, {status, "3", false, nil},
		{status, "unknown", false, errService}, {enable, "other", false, errOther},
	} {
		s.run = func(_ context.Context, tool, input string, args ...string) (string, error) {
			if tool != s.tool || !slices.Equal(args, []string{"-NoProfile", "-NonInteractive", "-Command", taskScript}) {
				t.Fatal("unexpected task command")
			}
			data, err := base64.StdEncoding.DecodeString(input)
			var got taskRequest
			if err != nil || json.Unmarshal(data, &got) != nil || got != (taskRequest{tc.op, s.name, s.user, s.executable, "connector run --server " + testOrigin}) {
				t.Fatal("unexpected task input")
			}
			return tc.out, nil
		}
		if ok, err := s.manage(t.Context(), tc.op); ok != tc.want || !errors.Is(err, tc.err) {
			t.Fatalf("%s state %s returned %v, %v", tc.op, tc.out, ok, err)
		}
	}
}

func TestServiceIsolation(t *testing.T) {
	first := sample(t, "linux")
	for _, fields := range [][3]string{{"502", testOrigin, "individual-state"}, {"501", "https://other.example", "individual-state"}, {"501", testOrigin, "other-state"}} {
		s := first
		s.user = fields[0]
		s.identify(fields[1], fields[2])
		if first.name == s.name || strings.Contains(s.name, fields[2]) {
			t.Fatal("unexpected service identity")
		}
	}
	for _, platform := range []string{"linux", "darwin", "windows"} {
		s := sample(t, platform)
		s.run = func(context.Context, string, string, ...string) (string, error) {
			return "private diagnostic", errors.New("private diagnostic")
		}
		if ok, err := s.manage(t.Context(), status); ok || !errors.Is(err, errService) {
			t.Fatal("unexpected diagnostic")
		}
	}
}

func TestInputAndCancellation(t *testing.T) {
	for _, origin := range []string{"", "http://app.example", "https://name@app.example", "https://app.example/bind", "https://app.example?q=1", "https://app.example#section", "https://app.example\n"} {
		if _, err := control(t.Context(), origin, t.TempDir(), enable, nil); !errors.Is(err, errConfig) {
			t.Fatal("invalid origin accepted")
		}
	}
	for _, path := range []string{"./app", "/bin/app\nother", ""} {
		if validPath(path) {
			t.Fatal("invalid executable accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Enable(ctx, testOrigin, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := Disable(ctx, testOrigin, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if ok, err := Running(ctx, testOrigin, t.TempDir()); ok || !errors.Is(err, context.Canceled) {
		t.Fatal(ok, err)
	}
}

func TestNativeDefinition(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("user unit or LaunchAgent")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XMESH_SAAS_CI_GITHUB_TOKEN", "test-environment-marker")
	s, err := currentUser()
	if err != nil || !strings.HasPrefix(s.directory, dir+string(filepath.Separator)) {
		t.Fatal("expected isolated user directory")
	}
	s.platform = runtime.GOOS
	s.identify(testOrigin, dir)
	fake := func(_ context.Context, tool, input string, args ...string) (string, error) {
		if input != "" || tool != s.tool {
			t.Fatal("unexpected command")
		}
		if args[0] == "print" {
			return "", missingJob{}
		}
		if slices.Contains(args, "show") {
			return "LoadState=not-found\nActiveState=inactive", nil
		}
		return "", nil
	}
	if _, err := control(t.Context(), testOrigin, dir, enable, fake); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Clean(s.path()))
	s.executable, _ = os.Executable()
	if err != nil || !bytes.Equal(data, s.definition()) || bytes.Contains(data, []byte("test-environment-marker")) {
		t.Fatal("service executable or environment mismatch")
	}
}
