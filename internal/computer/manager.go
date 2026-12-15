package computer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tzf1003/xmesh/internal/toolerr"
)

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

type operation struct {
	digest   [32]byte
	result   ActionResult
	done     chan struct{}
	previous <-chan struct{}
}

type ownedSession struct {
	Session
	userInputSerial      uint64
	foregroundRestricted bool
	background           bool
	frames               map[string]Frame
	actions              map[string]*operation
	snapshots            []string
	ctx                  context.Context
	cancel               context.CancelFunc
}

// Manager keeps authority on the target Agent, including across Gateway reconnects.
type Manager struct {
	mu          sync.Mutex
	provider    Provider
	settings    Settings
	paused      bool
	closed      bool
	serial      uint64
	tail        <-chan struct{}
	sessions    map[string]*ownedSession
	frameBudget int
	controller  string
	queue       chan struct{}
	executing   chan struct{}
	stop        chan struct{}
	done        chan struct{}
	workers     sync.WaitGroup
	authorize   func(string, string) bool
	now         func() time.Time
	// caps is the capability set of the last successful Info; capsKnown stays false until one succeeds.
	caps           []string
	capsKnown      bool
	onCapabilities func()
	// While capsKnown is false the sweep probes Info, no sooner than probeEvery after the previous attempt.
	nextProbe  time.Time
	probeEvery time.Duration
}

func New(p Provider, settings Settings) *Manager {
	m := &Manager{provider: p, settings: settings.Effective(), sessions: map[string]*ownedSession{}, frameBudget: 64 << 20, queue: make(chan struct{}, 8), executing: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}), now: time.Now, probeEvery: 5 * time.Second}
	ready := make(chan struct{})
	close(ready)
	m.tail = ready
	go m.sweep()
	return m
}

func (m *Manager) sweep() {
	defer close(m.done)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			m.mu.Lock()
			m.expireLocked()
			active := len(m.sessions) > 0 && m.settings.Enabled
			// Until one report succeeds, learn the capabilities anyway, so the agent's tool list settles
			// without waiting for a caller. A failed attempt backs off by probeEvery.
			probe := !active && !m.capsKnown && m.settings.Enabled && m.provider != nil && !m.now().Before(m.nextProbe)
			if probe {
				m.nextProbe = m.now().Add(m.probeEvery)
			}
			m.mu.Unlock()
			if active || probe {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				_, _ = m.Info(ctx)
				cancel()
			}
		}
	}
}

// Configure applies a configuration snapshot. A snapshot older than the one in effect (see Settings.Generation) was read
// before a newer file was adopted; applying it could revoke sessions that the newer configuration allowed, so it is dropped.
func (m *Manager) Configure(settings Settings) {
	m.mu.Lock()
	defer m.mu.Unlock()
	settings = settings.Effective()
	if settings.Generation < m.settings.Generation {
		return
	}
	if m.settings.Enabled && !settings.Enabled {
		m.revokeLocked("")
	}
	if !m.settings.PauseOnUserInput && settings.PauseOnUserInput {
		m.removeLocked(m.controller)
	}
	if !settings.AllowForeground {
		for id, s := range m.sessions {
			if s.foregroundRestricted {
				m.removeLocked(id)
			}
		}
	}
	if !settings.AllowBackgroundSession {
		for id, s := range m.sessions {
			if s.background {
				m.removeLocked(id)
			}
		}
	}
	m.settings = settings
}

func (m *Manager) availableLocked() error {
	if m.closed || !m.settings.Enabled {
		return toolerr.New("policy_denied", "桌面能力已关闭", "rule", "computer.disabled")
	}
	if m.provider == nil {
		return toolerr.New("desktop_unavailable", "用户桌面执行器未连接", "reason", "executor_disconnected")
	}
	return nil
}

// Listing is an agent-desktop listing as the engine wrote it. Notice marks Data as untrusted.
type Listing struct {
	Notice string          `json:"notice"`
	Data   json.RawMessage `json:"data"`
}

// Lists runs a read-only agent-desktop listing (list-apps or list-windows). Only that engine has them.
func (m *Manager) Lists(ctx context.Context, command string) (Listing, error) {
	m.mu.Lock()
	err := m.availableLocked()
	m.mu.Unlock()
	if err != nil {
		return Listing{}, err
	}
	lister, ok := m.provider.(interface {
		Lists(context.Context, string) (json.RawMessage, error)
	})
	if !ok {
		return Listing{}, toolerr.New("unsupported", "当前桌面引擎没有此列表", "tool", command)
	}
	data, err := lister.Lists(ctx, command)
	if err != nil {
		return Listing{}, err
	}
	return Listing{Notice: untrustedNotice, Data: data}, nil
}

