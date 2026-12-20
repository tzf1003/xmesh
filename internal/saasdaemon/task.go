package saasdaemon

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"strings"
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
		return taskInfo{}, errOther
	}
	if err != nil && !errors.Is(err, errService) {
		return taskInfo{}, errService
	}
	return info, err
}

func (s service) applyTask(f taskFolder, op operation) (taskInfo, error) {
	t, err := f.read()
	if err != nil {
		return taskInfo{}, err
	}
	if !t.present && op != enable {
		return taskInfo{}, nil
	}
	active := t.state == taskQueued || t.state == taskRunning
	switch op {
	case status, startupQuery:
		return t, nil
	case startupOn, startupOff:
		if err := f.setEnabled(op == startupOn); err != nil {
			return taskInfo{}, err
		}
		return f.read()
	case disable:
		if err := f.setEnabled(false); err != nil {
			return taskInfo{}, err
		}
		if active {
			if err := f.stop(); err != nil {
				return taskInfo{}, err
			}
		}
		return taskInfo{}, f.remove()
	case enable:
		document, err := s.taskXML()
		if err != nil {
			return taskInfo{}, err
		}
		// Only an executable move requires stopping a live task.
		moved := active && !strings.EqualFold(t.path, s.executable)
		if moved {
			if err := f.stop(); err != nil {
				return taskInfo{}, err
			}
		}
		if err := f.register(document, t.present); err != nil {
			if moved {
				s.restorePreviousTask(f, t)
			}
			return taskInfo{}, err
		}
		installed, err := f.read()
		if err != nil {
			if moved {
				s.restorePreviousTask(f, t)
			}
			return taskInfo{}, err
		}
		if !installed.present || !installed.enabled || !strings.EqualFold(installed.path, s.executable) {
			if moved {
				s.restorePreviousTask(f, t)
			}
			return taskInfo{}, errService
		}
		if installed.state != taskRunning && installed.state != taskQueued {
			if err := f.start(); err != nil {
				if moved {
					s.restorePreviousTask(f, t)
				}
				return taskInfo{}, err
			}
		}
		return taskInfo{}, nil
	default:
		return taskInfo{}, errConfig
	}
}

// A failed executable migration must leave the previous working login task
// registered and running whenever the scheduler still permits restoration.
func (s service) restorePreviousTask(f taskFolder, previous taskInfo) {
	if !previous.present || !previous.enabled || previous.path == "" {
		return
	}
	wasActive := previous.state == taskQueued || previous.state == taskRunning
	installed, readErr := f.read()
	if readErr == nil && installed.present && installed.enabled && strings.EqualFold(installed.path, previous.path) {
		if wasActive && installed.state != taskQueued && installed.state != taskRunning {
			_ = f.start()
		}
		return
	}
	old := s
	old.executable = previous.path
	document, err := old.taskXML()
	if err != nil || f.register(document, true) != nil {
		return
	}
	installed, err = f.read()
	if err != nil || !installed.present || !installed.enabled || !strings.EqualFold(installed.path, previous.path) {
		return
	}
	if wasActive && installed.state != taskQueued && installed.state != taskRunning {
		_ = f.start()
	}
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
	Principal struct {
		ID    string `xml:"id,attr"`
		User  string `xml:"UserId"`
		Logon string `xml:"LogonType"`
		Level string `xml:"RunLevel"`
	} `xml:"Principals>Principal"`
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
type taskTrigger struct {
	XMLName xml.Name
	Enabled bool   `xml:"Enabled"`
	User    string `xml:"UserId"`
}
type taskAction struct {
	XMLName xml.Name
	Command string `xml:"Command"`
	Args    string `xml:"Arguments"`
}

func (s service) taskXML() (string, error) {
	d := logonTask{XMLNS: schedulerNS, Version: "1.2", Source: s.name}
	d.Triggers.Entries = []taskTrigger{{XMLName: xml.Name{Local: "LogonTrigger"}, Enabled: true, User: s.user}}
	d.Principal.ID, d.Principal.User = "CurrentUser", s.user
	d.Principal.Logon, d.Principal.Level = "InteractiveToken", "LeastPrivilege"
	d.Settings.Instances, d.Settings.TimeLimit = "IgnoreNew", "PT0S"
	d.Settings.StartAvailable, d.Settings.Enabled = true, true
	d.Settings.Interval, d.Settings.Count = "PT1M", 999
	d.Actions.Context = d.Principal.ID
	d.Actions.Entries = []taskAction{{xml.Name{Local: "Exec"}, s.executable, "connector run --server " + s.origin}}
	b, err := xml.Marshal(d)
	return string(b), err
}

// Task Scheduler returns a Unicode BSTR, including a possible UTF-16
// declaration. COM already decoded it. Preserve tasks of other installations.
func (s service) taskPath(document string) (string, error) {
	dec := xml.NewDecoder(strings.NewReader(document))
	dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	var d logonTask
	if dec.Decode(&d) != nil || d.XMLName.Space != schedulerNS || d.Source != s.name || len(d.Triggers.Entries) != 1 ||
		d.Triggers.Entries[0].XMLName.Local != "LogonTrigger" || !d.Triggers.Entries[0].Enabled ||
		d.Triggers.Entries[0].User != d.Principal.User || len(d.Actions.Entries) != 1 ||
		(d.Principal.User != s.user && (s.matchesUser == nil || !s.matchesUser(d.Principal.User))) ||
		d.Principal.Logon != "InteractiveToken" ||
		(d.Principal.Level != "" && d.Principal.Level != "LeastPrivilege") {
		return "", errOther
	}
	a := d.Actions.Entries[0]
	if a.XMLName.Local != "Exec" || a.Command == "" || a.Args != "connector run --server "+s.origin {
		return "", errOther
	}
	return a.Command, nil
}
