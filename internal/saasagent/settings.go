package saasagent

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// ConfigPlan.Revision is the proposed revision. A process restart only stages
// it. Status continues to report the active revision until a healthy boot.
type ConfigPlan struct {
	OK              bool     `json:"ok"`
	Revision        uint64   `json:"revision"`
	Mode            string   `json:"mode"`
	RestartRequired bool     `json:"restart_required"`
	Changed         []string `json:"changed"`
}

func copyConfig(c saaswire.Config) saaswire.Config {
	c.DisabledTools = slices.Clone(c.DisabledTools)
	return c
}

func changedFields(a, b saaswire.Config) []string {
	// Tool order is immaterial. Keep the input and the active snapshot immutable.
	normalize := func(c saaswire.Config) reflect.Value {
		c = copyConfig(c)
		if len(c.DisabledTools) == 0 {
			c.DisabledTools = nil
		}
		slices.Sort(c.DisabledTools)
		return reflect.ValueOf(c)
	}
	x, y := normalize(a), normalize(b)
	fields := []string{}
	for i := 0; i < x.NumField(); i++ {
		key, _, _ := strings.Cut(x.Type().Field(i).Tag.Get("json"), ",")
		if key != "revision" && !reflect.DeepEqual(x.Field(i).Interface(), y.Field(i).Interface()) {
			fields = append(fields, key)
		}
	}
	return fields
}

// The management lock serializes planning, dispatch and rollback.
func (s *Service) planConfig(c saaswire.Config) (ConfigPlan, string) {
	plan, code := s.configChange(c)
	if code != "" {
		return ConfigPlan{}, code
	}
	if _, err := s.build(c); err != nil {
		return ConfigPlan{}, "invalid_config"
	}
	return plan, ""
}

func (s *Service) configChange(c saaswire.Config) (ConfigPlan, string) {
	old := s.settings
	if c.Revision != old.Revision {
		return ConfigPlan{}, "revision_conflict"
	}
	if s.opt.ReadOnly && c.Access != "readonly" {
		return ConfigPlan{}, "readonly_device"
	}
	if !c.Valid() {
		return ConfigPlan{}, "invalid_config"
	}
	if _, err := s.readPending(); err == nil {
		return ConfigPlan{}, "agent_busy"
	} else if !os.IsNotExist(err) {
		return ConfigPlan{}, "apply_failed"
	}
	plan := ConfigPlan{OK: true, Revision: old.Revision, Mode: "unchanged", Changed: changedFields(old, c)}
	if len(plan.Changed) == 0 {
		return plan, ""
	}
	if old.Revision+1 >= 1<<53 {
		return ConfigPlan{}, "revision_conflict"
	}
	plan.Revision++
	plan.Mode = "runtime_reload"
	if requiresRestart(old, c) {
		plan.Mode = "process_restart"
		plan.RestartRequired = true
	}
	return plan, ""
}

func requiresRestart(old, c saaswire.Config) bool {
	return old.Route != c.Route || old.STUN != c.STUN || old.DisableUDP != c.DisableUDP || old.ConnectorPort != c.ConnectorPort
}

func (s *Service) applyConfig(c saaswire.Config) (ConfigPlan, string) {
	return s.applyConfigAttempt(c, "")
}

func (s *Service) applyConfigAttempt(c saaswire.Config, attempt string) (ConfigPlan, string) {
	plan, code := s.configChange(c)
	if code != "" {
		return ConfigPlan{}, code
	}
	if plan.Mode == "unchanged" || plan.RestartRequired {
		if _, err := s.build(c); err != nil {
			return ConfigPlan{}, "invalid_config"
		}
		if plan.RestartRequired {
			c.Revision = plan.Revision
			if code = s.stageConfig(c, attempt); code != "" {
				return ConfigPlan{}, code
			}
		}
		return plan, ""
	}
	if code = s.activate(c, true); code != "" {
		return ConfigPlan{}, code
	}
	return plan, ""
}