func (m *Manager) Info(ctx context.Context) (Info, error) {
	m.mu.Lock()
	err := m.availableLocked()
	m.mu.Unlock()
	if err != nil {
		return Info{}, err
	}
	info, err := m.provider.Info(ctx)
	if err != nil {
		// Cancellation belongs to this request, including the background sweep's
		// deadline. It does not establish a lost desktop or executor identity.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Info{}, err
		}
		m.mu.Lock()
		m.revokeLocked("")
		m.mu.Unlock()
		return Info{}, err
	}
	if info.ProtocolVersion != ProtocolVersion {
		m.mu.Lock()
		m.revokeLocked("")
		m.mu.Unlock()
		return Info{}, toolerr.New("desktop_unavailable", "桌面执行器协议不兼容", "reason", "protocol_mismatch")
	}
	m.mu.Lock()
	info = backgroundPolicy(info, m.settings.AllowBackgroundSession)
	changed := !m.capsKnown || !slices.Equal(m.caps, info.Capabilities)
	m.caps, m.capsKnown = slices.Clone(info.Capabilities), true
	hook := m.onCapabilities
	for id, s := range m.sessions {
		serial := info.UserInputSerial
		if s.TargetID != "" {
			target, ok := targetOf(info, s.TargetID)
			if !ok {
				m.removeLocked(id)
				continue
			}
			serial = target.UserInputSerial
		}
		if s.Mode == "control" && m.settings.PauseOnUserInput && (!info.UserInputMonitor || s.userInputSerial != serial) {
			m.paused = true
			m.removeLocked(id)
			continue
		}
		if !info.Available || s.Epoch != info.Epoch || (s.Mode == "control" && !interactionCapable(info, s.Interaction)) {
			m.removeLocked(id)
		}
	}
	m.mu.Unlock()
	if changed && hook != nil {
		// The hook rebuilds MCP tool lists, which must not run while the manager lock is held.
		go hook()
	}
	return info, nil
}

// OnCapabilities registers fn to run, on its own goroutine, when a successful Info reports a capability
// set that differs from the previous one. The agent uses it to rebuild tool lists when refs appear or go.
func (m *Manager) OnCapabilities(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onCapabilities = fn
}

// Capabilities returns the capability set of the last successful Info, and whether a report has succeeded yet.
func (m *Manager) Capabilities() ([]string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.caps), m.capsKnown
}

// ToolListed reports whether a desktop tool belongs in tools/list. A tool is listed when the capabilities
// from the engine's last report satisfy its catalog requirement (computer.snapshot, computer.ref_read and
// computer.ref_act need
// refs). Until the engine has reported once, every tool stays listed; calls are still checked when they run.
func (m *Manager) ToolListed(tool string) bool {
	m.mu.Lock()
	caps, known := m.caps, m.capsKnown
	m.mu.Unlock()
	if !known {
		return true
	}
	for _, need := range adCatalogTable.requires(tool) {
		if !slices.Contains(caps, need) {
			return false
		}
	}
	return true
}

func desktopReady(info Info) error {
	if !info.Available {
		code := "desktop_unavailable"
		if info.State == "locked" {
			code = "desktop_locked"
		}
		if info.State == "permission_required" {
			code = "permission_required"
		}
		return toolerr.New(code, "桌面当前不可用", "reason", info.Reason, "state", info.State)
	}
	if info.Epoch == "" || info.DesktopID == "" || info.LayoutVersion == "" {
		return toolerr.New("desktop_unavailable", "执行器未提供桌面身份", "reason", "invalid_identity")
	}
	return nil
}

func inputCapable(info Info) bool {
	return slices.Contains(info.Capabilities, "pointer") && slices.Contains(info.Capabilities, "keyboard")
}

func interactionCapable(info Info, interaction string) bool {
	if interaction == "background" {
		return slices.Contains(info.Capabilities, "background:pointer") && slices.Contains(info.Capabilities, "background:keyboard")
	}
	return inputCapable(info)
}

// backgroundPolicy keeps a background (non-console) session out of the agent's reach until the local
// allow_background_session setting enables it. The executor reports what it sees; the manager decides what may be used.
func backgroundPolicy(info Info, allowed bool) Info {
	if info.Session != "background" || allowed {
		return info
	}
	info.Available = false
	info.State = "session_inactive"
	info.Reason = "background_session_disabled"
	info.Capabilities = []string{}
	info.Targets = nil
	return info
}

func targetOf(info Info, id string) (Target, bool) {
	for _, target := range info.Targets {
		if target.ID == id {
			return target, true
		}
	}
	return Target{}, false
}

func frameLayout(info Info, targetID string) string {
	if targetID == "" {
		return info.LayoutVersion
	}
	target, _ := targetOf(info, targetID)
	return target.LayoutVersion
}

func (m *Manager) ttl(seconds int) (time.Duration, error) {
	if seconds == 0 {
		seconds = m.settings.LeaseSeconds
	}
	if seconds < 10 || seconds > 600 {
		return 0, toolerr.Args("ttl_seconds")
	}
	return time.Duration(seconds) * time.Second, nil
}

