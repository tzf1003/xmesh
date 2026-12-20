package saasdaemon

import (
	"context"
	"encoding/xml"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/filelock"
)

type trialFolder struct {
	svc     service
	t       taskInfo
	calls   []string
	fail    string
	readErr error
	onRead  func(*trialFolder)
	waitErr error
}

func (f *trialFolder) record(op string) error {
	f.calls = append(f.calls, op)
	if op == f.fail {
		f.fail = ""
		return errService
	}
	return nil
}
func (f *trialFolder) read() (taskInfo, error) {
	if f.onRead != nil {
		f.onRead(f)
	}
	return f.t, f.readErr
}
func (f *trialFolder) setEnabled(enabled bool) error {
	op := "off"
	if enabled {
		op = "on"
	}
	if err := f.record(op); err != nil {
		return err
	}
	f.t.enabled = enabled
	return nil
}
func (f *trialFolder) stop() error {
	if err := f.record("stop"); err != nil {
		return err
	}
	f.t.state = taskReady
	return nil
}
func (f *trialFolder) awaitExit() error { return f.waitErr }
func (f *trialFolder) remove() error {
	if err := f.record("delete"); err != nil {
		return err
	}
	f.t = taskInfo{}
	return nil
}
func (f *trialFolder) register(doc string, update bool) error {
	path, err := f.svc.taskPath(doc)
	if err != nil || update != f.t.present {
		return errOther
	}
	op := "create"
	if update {
		op = "update"
	}
	if err := f.record(op); err != nil {
		return err
	}
	if !f.t.present {
		f.t.state = taskReady
	}
	var parsed logonTask
	if xml.Unmarshal([]byte(doc), &parsed) != nil {
		return errService
	}
	f.t.present, f.t.enabled, f.t.path = true, parsed.Settings.Enabled, path
	return nil
}
func (f *trialFolder) start() error {
	if err := f.record("start"); err != nil {
		return err
	}
	if !f.t.enabled {
		return errService
	}
	f.t.state = taskRunning
	return nil
}

func TestUserTask(t *testing.T) {
	for _, tc := range []struct {
		op         operation
		state      int
		moved      bool
		fail, want string
	}{
		{enable, 0, false, "", "create,start"},
		{enable, taskQueued, false, "", "update"},
		{enable, taskReady, false, "", "update,start"},
		{enable, taskRunning, false, "", "update"},
		{enable, taskRunning, true, "", "off,stop,update,start"},
		{enable, taskRunning, true, "stop", "off,stop,on"},
		{enable, 0, false, "create", "create"},
		{disable, 0, false, "", ""},
		{disable, taskRunning, false, "", "off,stop,delete"},
		{disable, taskQueued, false, "stop", "off,stop"},
		{disable, taskReady, false, "", "off,delete"},
		{disable, taskReady, false, "off", "off"},
		{status, taskRunning, false, "", ""},
		{status, taskDisabled, false, "", ""},
		{status, taskReady, false, "", ""},
		{status, 0, false, "", ""},
		{startupOff, taskRunning, false, "", "off"},
		{startupOn, taskDisabled, false, "", "on"},
		{startupOn, 0, false, "", ""},
	} {
		s := sample(t, "windows")
		s.executable = `C:\测试 & X\xmesh-saas.exe`
		f := &trialFolder{svc: s, t: taskInfo{tc.state != 0, tc.state > 1, tc.state, s.executable}, fail: tc.fail}
		if tc.moved {
			f.t.path = "old.exe"
		}
		s.scheduler = func(_ context.Context, svc service, op operation) (taskInfo, error) {
			if svc.name != s.name || op != tc.op || svc.user != s.user {
				t.Fatal("unexpected scheduler request")
			}
			return svc.applyTask(f, op)
		}
		if tc.op == startupOff || tc.op == startupOn {
			enabled := tc.op == startupOn
			info, err := s.startup(t.Context(), &enabled)
			if err != nil || strings.Join(f.calls, ",") != tc.want || info["supported"] != (tc.state != 0) ||
				(tc.state != 0 && (info["enabled"] != enabled || info["recovery"] != enabled)) || f.t.state != tc.state {
				t.Fatalf("%+v calls=%v err=%v info=%v", tc, f.calls, err, info)
			}
			continue
		}
		running, err := s.manage(t.Context(), tc.op)
		if strings.Join(f.calls, ",") != tc.want || (tc.fail != "") != (err != nil) || running != (tc.op == status && tc.state == taskRunning) {
			t.Fatalf("%+v calls=%v err=%v running=%v", tc, f.calls, err, running)
		}
	}
}