func (s *Service) rollbackConfig(revision uint64) (ConfigPlan, string) {
	if revision != s.settings.Revision {
		return ConfigPlan{}, "revision_conflict"
	}
	if p, err := s.readPending(); err == nil {
		if p.Attempted || p.BaseRevision != revision || p.Binding != s.settingsBinding() {
			return ConfigPlan{}, "agent_busy"
		}
		if err = os.Remove(s.pendingPath()); err != nil {
			return ConfigPlan{}, "apply_failed"
		}
		return ConfigPlan{OK: true, Revision: revision, Mode: "unchanged", Changed: []string{}}, ""
	} else if !os.IsNotExist(err) {
		return ConfigPlan{}, "apply_failed"
	}
	var prev settingsBackup
	if err := readConfig(s.previousPath(revision), &prev); err != nil || prev.Binding != s.settingsBinding() || !prev.Config.Valid() || prev.Config.Revision+1 != revision {
		return ConfigPlan{}, "revision_conflict"
	}
	prev.Config.Revision = revision
	return s.applyConfig(prev.Config)
}

// Each slot is replaced only when its revision is no longer current. A failed
// publication thus leaves both the current file and its undo record usable.
func (s *Service) previousPath(revision uint64) string {
	return filepath.Join(s.root, []string{"agent.previous.0.json", "agent.previous.1.json"}[revision%2])
}
func (s *Service) publishSettings(old, next saaswire.Config) error {
	if err := WritePrivate(s.previousPath(next.Revision), settingsBackup{Binding: s.settingsBinding(), Config: old}); err != nil {
		return err
	}
	return WritePrivate(s.configPath(), next)
}

// A staged or rollback snapshot is valid only for the same binding and
// locally approved workspace. The read-only lock is rechecked at use time.
type settingsBinding struct {
	PeerID    string `json:"peer_id"`
	DeviceID  string `json:"device_id"`
	Tenant    string `json:"tenant"`
	Server    string `json:"server"`
	Pin       string `json:"pin"`
	Workspace string `json:"workspace"`
}

func (s *Service) settingsBinding() settingsBinding {
	b := s.opt.Binding
	return settingsBinding{PeerID: b.Peer.DeviceID, DeviceID: b.DeviceID, Tenant: b.TenantID, Server: b.Server, Pin: b.FP, Workspace: s.opt.Workspace}
}

type settingsBackup struct {
	Binding settingsBinding `json:"binding"`
	Config  saaswire.Config `json:"config"`
}

type pendingSettings struct {
	AttemptID    string          `json:"attempt_id,omitempty"`
	Binding      settingsBinding `json:"binding"`
	BaseRevision uint64          `json:"base_revision"`
	Config       saaswire.Config `json:"config"`
	Attempted    bool            `json:"attempted"`
}

var errSettings = errors.New("已保存的设备配置无效")

func readConfig(path string, out any) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("设备配置必须是普通文件")
	}
	if st.Size() > saaswire.MaxMessage {
		return errSettings
	}
	raw, err := atomicfile.ReadFile(path)
	if err != nil {
		return err
	}
	if !saaswire.Decode(raw, out) {
		return errSettings
	}
	return nil
}
func (s *Service) pendingPath() string { return filepath.Join(s.root, "agent.pending.json") }
func (s *Service) readPending() (pendingSettings, error) {
	var p pendingSettings
	err := readConfig(s.pendingPath(), &p)
	return p, err
}
func (s *Service) pendingConfig() *saaswire.Config {
	p, err := s.readPending()
	if err != nil || p.Binding != s.settingsBinding() || p.BaseRevision != s.settings.Revision || p.Config.Revision != p.BaseRevision+1 || !p.Config.Valid() {
		return nil
	}
	return &p.Config
}
func (s *Service) stageConfig(c saaswire.Config, attempt string) string {
	p := pendingSettings{AttemptID: attempt, Binding: s.settingsBinding(), BaseRevision: s.settings.Revision, Config: c}
	if err := WritePrivate(s.pendingPath(), p); err != nil {
		return "apply_failed"
	}
	return ""
}