func (m *Manager) Open(ctx context.Context, caller string, r OpenRequest) (Session, error) {
	if len(r.TargetID) > 128 {
		return Session{}, toolerr.Args("target_id")
	}
	if r.Mode != "observe" && r.Mode != "control" {
		return Session{}, toolerr.Args("mode")
	}
	info, err := m.Info(ctx)
	if err != nil {
		return Session{}, err
	}
	if err = desktopReady(info); err != nil {
		return Session{}, err
	}
	if r.Interaction == "" {
		r.Interaction = "foreground"
		if r.TargetID != "" || (r.Mode == "control" && info.DefaultInteraction == "background") {
			r.Interaction = "background"
		}
	}
	if r.Interaction != "foreground" && r.Interaction != "background" {
		return Session{}, toolerr.Args("interaction")
	}
	if (r.Interaction == "background") != (r.TargetID != "") {
		return Session{}, toolerr.Args("target_id")
	}
	var target Target
	if r.TargetID != "" {
		var ok bool
		target, ok = targetOf(info, r.TargetID)
		if !ok {
			return Session{}, toolerr.New("not_found", "目标窗口不存在", "name", r.TargetID)
		}
		if !slices.Contains(info.Capabilities, "background:screenshot") {
			return Session{}, toolerr.New("desktop_unavailable", "当前执行器不支持后台窗口截图", "reason", "background_unavailable")
		}
	}
	if r.Mode == "control" && r.Interaction == "foreground" && info.Session == "background" && (info.Engine == string(EngineAgentDesktop) || !inputCapable(info)) {
		return Session{}, toolerr.New("policy_denied", "后台会话只支持后台窗口控制", "rule", "computer.background_session")
	}
	if !slices.Contains(info.Capabilities, "screenshot") || (r.Mode == "control" && !interactionCapable(info, r.Interaction)) {
		return Session{}, toolerr.New("permission_required", "需要系统桌面权限", "reason", "desktop_capability_missing")
	}
	if r.DesktopID != "" && r.DesktopID != info.DesktopID {
		return Session{}, toolerr.New("not_found", "桌面不存在", "name", r.DesktopID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err = m.availableLocked(); err != nil {
		return Session{}, err
	}
	tool := "computer_observe"
	if r.Mode == "control" {
		tool = "computer_act"
	}
	if err = m.authorizedLocked(caller, tool, ""); err != nil {
		return Session{}, err
	}
	if r.Mode == "control" && r.Interaction == "foreground" && info.DefaultInteraction == "background" && !m.settings.AllowForeground {
		return Session{}, toolerr.New("policy_denied", "此设备未授权共享前台输入", "rule", "computer.foreground_disabled")
	}
	if r.Mode == "control" && m.settings.PauseOnUserInput && !info.UserInputMonitor {
		return Session{}, toolerr.New("permission_required", "当前桌面无法监测本机用户输入", "reason", "input_monitor_unavailable")
	}
	m.expireLocked()
	for id, s := range m.sessions {
		if s.Epoch != info.Epoch {
			m.removeLocked(id)
		}
	}
	if r.Mode == "control" && m.paused {
		return Session{}, toolerr.New("policy_denied", "桌面控制已暂停", "rule", "computer.paused")
	}
	if r.Mode == "control" && m.controller != "" {
		s := m.sessions[m.controller]
		return Session{}, toolerr.New("resource_busy", "桌面已有控制者", "resource", "computer:"+info.DesktopID, "held_by", s.Owner, "reason", "held", "expires_in_s", max(0, int(s.ExpiresAt.Sub(m.now()).Seconds())))
	}
	if len(m.sessions) >= m.settings.MaxSessions {
		return Session{}, toolerr.New("resource_busy", "桌面会话达到上限", "resource", "computer:sessions", "limit", m.settings.MaxSessions)
	}
	ttl, err := m.ttl(r.TTLSeconds)
	if err != nil {
		return Session{}, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &ownedSession{Session: Session{ID: "cs-" + rand.Text(), DesktopID: info.DesktopID, Epoch: info.Epoch, Mode: r.Mode, Owner: caller, ExpiresAt: m.now().Add(ttl), Interaction: r.Interaction, TargetID: r.TargetID}, frames: map[string]Frame{}, actions: map[string]*operation{}, background: info.Session == "background", ctx: ctx, cancel: cancel}
	s.userInputSerial = info.UserInputSerial
	s.foregroundRestricted = r.Mode == "control" && r.Interaction == "foreground" && info.DefaultInteraction == "background"
	if r.TargetID != "" {
		s.userInputSerial = target.UserInputSerial
	}
	if r.Mode == "control" {
		m.serial++
		s.Token = strconv.FormatUint(m.serial, 10)
		m.controller = s.ID
	}
	m.sessions[s.ID] = s
	return s.Session, nil
}

func (m *Manager) authorizedLocked(caller, tool, sessionID string) error {
	if m.authorize != nil && !m.authorize(caller, tool) {
		if sessionID != "" {
			m.removeLocked(sessionID)
		}
		return toolerr.New("policy_denied", "桌面工具授权已撤销", "rule", "computer.authorization_revoked", "tool", tool)
	}
	return nil
}

func (m *Manager) observationLocked(caller string, r SessionRequest) (*ownedSession, error) {
	s, err := m.sessionLocked(caller, r, false)
	if err != nil {
		return nil, err
	}
	if err = m.authorizedLocked(caller, "computer_observe", s.ID); err != nil {
		return nil, err
	}
	return s, nil
}

func (m *Manager) sessionLocked(caller string, r SessionRequest, control bool) (*ownedSession, error) {
	if err := m.availableLocked(); err != nil {
		return nil, err
	}
	m.expireLocked()
	s := m.sessions[r.SessionID]
	if s == nil {
		return nil, toolerr.New("session_not_found", "桌面会话不存在或已失效", "session_id", r.SessionID)
	}
	if s.Owner != caller {
		return nil, toolerr.New("not_owner", "桌面会话属于其他调用方", "session_id", s.ID, "owner", s.Owner)
	}
	if r.Epoch != s.Epoch {
		return nil, toolerr.New("conflict", "桌面会话代次已变化", "reason", "desktop_epoch")
	}
	if control {
		if err := m.authorizedLocked(caller, "computer_act", s.ID); err != nil {
			return nil, err
		}
		if m.paused {
			return nil, toolerr.New("policy_denied", "桌面控制已暂停", "rule", "computer.paused")
		}
		if s.Mode != "control" || s.Token != r.Token || m.controller != s.ID {
			return nil, toolerr.New("lease_required", "需要当前桌面的控制租约")
		}
	}
	return s, nil
}

func (m *Manager) Renew(caller string, r RenewRequest) (Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.sessionLocked(caller, r.SessionRequest, false)
	if err != nil {
		return Session{}, err
	}
	if s.Mode == "control" && r.Token != s.Token {
		return Session{}, toolerr.New("lease_required", "控制租约已失效")
	}
	tool := "computer_observe"
	if s.Mode == "control" {
		tool = "computer_act"
	}
	if err := m.authorizedLocked(caller, tool, s.ID); err != nil {
		return Session{}, err
	}
	ttl, err := m.ttl(r.TTLSeconds)
	if err != nil {
		return Session{}, err
	}
	s.ExpiresAt = m.now().Add(ttl)
	return s.Session, nil
}

func (m *Manager) Observe(ctx context.Context, caller string, r ObserveRequest) (Frame, error) {
	if r.MaxWidth < 0 || r.MaxWidth > 8192 {
		return Frame{}, toolerr.Args("max_width")
	}
	if r.Region != nil && (r.Region.X < 0 || r.Region.Y < 0 || r.Region.Width < 1 || r.Region.Height < 1) {
		return Frame{}, toolerr.Args("region")
	}
	m.mu.Lock()
	s, err := m.observationLocked(caller, r.SessionRequest)
	m.mu.Unlock()
	if err != nil {
		return Frame{}, err
	}
	info, err := m.Info(ctx)
	if err != nil {
		return Frame{}, err
	}
	if err = desktopReady(info); err != nil {
		m.invalidate(s.ID)
		return Frame{}, err
	}
	if info.Epoch != s.Epoch {
		m.invalidate(s.ID)
		return Frame{}, toolerr.New("conflict", "桌面会话已重建", "reason", "desktop_epoch")
	}
	if r.TargetID != "" && r.TargetID != s.TargetID {
		return Frame{}, toolerr.Args("target_id")
	}
	if s.TargetID != "" && r.DisplayID != "" {
		return Frame{}, toolerr.Args("display_id")
	}
	r.TargetID = s.TargetID
	m.mu.Lock()
	_, err = m.observationLocked(caller, r.SessionRequest)
	m.mu.Unlock()
	if err != nil {
		return Frame{}, err
	}
	if err = ctx.Err(); err != nil {
		return Frame{}, err
	}
	f, err := m.provider.Capture(ctx, r.CaptureRequest)
	if err != nil {
		return Frame{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err = m.observationLocked(caller, r.SessionRequest); err != nil {
		return Frame{}, err
	}
	if err = ctx.Err(); err != nil {
		return Frame{}, err
	}
	if f.Epoch != s.Epoch || f.TargetID != s.TargetID || f.LayoutVersion != frameLayout(info, s.TargetID) {
		return Frame{}, toolerr.New("conflict", "采集期间桌面布局已变化", "reason", "layout_changed")
	}
	if len(f.Image) == 0 || len(f.Image) > m.settings.MaxImageBytes {
		return Frame{}, toolerr.New("too_large", "桌面图像大小无效", "size", len(f.Image), "limit", m.settings.MaxImageBytes)
	}
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(f.Image))
	if err != nil || (kind != "png" && kind != "jpeg") || cfg.Width != f.Width || cfg.Height != f.Height || f.Width < 1 || f.Height < 1 || f.Width > 8192 || f.Height > 8192 || f.Region.Width < 1 || f.Region.Height < 1 {
		return Frame{}, toolerr.New("desktop_unavailable", "执行器返回的截图无效", "reason", "invalid_frame")
	}
	f.ID = "f-" + rand.Text()
	f.CapturedAt = m.now()
	f.CoordinateSpace = "image_pixels"
	f.MIMEType = "image/" + kind
	if len(s.frames) >= 4 {
		oldest := ""
		var at time.Time
		for id, v := range s.frames {
			if oldest == "" || v.CapturedAt.Before(at) {
				oldest, at = id, v.CapturedAt
			}
		}
		delete(s.frames, oldest)
	}
	s.frames[f.ID] = f
	m.trimFramesLocked()
	return f, nil
}

// All desktop sessions share a memory budget in addition to the four-frame
// per-session bound. Action records keep metadata and reference this cache.
func (m *Manager) trimFramesLocked() {
	for {
		size := 0
		var oldestSession *ownedSession
		oldestID := ""
		var oldest time.Time
		for _, session := range m.sessions {
			for id, frame := range session.frames {
				size += len(frame.Image)
				if oldestSession == nil || frame.CapturedAt.Before(oldest) {
					oldestSession, oldestID, oldest = session, id, frame.CapturedAt
				}
			}
		}
		if size <= m.frameBudget || oldestSession == nil {
			return
		}
		delete(oldestSession.frames, oldestID)
	}
}

func validActions(actions []Action) error {
	if len(actions) < 1 || len(actions) > 8 {
		return toolerr.Args("actions")
	}
	budget := 0
	for _, a := range actions {
		if a.DurationMS < 0 || a.DurationMS > 2000 || a.Clicks < 0 || a.Clicks > 3 || len(a.Text) > 65536 || !utf8.ValidString(a.Text) || len(a.Keys) > 8 {
			return toolerr.Args("actions")
		}
		budget += a.DurationMS
		if a.Type != "text" && a.Text != "" {
			return toolerr.Args("actions.text")
		}
		if a.Type != "key" && len(a.Keys) > 0 {
			return toolerr.Args("actions.keys")
		}
		if a.Type != "click" && a.Type != "drag" && a.Button != "" {
			return toolerr.Args("actions.button")
		}
		if a.Type != "click" && a.Clicks != 0 {
			return toolerr.Args("actions.clicks")
		}
		if a.Type != "scroll" && (a.DeltaX != 0 || a.DeltaY != 0) {
			return toolerr.Args("actions.scroll")
		}
		if a.Type != "drag" && a.Type != "wait" && a.DurationMS != 0 {
			return toolerr.Args("actions.duration_ms")
		}
		if a.Type != "move" && a.Type != "click" && a.Type != "drag" && a.Type != "scroll" && (a.X != nil || a.Y != nil) {
			return toolerr.Args("actions.coordinates")
		}
		if a.Type != "drag" && (a.ToX != nil || a.ToY != nil) {
			return toolerr.Args("actions.to_coordinates")
		}
		switch a.Type {
		case "move", "click", "drag", "scroll":
			if a.Type == "scroll" && a.DeltaX == 0 && a.DeltaY == 0 {
				return toolerr.Args("actions.scroll")
			}
			if a.X == nil || a.Y == nil {
				return toolerr.Args("actions.coordinates")
			}
			if a.Type == "drag" && (a.ToX == nil || a.ToY == nil) {
				return toolerr.Args("actions.to_coordinates")
			}
			if a.Button != "" && a.Button != "left" && a.Button != "middle" && a.Button != "right" {
				return toolerr.Args("actions.button")
			}
			if a.DeltaX < -10000 || a.DeltaX > 10000 || a.DeltaY < -10000 || a.DeltaY > 10000 {
				return toolerr.Args("actions.scroll")
			}
		case "key":
			if len(a.Keys) == 0 {
				return toolerr.Args("actions.keys")
			}
			for _, k := range a.Keys {
				if len(k) == 0 || len(k) > 32 || strings.ContainsAny(k, "\x00\r\n") {
					return toolerr.Args("actions.keys")
				}
			}
		case "text":
			if a.Text == "" || strings.ContainsRune(a.Text, 0) {
				return toolerr.Args("actions.text")
			}
		case "wait":
			if a.DurationMS == 0 {
				return toolerr.Args("actions.duration_ms")
			}
		default:
			return toolerr.Args("actions.type")
		}
	}
	if budget > 4000 {
		return toolerr.Args("actions.duration_ms")
	}
	return nil
}

func (m *Manager) Act(ctx context.Context, caller string, r ActRequest) (ActionResult, error) {
	if len(r.ActionID) < 1 || len(r.ActionID) > 128 {
		return ActionResult{}, toolerr.Args("action_id")
	}
	if err := validActions(r.Actions); err != nil {
		return ActionResult{}, err
	}
	raw, _ := json.Marshal(r)
	digest := sha256.Sum256(raw)
	m.mu.Lock()
	s, err := m.sessionLocked(caller, r.SessionRequest, true)
	if err != nil {
		m.mu.Unlock()
		return ActionResult{}, err
	}
	if op := s.actions[r.ActionID]; op != nil {
		if op.digest != digest {
			m.mu.Unlock()
			return ActionResult{}, toolerr.New("conflict", "动作 ID 已用于其他参数", "reason", "action_id_reused")
		}
		m.mu.Unlock()
		return m.wait(ctx, s, op)
	}
	if len(s.actions) >= 128 {
		m.mu.Unlock()
		return ActionResult{}, toolerr.New("resource_busy", "动作缓存达到上限，请创建新会话", "resource", "computer:actions")
	}
	var frame *Frame
	for _, a := range r.Actions {
		if a.X != nil || a.Type == "click" || a.Type == "drag" || a.Type == "scroll" {
			f, ok := s.frames[r.FrameID]
			if !ok || m.now().Sub(f.CapturedAt) > 60*time.Second {
				m.mu.Unlock()
				return ActionResult{}, toolerr.New("conflict", "需要当前会话的新截图", "reason", "stale_frame")
			}
			if *a.X < 0 || *a.X >= f.Width || *a.Y < 0 || *a.Y >= f.Height || (a.ToX != nil && (*a.ToX < 0 || *a.ToX >= f.Width || *a.ToY < 0 || *a.ToY >= f.Height)) {
				m.mu.Unlock()
				return ActionResult{}, toolerr.Args("actions.coordinates")
			}
			frame = &f
		}
	}
	select {
	case m.queue <- struct{}{}:
	default:
		m.mu.Unlock()
		return ActionResult{}, toolerr.New("resource_busy", "桌面动作队列已满", "resource", "computer:queue")
	}
	op := &operation{digest: digest, result: ActionResult{ActionID: r.ActionID, State: "accepted"}, done: make(chan struct{}), previous: m.tail}
	m.tail = op.done
	s.actions[r.ActionID] = op
	m.workers.Add(1)
	go m.execute(s, op, r, frame)
	m.mu.Unlock()
	return m.wait(ctx, s, op)
}

func (m *Manager) wait(ctx context.Context, s *ownedSession, op *operation) (ActionResult, error) {
	select {
	case <-op.done:
	case <-ctx.Done():
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.materializeLocked(s, op.result)
}

func (m *Manager) execute(s *ownedSession, op *operation, r ActRequest, frame *Frame) {
	defer m.workers.Done()
	defer func() { <-m.queue }()
	result := ActionResult{ActionID: r.ActionID, State: "failed"}
	defer func() {
		m.mu.Lock()
		if result.Frame != nil {
			f := *result.Frame
			f.Image = nil
			result.Frame = &f
		}
		op.result = result
		close(op.done)
		m.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	select {
	case <-op.previous:
	case <-ctx.Done():
		result.Error = "cancelled"
		return
	}
	select {
	case m.executing <- struct{}{}:
		defer func() { <-m.executing }()
	case <-ctx.Done():
		result.Error = "cancelled"
		return
	}
	m.mu.Lock()
	_, err := m.sessionLocked(s.Owner, r.SessionRequest, true)
	m.mu.Unlock()
	if err != nil {
		result.Error = errorCode(err)
		return
	}
	info, err := m.Info(ctx)
	if err == nil {
		err = desktopReady(info)
	}
	if err != nil {
		result.Error = errorCode(err)
		m.invalidate(s.ID)
		return
	}
	if info.Epoch != s.Epoch || (frame != nil && frameLayout(info, s.TargetID) != frame.LayoutVersion) {
		result.Error = "stale_frame"
		return
	}
	if err = ctx.Err(); err != nil {
		result.Error = "cancelled"
		return
	}
	execution := Execution{Epoch: s.Epoch, Token: s.Token, ActionID: r.ActionID, Frame: frame, Actions: r.Actions}
	if s.Interaction == "background" {
		execution.Interaction = s.Interaction
		execution.TargetID = s.TargetID
	}
	m.mu.Lock()
	// Info can wait for the native executor while the caller's tool policy
	// changes. Check the live session again at the dispatch boundary.
	_, err = m.sessionLocked(s.Owner, r.SessionRequest, true)
	if err != nil {
		m.mu.Unlock()
		result.Error = errorCode(err)
		return
	}
	if m.settings.PauseOnUserInput {
		serial := s.userInputSerial
		execution.UserInputSerial = &serial
	}
	m.mu.Unlock()
	result, err = m.provider.Execute(ctx, execution)
	result.ActionID = r.ActionID
	if err != nil {
		// Native error cleanup fences this token. Retire the manager's matching
		// session too so a fresh controller can acquire usable authority.
		m.invalidate(s.ID)
	}
	if result.Error == "human_intervention" {
		m.Pause(true)
	}
	if err != nil || (result.State != "executed" && result.State != "failed" && result.State != "unknown") {
		result.State = "unknown"
		result.Error = "execution_unknown"
	}
	if result.Executed < 0 || result.Executed > len(r.Actions) {
		result.State = "unknown"
		result.Error = "invalid_execution_result"
		result.Executed = 0
	}
	if result.State == "executed" && result.Executed != len(r.Actions) {
		result.State = "unknown"
		result.Error = "incomplete_execution"
	}
	if result.State == "executed" && r.ObserveAfter {
		f, e := m.Observe(ctx, s.Owner, ObserveRequest{SessionRequest: r.SessionRequest, CaptureRequest: CaptureRequest{DisplayID: displayOf(frame)}})
		if e == nil {
			result.Frame = &f
		} else {
			result.Error = "observation_failed"
		}
	}
}

func displayOf(f *Frame) string {
	if f != nil {
		return f.DisplayID
	}
	return ""
}
func errorCode(err error) string {
	var e *toolerr.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return "desktop_unavailable"
}

func (m *Manager) ActionStatus(caller string, r StatusRequest) (ActionResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.sessionLocked(caller, r.SessionRequest, false)
	if err != nil {
		return ActionResult{}, err
	}
	op := s.actions[r.ActionID]
	if op == nil {
		return ActionResult{}, toolerr.New("not_found", "动作不存在", "name", r.ActionID)
	}
	return m.materializeLocked(s, op.result)
}

// Cached actions retain only frame metadata; the bounded frame cache owns image bytes.
func (m *Manager) materializeLocked(s *ownedSession, r ActionResult) (ActionResult, error) {
	if r.Frame != nil {
		if _, err := m.observationLocked(s.Owner, SessionRequest{SessionID: s.ID, Epoch: s.Epoch, Token: s.Token}); err != nil {
			return ActionResult{}, err
		}
		f := *r.Frame
		f.Image = nil
		if cached, ok := s.frames[f.ID]; ok {
			f.Image = cached.Image
		}
		r.Frame = &f
	}
	return r, nil
}

func (m *Manager) CloseSession(caller string, r SessionRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.sessionLocked(caller, r, false)
	if err != nil {
		return err
	}
	if s.Mode == "control" && s.Token != r.Token {
		return toolerr.New("lease_required", "控制租约已失效")
	}
	m.removeLocked(s.ID)
	return nil
}

func (m *Manager) Sessions(caller string) []Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked()
	out := []Session{}
	for _, s := range m.sessions {
		if caller == "" || s.Owner == caller {
			out = append(out, s.Session)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (m *Manager) invalidate(id string) { m.mu.Lock(); defer m.mu.Unlock(); m.removeLocked(id) }

func (m *Manager) removeLocked(id string) {
	s := m.sessions[id]
	if s == nil {
		return
	}
	s.cancel()
	delete(m.sessions, id)
	if m.controller == id {
		m.controller = ""
		// Cancellation fences queued work immediately. Input cleanup is asynchronous and must
		// not hold the authority mutex while a provider waits for a running native action.
		m.workers.Add(1)
		go func() {
			defer m.workers.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = m.provider.Release(ctx, Execution{Epoch: s.Epoch, Token: s.Token})
		}()
	}
}

func (m *Manager) expireLocked() {
	for id, s := range m.sessions {
		if !s.ExpiresAt.After(m.now()) {
			m.removeLocked(id)
		}
	}
}
func (m *Manager) revokeLocked(caller string) {
	for id, s := range m.sessions {
		if caller == "" || s.Owner == caller {
			m.removeLocked(id)
		}
	}
}
func (m *Manager) Disconnect(caller string) { m.mu.Lock(); defer m.mu.Unlock(); m.revokeLocked(caller) }
func (m *Manager) Revoke(id string)         { m.mu.Lock(); defer m.mu.Unlock(); m.removeLocked(id) }
func (m *Manager) Pause(paused bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.paused = paused
	if paused {
		m.removeLocked(m.controller)
	}
}

func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	close(m.stop)
	m.revokeLocked("")
	m.mu.Unlock()
	<-m.done
	m.workers.Wait()
	if m.provider != nil {
		return m.provider.Close()
	}
	return nil
}

func (m *Manager) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fmt.Sprintf("computer(enabled=%t paused=%t sessions=%d)", m.settings.Enabled, m.paused, len(m.sessions))
}

func refsReady(info Info, s *ownedSession) error {
	if !slices.Contains(info.Capabilities, "refs") {
		return toolerr.New("conflict", "当前桌面引擎不支持元素 ref", "reason", "refs_unsupported")
	}
	if s.TargetID != "" {
		return toolerr.New("conflict", "绑定窗口目标的后台会话不支持元素 ref，请使用前台会话", "reason", "refs_unsupported_for_target")
	}
	return nil
}

// Snapshot reads the accessibility tree through the engine. Refs in the result are
// valid only for this session and desktop epoch.
func (m *Manager) Snapshot(ctx context.Context, caller string, r SnapshotRequest) (Snapshot, error) {
	if err := validSnapshotQuery(r.SnapshotQuery); err != nil {
		return Snapshot{}, err
	}
	m.mu.Lock()
	s, err := m.observationLocked(caller, r.SessionRequest)
	if err == nil {
		err = m.authorizedLocked(caller, "computer_snapshot", s.ID)
	}
	m.mu.Unlock()
	if err != nil {
		return Snapshot{}, err
	}
	info, err := m.Info(ctx)
	if err == nil {
		err = desktopReady(info)
	}
	if err != nil {
		return Snapshot{}, err
	}
	if info.Epoch != s.Epoch {
		m.invalidate(s.ID)
		return Snapshot{}, toolerr.New("conflict", "桌面会话已重建", "reason", "desktop_epoch")
	}
	if err = refsReady(info, s); err != nil {
		return Snapshot{}, err
	}
	if root := r.Root; root != "" {
		// A drill-down root must come from a snapshot this session took.
		m.mu.Lock()
		owned := false
		if g := refPattern.FindStringSubmatch(root); g != nil {
			owned = slices.Contains(s.snapshots, g[1])
		}
		m.mu.Unlock()
		if !owned {
			return Snapshot{}, toolerr.New("conflict", "需要当前会话的新快照", "reason", "stale_ref")
		}
	}
	rp, ok := m.provider.(RefProvider)
	if !ok {
		return Snapshot{}, toolerr.New("conflict", "当前桌面引擎不支持元素 ref", "reason", "refs_unsupported")
	}
	snap, err := rp.Snapshot(ctx, r.SnapshotQuery)
	if err != nil {
		return Snapshot{}, err
	}
	if !snapshotPattern.MatchString(snap.SnapshotID) {
		return Snapshot{}, toolerr.New("desktop_unavailable", "引擎返回的快照无效", "reason", "invalid_snapshot")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err = m.observationLocked(caller, r.SessionRequest); err != nil {
		return Snapshot{}, err
	}
	if err = m.authorizedLocked(caller, "computer_snapshot", s.ID); err != nil {
		return Snapshot{}, err
	}
	// A re-obtained ID (for example a root drill-down) becomes the most recent.
	if i := slices.Index(s.snapshots, snap.SnapshotID); i >= 0 {
		s.snapshots = slices.Delete(s.snapshots, i, i+1)
	} else if len(s.snapshots) >= 16 {
		s.snapshots = s.snapshots[1:]
	}
	s.snapshots = append(s.snapshots, snap.SnapshotID)
	snap.Epoch, snap.Notice = s.Epoch, untrustedNotice
	return snap, nil
}

// RefAct performs one element action. It shares the controller lease, the global
// action queue, idempotency cache and unknown-state rules with Act.
func (m *Manager) RefAct(ctx context.Context, caller string, r RefActRequest) (ActionResult, error) {
	if err := validRefAct(&r); err != nil {
		return ActionResult{}, err
	}
	raw, _ := json.Marshal(r)
	digest := sha256.Sum256(raw)
	m.mu.Lock()
	s, err := m.refSessionLocked(caller, r.SessionRequest)
	if err != nil {
		m.mu.Unlock()
		return ActionResult{}, err
	}
	if op := s.actions[r.ActionID]; op != nil {
		if op.digest != digest {
			m.mu.Unlock()
			return ActionResult{}, toolerr.New("conflict", "动作 ID 已用于其他参数", "reason", "action_id_reused")
		}
		m.mu.Unlock()
		return m.wait(ctx, s, op)
	}
	if len(s.actions) >= 128 {
		m.mu.Unlock()
		return ActionResult{}, toolerr.New("resource_busy", "动作缓存达到上限，请创建新会话", "resource", "computer:actions")
	}
	if s.TargetID != "" {
		m.mu.Unlock()
		return ActionResult{}, toolerr.New("conflict", "绑定窗口目标的后台会话不支持元素 ref，请使用前台会话", "reason", "refs_unsupported_for_target")
	}
	if !slices.Contains(s.snapshots, r.SnapshotID) {
		m.mu.Unlock()
		// An engine without refs can never have issued a snapshot: say so rather than stale_ref.
		if info, err := m.Info(ctx); err == nil {
			if err = refsReady(info, s); err != nil {
				return ActionResult{}, err
			}
		}
		return ActionResult{}, toolerr.New("conflict", "需要当前会话的新快照", "reason", "stale_ref")
	}
	select {
	case m.queue <- struct{}{}:
	default:
		m.mu.Unlock()
		return ActionResult{}, toolerr.New("resource_busy", "桌面动作队列已满", "resource", "computer:queue")
	}
	op := &operation{digest: digest, result: ActionResult{ActionID: r.ActionID, State: "accepted"}, done: make(chan struct{}), previous: m.tail}
	m.tail = op.done
	s.actions[r.ActionID] = op
	m.workers.Add(1)
	go m.executeRef(s, op, r)
	m.mu.Unlock()
	return m.wait(ctx, s, op)
}

func (m *Manager) executeRef(s *ownedSession, op *operation, r RefActRequest) {
	defer m.workers.Done()
	defer func() { <-m.queue }()
	result := ActionResult{ActionID: r.ActionID, State: "failed"}
	defer func() {
		m.mu.Lock()
		op.result = result
		close(op.done)
		m.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	select {
	case <-op.previous:
	case <-ctx.Done():
		result.Error = "cancelled"
		return
	}
	select {
	case m.executing <- struct{}{}:
		defer func() { <-m.executing }()
	case <-ctx.Done():
		result.Error = "cancelled"
		return
	}
	m.mu.Lock()
	_, err := m.refSessionLocked(s.Owner, r.SessionRequest)
	m.mu.Unlock()
	if err != nil {
		result.Error = errorCode(err)
		return
	}
	info, err := m.Info(ctx)
	if err == nil {
		err = desktopReady(info)
	}
	if err == nil && info.Epoch != s.Epoch {
		result.Error = "stale_ref"
		return
	}
	if err == nil {
		err = refsReady(info, s)
	}
	if err != nil {
		result.Error = errorCode(err)
		if errorCode(err) != "conflict" {
			m.invalidate(s.ID)
		}
		return
	}
	rp, ok := m.provider.(RefProvider)
	if !ok {
		result.Error = "refs_unsupported"
		return
	}
	m.mu.Lock()
	_, err = m.refSessionLocked(s.Owner, r.SessionRequest)
	m.mu.Unlock()
	if err != nil {
		result.Error = errorCode(err)
		return
	}
	result, err = rp.RefAct(ctx, RefExecution{Epoch: s.Epoch, Token: s.Token, ActionID: r.ActionID, SnapshotID: r.SnapshotID, Ref: r.Ref, Op: r.Op, Text: r.Text, Direction: r.Direction, Amount: r.Amount})
	result.ActionID = r.ActionID
	if err != nil {
		m.invalidate(s.ID)
		result.State, result.Error, result.Executed = "unknown", "execution_unknown", 0
		return
	}
	if result.State != "executed" && result.State != "failed" && result.State != "unknown" {
		result.State, result.Error = "unknown", "execution_unknown"
	}
	if result.Executed < 0 || result.Executed > 1 || (result.State == "executed" && result.Executed != 1) {
		result.State, result.Error, result.Executed = "unknown", "invalid_execution_result", 0
	}
}

// RefRead reads one property of one element ref. It is observation only: the session must own the snapshot, the
// caller needs the computer.ref_read authorization, and no lease or action queue is involved.
func (m *Manager) RefRead(ctx context.Context, caller string, r RefReadRequest) (RefReadResult, error) {
	if err := validRefRead(r.SnapshotID, r.Ref, r.Op, r.Property); err != nil {
		return RefReadResult{}, err
	}
	m.mu.Lock()
	s, err := m.observationLocked(caller, r.SessionRequest)
	if err == nil {
		err = m.authorizedLocked(caller, "computer_ref_read", s.ID)
	}
	m.mu.Unlock()
	if err != nil {
		return RefReadResult{}, err
	}
	info, err := m.Info(ctx)
	if err == nil {
		err = desktopReady(info)
	}
	if err != nil {
		return RefReadResult{}, err
	}
	if info.Epoch != s.Epoch {
		m.invalidate(s.ID)
		return RefReadResult{}, toolerr.New("conflict", "桌面会话已重建", "reason", "desktop_epoch")
	}
	if err = refsReady(info, s); err != nil {
		return RefReadResult{}, err
	}
	rp, ok := m.provider.(RefProvider)
	if !ok {
		return RefReadResult{}, toolerr.New("conflict", "当前桌面引擎不支持元素 ref", "reason", "refs_unsupported")
	}
	m.mu.Lock()
	owned := slices.Contains(s.snapshots, r.SnapshotID)
	m.mu.Unlock()
	if !owned {
		return RefReadResult{}, toolerr.New("conflict", "需要当前会话的新快照", "reason", "stale_ref")
	}
	res, err := rp.RefRead(ctx, RefReadExecution{SnapshotID: r.SnapshotID, Ref: r.Ref, Op: r.Op, Property: r.Property})
	if err != nil {
		return RefReadResult{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Authority is checked again after the read, so a revocation during the call returns no value.
	if _, err = m.observationLocked(caller, r.SessionRequest); err != nil {
		return RefReadResult{}, err
	}
	if err = m.authorizedLocked(caller, "computer_ref_read", s.ID); err != nil {
		return RefReadResult{}, err
	}
	return res, nil
}

// refSessionLocked is the control-session check plus the independently
// configurable computer_ref_act authorization, so revoking that tool also stops
// actions that were already accepted and queued.
func (m *Manager) refSessionLocked(caller string, r SessionRequest) (*ownedSession, error) {
	s, err := m.sessionLocked(caller, r, true)
	if err != nil {
		return nil, err
	}
	if err = m.authorizedLocked(caller, "computer_ref_act", s.ID); err != nil {
		return nil, err
	}
	return s, nil
}