func TestTaskDocument(t *testing.T) {
	s := sample(t, "windows")
	s.user = "S-1-5-" + "21-101-102-103-1001"
	s.executable = `C:\测试 & X\agent.exe`
	doc, err := s.taskXML()
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"<LogonType>InteractiveToken</LogonType>", "<RunLevel>LeastPrivilege</RunLevel>", "<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>", "<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>", "<RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>", "<LogonTrigger><Enabled>true</Enabled><UserId>" + s.user + "</UserId></LogonTrigger>", `<Command>C:\测试 &amp; X\agent.exe</Command>`} {
		if !strings.Contains(doc, part) {
			t.Fatal("incomplete task document", part)
		}
	}
	if path, err := s.taskPath(`<?xml version="1.0" encoding="UTF-16"?>` + doc); err != nil || path != s.executable {
		t.Fatalf("round trip %s %v", path, err)
	}
	compact := strings.Replace(doc, "<Enabled>true</Enabled>", "", 1)
	compact = strings.Replace(compact, "<RunLevel>LeastPrivilege</RunLevel>", "", 1)
	if path, err := s.taskPath("\uFEFF" + compact); err != nil || path != s.executable {
		t.Fatal("default trigger and priority", err)
	}
	if _, err := s.taskPath(strings.Replace(compact, s.user, "another-account", 1)); !errors.Is(err, errOther) || !strings.Contains(err.Error(), "LogonTrigger.UserId") || strings.Contains(err.Error(), "another-account") {
		t.Fatal("task field diagnostic", err)
	}
	account := "PC\\Login"
	s.matchesUser = func(name string) bool { return strings.EqualFold(name, account) }
	if path, err := s.taskPath(strings.ReplaceAll(doc, s.user, account)); err != nil || path != s.executable {
		t.Fatalf("resolved account %s %v", path, err)
	}
	for _, edit := range [][2]string{{schedulerNS, "other"}, {s.name, "another"}, {s.origin, "https://another.test"}, {s.user, "S-1-5-18"}, {"LeastPrivilege", "HighestAvailable"}, {"InteractiveToken", "ServiceAccount"}, {"</Actions>", "<ComHandler/></Actions>"}, {"Exec>", "Other>"}} {
		altered := strings.ReplaceAll(doc, edit[0], edit[1])
		if _, err := s.taskPath(altered); !errors.Is(err, errOther) {
			t.Fatal("unexpected task ownership", edit)
		}
	}
	if path, err := s.taskPath(strings.Replace(doc, s.user, account, 1)); err != nil || path != s.executable {
		t.Fatal("equivalent user IDs rejected", err)
	}
	for _, edit := range [][2]string{
		{"LogonTrigger>", "BootTrigger>"}, {"<Enabled>true</Enabled>", "<Enabled>false</Enabled>"},
		{"</Principals>", "<Principal id=\"other\"/></Principals>"},
		{"Context=\"CurrentUser\"", "Context=\"other\""}, {"CurrentUser", ""},
		{"<Principal id=", "<Principal xmlns=\"other\" id="},
		{"<UserId>" + s.user + "</UserId></LogonTrigger>", "<UserId>other</UserId></LogonTrigger>"},
	} {
		altered := strings.ReplaceAll(doc, edit[0], edit[1])
		if altered == doc || xml.Unmarshal([]byte(altered), &logonTask{}) != nil {
			t.Fatal("expected valid modified XML", edit)
		}
		if _, err := s.taskPath(altered); !errors.Is(err, errOther) {
			t.Fatal("unexpected task trigger ownership", edit)
		}
	}
	for _, op := range []operation{enable, disable, startupOn, startupOff} {
		f := &trialFolder{svc: s, readErr: errOther}
		if _, err := s.applyTask(f, op); !errors.Is(err, errOther) || len(f.calls) != 0 {
			t.Fatal("unowned task changed")
		}
	}
}

func TestMovedTaskRestoredWhenRegistrationFails(t *testing.T) {
	testMovedTaskRollback(t, "update", "off,stop,update,on,start")
}

func TestMovedTaskRestoredWhenNewStartFails(t *testing.T) {
	testMovedTaskRollback(t, "start", "off,stop,update,start,update,start")
}

func testMovedTaskRollback(t *testing.T, fail, want string) {
	t.Helper()
	s := sample(t, "windows")
	s.executable = `C:\new\xmesh-saas.exe`
	f := &trialFolder{svc: s, t: taskInfo{present: true, enabled: true, state: taskRunning, path: `C:\old\xmesh-saas.exe`}, fail: fail}
	if _, err := s.applyTask(f, enable); err == nil || strings.Join(f.calls, ",") != want ||
		!f.t.present || !f.t.enabled || f.t.path != `C:\old\xmesh-saas.exe` || f.t.state != taskRunning {
		t.Fatalf("migration rollback failed: calls=%v task=%+v err=%v", f.calls, f.t, err)
	}
}