func (s *Service) committedSettings() (saaswire.Config, error) {
	var c saaswire.Config
	if err := readConfig(s.configPath(), &c); os.IsNotExist(err) {
		c = saaswire.Config{Revision: 1, Directory: ".", Access: "developer", RetentionDays: 30}
	} else if err != nil {
		return c, err
	}
	if !c.Valid() {
		return c, errSettings
	}
	if s.opt.ReadOnly {
		c.Access = "readonly"
	}
	return c, nil
}

// Startup inherits local connector options. Only an untried candidate for
// this registration may override them. Mark the attempt before any network IO.
func (s *Service) loadSettings() (saaswire.Config, error) {
	c, err := s.committedSettings()
	if err != nil {
		return c, err
	}
	p, err := s.readPending()
	if !os.IsNotExist(err) {
		if err != nil && !errors.Is(err, errSettings) {
			return c, err
		}
		try := err == nil && !p.Attempted && p.Binding == s.settingsBinding() && p.BaseRevision == c.Revision && p.Config.Revision == c.Revision+1
		if try {
			_, err = s.build(p.Config)
			try = err == nil
		}
		if try {
			p.Attempted = true
			if err := WritePrivate(s.pendingPath(), p); err != nil {
				return c, err
			}
			c = p.Config
		} else {
			if removeErr := os.Remove(s.pendingPath()); removeErr != nil {
				return c, removeErr
			}
			// Report only a discarded candidate from this registration. An
			// interrupted cleanup after a successful commit has a newer base.
			if err == nil && p.Binding == s.settingsBinding() && p.BaseRevision == c.Revision && p.Config.Revision == c.Revision+1 && len(p.AttemptID) == 32 {
				s.rolledBackAttempt = p.AttemptID
			}
		}
	}
	if c.Route != "" {
		s.opt.Route.Kind = c.Route
	}
	if c.STUN != "" {
		s.opt.STUN = saasquic.ManagedSTUN(c.STUN)
	}
	return c, nil
}

// audit.New prunes synchronously. A trial cannot shorten the last confirmed
// retention window until the management channel has authenticated.
func (s *Service) startupRetention(c saaswire.Config) time.Duration {
	if !s.trialSettings() {
		return retention(c)
	}
	old, err := s.committedSettings()
	if err != nil {
		return 365 * 24 * time.Hour
	}
	return retention(old)
}

// A watchdog may check this before activation and after a failed connection.
func (s *Service) trialSettings() bool {
	p, err := s.readPending()
	return err == nil && p.Attempted && p.Binding == s.settingsBinding()
}

// Call after authenticated management and listener readiness, before dispatch.
// A reconnect in the staging process must never confirm an untried candidate.
func (s *Service) confirmSettings() error {
	s.management.Lock()
	defer s.management.Unlock()
	p, err := s.readPending()
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !p.Attempted {
		return nil
	}
	if p.Binding != s.settingsBinding() || !reflect.DeepEqual(p.Config, s.settings) {
		return errSettings
	}
	// IPC may have changed the connector while management authenticated.
	// Serialize this final check and publication with explicit enable/disable.
	c := &s.connectorControl
	c.op.Lock()
	defer c.op.Unlock()
	if c.parent != nil && c.parent.Err() != nil {
		return c.parent.Err()
	}
	if ready, err := c.trialListener(p.Config.ConnectorPort); err != nil {
		return err
	} else if !ready {
		return errSettings
	}
	old, err := s.committedSettings()
	if err != nil {
		return err
	}
	if old.Revision == p.Config.Revision && !reflect.DeepEqual(old, p.Config) {
		return errSettings
	}
	if old.Revision != p.Config.Revision {
		if old.Revision != p.BaseRevision || old.Revision+1 != p.Config.Revision {
			return errSettings
		}
		if err := s.publishSettings(old, p.Config); err != nil {
			return err
		}
	}
	s.log.SetRetention(retention(p.Config))
	return os.Remove(s.pendingPath())
}
