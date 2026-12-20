package saasdaemon

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type trialFolder struct {
	svc     service
	t       taskInfo
	calls   []string
	fail    string
	readErr error
}

func (f *trialFolder) record(op string) error {
	f.calls = append(f.calls, op)
	if op == f.fail {
		return errService
	}
	return nil
}
func (f *trialFolder) read() (taskInfo, error) { return f.t, f.readErr }
func (f *trialFolder) setEnabled(enabled bool) error {
	f.t.enabled = enabled
	if enabled {
		return f.record("on")
	}
	return f.record("off")
}
func (f *trialFolder) stop() error   { f.t.state = taskReady; return f.record("stop") }
func (f *trialFolder) remove() error { f.t = taskInfo{}; return f.record("delete") }
func (f *trialFolder) register(doc string, update bool) error {
	path, err := f.svc.taskPath(doc)
	if err != nil || update != f.t.present || path != f.svc.executable {
		return errOther
	}
	if !f.t.present {
		f.t.state = taskReady
	}
	f.t.present, f.t.enabled, f.t.path = true, true, path
	if update {
		return f.record("update")
	}
	return f.record("create")
}
func (f *trialFolder) start() error { f.t.state = taskRunning; return f.record("start") }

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
		{enable, taskRunning, true, "", "stop,update,start"},
		{enable, taskRunning, true, "stop", "stop"},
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
	for _, op := range []operation{enable, disable, startupOn, startupOff} {
		f := &trialFolder{svc: s, readErr: errOther}
		if _, err := s.applyTask(f, op); !errors.Is(err, errOther) || len(f.calls) != 0 {
			t.Fatal("unowned task changed")
		}
	}
}
