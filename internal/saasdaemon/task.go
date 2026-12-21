package saasdaemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/filelock"
)

const (
	startupQuery operation = "startup"
	startupOn    operation = "startup_on"
	startupOff   operation = "startup_off"
	taskDisabled           = 1
	taskQueued             = 2
	taskReady              = 3
	taskRunning            = 4
)

type taskInfo struct {
	present, enabled bool
	state            int
	path             string
}

// An instance addresses one login task for the current user and origin.
type taskFolder interface {
	read() (taskInfo, error)
	setEnabled(bool) error
	stop() error
	awaitExit() error
	remove() error
	register(document string, update bool) error
	start() error
}

func (s service) task(ctx context.Context, op operation) (taskInfo, error) {
	if s.scheduler == nil {
		return taskInfo{}, errService
	}
	info, err := s.scheduler(ctx, s, op)
	if ctx.Err() != nil {
		return taskInfo{}, ctx.Err()
	}
	if errors.Is(err, errOther) {
		return taskInfo{}, err
	}
	if err != nil && !errors.Is(err, errService) {
		return taskInfo{}, errService
	}
	return info, err
}

func (t taskInfo) active() bool {
	return t.state == taskRunning || t.state == taskQueued
}

// A trigger accepted just before disabling can still start the executable.
// Recheck ownership and wait for outstanding instances before deleting or
// changing the action. The COM adapter also observes the caller's deadline.
func stopTask(f taskFolder, previous taskInfo) (taskInfo, error) {
	if previous.enabled {
		if err := f.setEnabled(false); err != nil {
			return previous, err
		}
	}
	stopped := false
	for attempt := 0; ; attempt++ {
		now, err := f.read()
		if err != nil {
			return previous, err
		}
		if !now.present {
			return taskInfo{}, nil
		}
		if !strings.EqualFold(now.path, previous.path) {
			return previous, errOther
		}
		if now.enabled {
			return previous, errService
		}
		if !now.active() && (stopped || !previous.active()) {
			if err := f.awaitExit(); err != nil {
				return previous, err
			}
			// The executable or owner may have changed during the lock wait.
			latest, err := f.read()
			if err != nil {
				return previous, err
			}
			if !latest.present {
				return taskInfo{}, nil
			}
			if latest.enabled || latest.active() || !strings.EqualFold(latest.path, previous.path) {
				return previous, errOther
			}
			return previous, nil
		}
		if !stopped {
			if now.active() {
				previous.state = now.state
			}
			if err := f.stop(); err != nil {
				return previous, err
			}
			stopped = true
			continue
		}
		if attempt >= 100 {
			return previous, errService
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Task Scheduler can acknowledge Stop before the process releases its
// single-instance lock. Do not remove or replace the task until it is free.
func waitAgentExit(ctx context.Context, path string) error {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return errFile
	}
	wait, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	lock, err := filelock.Acquire(wait, path)
	if err != nil {
		return fmt.Errorf("%w (等待原 Agent 退出)", errService)
	}
	return lock.Close()
}

func (s service) applyTask(f taskFolder, op operation) (taskInfo, error) {
	t, err := f.read()
	if err != nil {
		return taskInfo{}, err
	}
	if !t.present && op != enable {
		return taskInfo{}, nil
	}
	switch op {
	case status, startupQuery:
		return t, nil
	case startupOn, startupOff:
		if err := f.setEnabled(op == startupOn); err != nil {
			return taskInfo{}, err
		}
		return f.read()
	case disable:
		previous, err := stopTask(f, t)
		if err != nil || !previous.present {
			return taskInfo{}, err
		}
		return taskInfo{}, f.remove()
	case enable:
		document, err := s.taskXML()
		if err != nil {
			return taskInfo{}, err
		}
		moved := t.present && !strings.EqualFold(t.path, s.executable)
		if moved {
			t, err = stopTask(f, t)
			if !t.present && err == nil {
				return taskInfo{}, errOther
			}
		}
		if err == nil {
			err = f.register(document, t.present)
		}
		if err == nil {
			var installed taskInfo
			installed, err = f.read()
			if err == nil {
				switch {
				case !installed.present || !installed.enabled || !strings.EqualFold(installed.path, s.executable):
					err = errService
				case !installed.active():
					err = f.start()
				}
			}
		}
		if err != nil && moved && !errors.Is(err, errOther) {
			if restoreErr := s.restorePreviousTask(f, t); restoreErr != nil {
				return taskInfo{}, errors.Join(err, fmt.Errorf("恢复原登录任务失败: %w", restoreErr))
			}
		}
		return taskInfo{}, err
	default:
		return taskInfo{}, errConfig
	}
}

// Restore the registration, startup preference and live instance independently.
// Never replace a task if its owner or executable changed during migration.
func (s service) restorePreviousTask(f taskFolder, previous taskInfo) error {
	installed, err := f.read()
	if err != nil {
		return err
	}
	if !previous.present || previous.path == "" || !installed.present {
		return errOther
	}
	if !strings.EqualFold(installed.path, previous.path) {
		if !strings.EqualFold(installed.path, s.executable) {
			return errOther
		}
		if installed.active() {
			if saved, err := stopTask(f, installed); err != nil {
				return err
			} else if !saved.present {
				return errOther
			}
		}
		old := s
		old.executable = previous.path
		document, err := old.taskXMLEnabled(previous.enabled)
		if err != nil {
			return err
		}
		if err := f.register(document, true); err != nil {
			return err
		}
		installed, err = f.read()
		if err != nil {
			return err
		}
		if !installed.present || !strings.EqualFold(installed.path, previous.path) {
			return errOther
		}
	}
	restart := previous.active() && !installed.active()
	enabled := previous.enabled || restart
	if installed.enabled != enabled {
		if err := f.setEnabled(enabled); err != nil {
			return err
		}
	}
	if !restart {
		return nil
	}
	err = f.start()
	if !previous.enabled {
		err = errors.Join(err, f.setEnabled(false))
	}
	return err
}

const schedulerNS = "http://schemas.microsoft.com/windows/2004/02/mit/task"

type logonTask struct {
	XMLName  xml.Name `xml:"Task"`
	XMLNS    string   `xml:"xmlns,attr"`
	Version  string   `xml:"version,attr"`
	Source   string   `xml:"RegistrationInfo>Source"`
	Triggers struct {
		Entries []taskTrigger `xml:",any"`
	} `xml:"Triggers"`
	Principals struct {
		Entries []taskPrincipal `xml:",any"`
	} `xml:"Principals"`
	Settings struct {
		Instances       string `xml:"MultipleInstancesPolicy"`
		DisallowBattery bool   `xml:"DisallowStartIfOnBatteries"`
		StopBattery     bool   `xml:"StopIfGoingOnBatteries"`
		StartAvailable  bool   `xml:"StartWhenAvailable"`
		Enabled         bool   `xml:"Enabled"`
		TimeLimit       string `xml:"ExecutionTimeLimit"`
		Interval        string `xml:"RestartOnFailure>Interval"`
		Count           int    `xml:"RestartOnFailure>Count"`
	} `xml:"Settings"`
	Actions struct {
		Context string       `xml:"Context,attr"`
		Entries []taskAction `xml:",any"`
	} `xml:"Actions"`
}
type taskPrincipal struct {
	XMLName xml.Name
	ID      string `xml:"id,attr"`
	User    string `xml:"UserId"`
	Logon   string `xml:"LogonType"`
	Level   string `xml:"RunLevel"`
}
type taskTrigger struct {
	XMLName xml.Name
	Enabled *bool  `xml:"Enabled,omitempty"`
	User    string `xml:"UserId"`
}
type taskAction struct {
	XMLName xml.Name
	Command string `xml:"Command"`
	Args    string `xml:"Arguments"`
	WorkDir string `xml:"WorkingDirectory,omitempty"`
}

func (s service) taskXML() (string, error) {
	return s.taskXMLEnabled(true)
}

func (s service) taskXMLEnabled(enabled bool) (string, error) {
	d := logonTask{XMLNS: schedulerNS, Version: "1.2", Source: s.name}
	d.Triggers.Entries = []taskTrigger{{XMLName: xml.Name{Local: "LogonTrigger"}, Enabled: new(true), User: s.user}}
	d.Principals.Entries = []taskPrincipal{{XMLName: xml.Name{Local: "Principal"}, ID: "CurrentUser", User: s.user, Logon: "InteractiveToken", Level: "LeastPrivilege"}}
	d.Settings.Instances, d.Settings.TimeLimit = "IgnoreNew", "PT0S"
	d.Settings.StartAvailable, d.Settings.Enabled = true, enabled
	d.Settings.Interval, d.Settings.Count = "PT1M", 999
	d.Actions.Context = d.Principals.Entries[0].ID
	d.Actions.Entries = []taskAction{{XMLName: xml.Name{Local: "Exec"}, Command: s.executable, Args: "connector run --server " + s.origin}}
	b, err := xml.Marshal(d)
	return string(b), err
}

// Task Scheduler returns a Unicode BSTR, including a possible UTF-16
// declaration. COM already decoded it. Preserve tasks of other installations.
func (s service) taskPath(document string) (string, error) {
	d, err := s.loginTask(document)
	if err != nil {
		return "", err
	}
	if d.Source != s.name {
		return "", fmt.Errorf("%w (RegistrationInfo.Source)", errOther)
	}
	trigger, a := d.Triggers.Entries[0], d.Actions.Entries[0]
	if trigger.Enabled != nil && !*trigger.Enabled {
		return "", fmt.Errorf("%w (LogonTrigger.Enabled)", errOther)
	}
	if a.Args != "connector run --server "+s.origin {
		return "", fmt.Errorf("%w (Exec.Arguments)", errOther)
	}
	return a.Command, nil
}

// The service definition remains installed while suspended. Exclude the
// scheduler's changing Enabled flag from the identity of the classic task.
func (s service) classicTask(document string) (taskAction, string, error) {
	d, err := s.loginTask(document)
	if err != nil {
		return taskAction{}, "", errClassicChanged
	}
	d.Settings.Enabled = false
	raw, err := json.Marshal(d)
	if err != nil {
		return taskAction{}, "", errClassicChanged
	}
	return d.Actions.Entries[0], fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func (s service) loginTask(document string) (logonTask, error) {
	dec := xml.NewDecoder(strings.NewReader(strings.TrimPrefix(document, "\uFEFF")))
	dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	var d logonTask
	mismatch := func(field string) (logonTask, error) { return logonTask{}, fmt.Errorf("%w (%s)", errOther, field) }
	if dec.Decode(&d) != nil || d.XMLName.Space != schedulerNS {
		return mismatch("Task")
	}
	if len(d.Principals.Entries) != 1 || len(d.Triggers.Entries) != 1 || len(d.Actions.Entries) != 1 {
		return mismatch("Principals/Triggers/Actions")
	}
	owns := func(user string) bool {
		return user != "" && (user == s.user || (s.matchesUser != nil && s.matchesUser(user)))
	}
	p, trigger, a := d.Principals.Entries[0], d.Triggers.Entries[0], d.Actions.Entries[0]
	switch {
	case p.XMLName != (xml.Name{Space: schedulerNS, Local: "Principal"}) || p.ID == "":
		return mismatch("Principal")
	case d.Actions.Context != p.ID:
		return mismatch("Actions.Context")
	case p.Logon != "InteractiveToken":
		return mismatch("Principal.LogonType")
	case p.Level != "" && p.Level != "LeastPrivilege":
		return mismatch("Principal.RunLevel")
	case !owns(p.User):
		return mismatch("Principal.UserId")
	case trigger.XMLName != (xml.Name{Space: schedulerNS, Local: "LogonTrigger"}):
		return mismatch("LogonTrigger")
	case !owns(trigger.User):
		return mismatch("LogonTrigger.UserId")
	case a.XMLName != (xml.Name{Space: schedulerNS, Local: "Exec"}) || a.Command == "":
		return mismatch("Exec.Command")
	}
	return d, nil
}