func TestDisabledLiveTaskMigration(t *testing.T) {
	for _, fail := range []string{"update", "start"} {
		t.Run(fail, func(t *testing.T) {
			s := sample(t, "windows")
			s.executable = "new.exe"
			old := taskInfo{true, false, taskRunning, "old.exe"}
			f := &trialFolder{svc: s, t: old, fail: fail}
			if _, err := s.applyTask(f, enable); err == nil || f.t != old || !strings.HasSuffix(strings.Join(f.calls, ","), "on,start,off") {
				t.Fatalf("restore failed: calls=%v task=%+v err=%v", f.calls, f.t, err)
			}
		})
	}
}

func TestDisabledLiveTaskRollbackFailure(t *testing.T) {
	for _, fail := range []string{"start", "on"} {
		s := sample(t, "windows")
		old := taskInfo{true, false, taskRunning, "old.exe"}
		f := &trialFolder{svc: s, t: taskInfo{true, false, taskReady, old.path}, fail: fail}
		if err := s.restorePreviousTask(f, old); err == nil || f.t.enabled || f.t.active() {
			t.Fatalf("rollback failure not reported or changed startup mode: calls=%v err=%v", f.calls, err)
		}
	}
}

func TestTaskDisableChecksLiveState(t *testing.T) {
	s := sample(t, "windows")
	for _, state := range []int{taskQueued, taskRunning} {
		f := &trialFolder{svc: s, t: taskInfo{true, true, taskReady, "old.exe"}}
		reads := 0
		f.onRead = func(f *trialFolder) {
			reads++
			if reads == 2 || reads == 3 {
				f.t.state = state
			}
			if reads == 4 {
				f.t.state = taskDisabled
			}
		}
		if _, err := s.applyTask(f, disable); err != nil || f.t.present || reads < 4 || strings.Join(f.calls, ",") != "off,stop,delete" {
			t.Fatalf("late launch or pending stop ignored: reads=%d calls=%v err=%v", reads, f.calls, err)
		}
	}
}
func TestNoOverwriteOnTaskReplacement(t *testing.T) {
	s := sample(t, "windows")
	s.executable = "new.exe"
	for _, op := range []operation{enable, disable} {
		for _, change := range []string{"path", "owner", "vanished", "unreadable"} {
			f := &trialFolder{svc: s, t: taskInfo{true, true, taskRunning, "old.exe"}}
			f.onRead = func(f *trialFolder) {
				if len(f.calls) != 1 {
					return
				}
				switch change {
				case "path":
					f.t.path = "changed.exe"
				case "owner":
					f.readErr = errOther
				case "vanished":
					f.t = taskInfo{}
				case "unreadable":
					f.readErr = errService
				}
			}
			_, err := s.applyTask(f, op)
			if (err == nil) != (op == disable && change == "vanished") || strings.Join(f.calls, ",") != "off" {
				t.Fatalf("%s %s changed a replacement: calls=%v err=%v", op, change, f.calls, err)
			}
		}
	}
	for _, change := range []string{"path", "owner", "vanished", "unreadable"} {
		old := taskInfo{true, true, taskRunning, "old.exe"}
		f := &trialFolder{svc: s, t: taskInfo{true, true, taskReady, "changed.exe"}}
		switch change {
		case "owner":
			f.readErr = errOther
		case "vanished":
			f.t = taskInfo{}
		case "unreadable":
			f.readErr = errService
		}
		if err := s.restorePreviousTask(f, old); err == nil || len(f.calls) > 0 {
			t.Fatalf("overwrite on %s: %v %v", change, f.calls, err)
		}
	}
}

func TestWindowsStopChecksProcessLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.lock")
	if err := waitAgentExit(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	lock, err := filelock.Acquire(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Millisecond)
	defer cancel()
	if !errors.Is(waitAgentExit(ctx, path), errService) {
		t.Fatal("reported exit while the process still holds its lock")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := waitAgentExit(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	s := sample(t, "windows")
	f := &trialFolder{svc: s, t: taskInfo{true, true, taskRunning, "old.exe"}, waitErr: errService}
	f.onRead = func(f *trialFolder) {
		if len(f.calls) == 1 {
			f.t.state = taskDisabled
		}
	}
	if _, err := s.applyTask(f, disable); !errors.Is(err, errService) || strings.Join(f.calls, ",") != "off,stop" || !f.t.present {
		t.Fatalf("active process lost its registration %v %v", f.calls, err)
	}
}
