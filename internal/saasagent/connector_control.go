package saasagent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saaslink"
	"github.com/tzf1003/xmesh/internal/saaslogin"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Only the control lock serializes lifecycle changes. The worker publishes
// snapshots independently so waiting for its shutdown never blocks a reader.
type connectorControl struct {
	changes  chan struct{}
	op       sync.Mutex
	parent   context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	diagnose chan chan struct{}
	mu       sync.RWMutex
	status   saaswire.ConnectorStatus
	listener *localListener
}
type ConnectorStatus struct {
	saaswire.ConnectorStatus
	saaslink.Metrics
}

func (s *Service) connectorChanges() <-chan struct{} { return s.connectorControl.changes }

// Coalesce notifications while the control stream is reconnecting. Readers
// always fetch the latest snapshot instead of replaying old consent URLs.
func (c *connectorControl) notify() {
	select {
	case c.changes <- struct{}{}:
	default:
	}
}

func (c *connectorControl) publish(st saaswire.ConnectorStatus, l *localListener) {
	c.mu.Lock()
	c.status, c.listener = st, l
	c.mu.Unlock()
	c.notify()
}
func (s *Service) snapshot() ConnectorStatus {
	c := &s.connectorControl
	c.mu.RLock()
	defer c.mu.RUnlock()
	v := ConnectorStatus{ConnectorStatus: c.status}
	if v.State == "" {
		v.State = "disabled"
	}
	if c.listener != nil {
		v.Metrics = c.listener.monitor.Status()
		if v.Trace == "" && (v.Path == "relay" || v.Path == "https") {
			v.Path = ""
		}
		control := s.path.Status()
		v.Reconnects = control.Reconnects
		if control.Path == "offline" || control.Path == "connecting" || v.Error != "" {
			v.Path = "offline"
			v.PathStats = saaslink.PathStats{}
		}
	}
	return v
}
func (s *Service) connectorStatus() any { return s.snapshot() }

// During a trial the worker can still be retrying its first platform probe.
// A successful bind must belong to this worker and match the requested port.
func (c *connectorControl) trialListener(port int) (bool, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.status.Enabled {
		return true, nil
	}
	if l := c.listener; l != nil && c.status.Running {
		select {
		case <-l.done:
			return false, errors.New("连接器监听已关闭")
		default:
		}
		if port != 0 && l.url != fmt.Sprintf("http://127.0.0.1:%d/mcp", port) {
			return false, errors.New("连接器监听端口与配置不符")
		}
		return true, nil
	}
	if c.status.State == "starting" || c.status.State == "authorizing" || c.status.Error == "platform_unavailable" || c.status.Error == "keyring_unavailable" {
		return false, nil
	}
	return false, errors.New("连接器启动失败")
}

// Wait before opening the management channel. The trial watchdog bounds
// retries, and IPC can still diagnose or disable the connector.
func (c *connectorControl) waitTrialListener(ctx context.Context, port int) error {
	for {
		ready, err := c.trialListener(port)
		if ready || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.changes:
		}
	}
}

type connectorPreference struct {
	Server  string `json:"server"`
	Device  string `json:"device"`
	Pin     string `json:"pin"`
	Enabled bool   `json:"enabled"`
}

func (s *Service) preference(enabled bool) connectorPreference {
	b := s.opt.Binding
	return connectorPreference{b.Server, b.DeviceID, b.FP, enabled}
}
func (s *Service) connectorPath() string { return filepath.Join(s.root, "connector-enabled.json") }
func (s *Service) startConnectorControl(ctx context.Context) func() {
	c := &s.connectorControl
	c.parent = ctx
	c.changes = make(chan struct{}, 1)
	os.Remove(filepath.Join(s.opt.State, "connector.json"))
	data, err := os.ReadFile(s.connectorPath())
	var pref connectorPreference
	switch {
	case os.IsNotExist(err):
		pref = s.preference(s.opt.LegacyConnector || s.opt.Login != nil)
	case err != nil || !saaswire.Decode(data, &pref) || pref != s.preference(pref.Enabled):
		pref = connectorPreference{}
		c.publish(saaswire.ConnectorStatus{State: "error", Error: "invalid_settings"}, nil)
	}
	if pref.Enabled {
		s.startConnector(false)
	}
	stop, err := saasdaemon.StartIPC(ctx, s.opt.State, func(ctx context.Context, cmd saaswire.Command) (any, string) {
		if cmd.Action == "connector.status" {
			// Local switch confirmation must come from the live Agent. The
			// optional MCP listener can be disabled while management is online.
			path := s.path.Status().Path
			return struct {
				ConnectorStatus
				ManagementOnline bool `json:"management_online"`
			}{s.snapshot(), path == "relay" || path == "https"}, ""
		}
		return s.dispatch(ctx, cmd)
	})
	if err != nil {
		s.logMessage("error", "本机 IPC 启动失败，请检查状态目录权限和回环网络。")
		stop = func() {}
	}
	return func() { stop(); c.op.Lock(); defer c.op.Unlock(); c.stop() }
}
func (c *connectorControl) stop() {
	if c.cancel != nil {
		c.cancel()
		<-c.done
		c.cancel = nil
		c.diagnose = nil
	}
}
func (s *Service) manageConnector(ctx context.Context, cmd saaswire.Command) (any, string) {
	if saaswire.ParseConnector(cmd) == nil {
		return nil, "invalid_request"
	}
	if cmd.Action == "connector.status" {
		return s.connectorStatus(), ""
	}
	c := &s.connectorControl
	c.op.Lock()
	defer c.op.Unlock()
	if ctx.Err() != nil || c.parent == nil || c.parent.Err() != nil {
		return nil, "connector_unavailable"
	}
	st := s.snapshot()
	switch cmd.Action {
	case "connector.disable":
		c.stop()
		if WritePrivate(s.connectorPath(), s.preference(false)) != nil {
			c.publish(saaswire.ConnectorStatus{State: "error", Error: "save_failed"}, nil)
			return nil, "connector_failed"
		}
		c.publish(saaswire.ConnectorStatus{State: "disabled"}, nil)
	case "connector.diagnose":
		if c.diagnose != nil && (st.Running || st.State == "error") {
			done := make(chan struct{})
			select {
			case c.diagnose <- done:
				select {
				case <-done:
				case <-ctx.Done():
				case <-c.done:
				}
			case <-ctx.Done():
			case <-c.done:
			}
		}
	default:
		if st.State == "authorizing" || st.State == "starting" || cmd.Action == "connector.enable" && st.Running {
			return st, ""
		}
		c.stop()
		first := s.startConnector(true)
		select {
		case <-first:
		case <-ctx.Done():
		case <-time.After(8 * time.Second):
		}
	}
	return s.connectorStatus(), ""
}

// Login services can start before the desktop unlocks its keyring. Retry a
// storage error only. Missing, invalid or revoked grants need user action.
func (c *connectorControl) restore(ctx context.Context, load func() (*saaslogin.Session, error)) (*saaslogin.Session, error) {
	var reply chan struct{}
	defer func() {
		if reply != nil {
			close(reply)
		}
	}()
	for delay := 2 * time.Second; ; delay = min(2*delay, time.Minute) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		session, err := load()
		if !errors.Is(err, saaslogin.ErrStorageUnavailable) {
			if err == nil && delay > 2*time.Second {
				c.publish(saaswire.ConnectorStatus{Enabled: true, State: "starting"}, nil)
			}
			return session, err
		}
		c.publish(saaswire.ConnectorStatus{Enabled: true, State: "error", Error: "keyring_unavailable"}, nil)
		if reply != nil {
			close(reply)
			reply = nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		case reply = <-c.diagnose:
		}
	}
}

func (s *Service) startConnector(authorize bool) <-chan struct{} {
	c := &s.connectorControl
	ctx, cancel := context.WithCancel(c.parent)
	c.cancel = cancel
	c.done = make(chan struct{})
	c.diagnose = make(chan chan struct{})
	st := saaswire.ConnectorStatus{Enabled: true, State: "starting"}
	c.publish(st, nil)
	first := make(chan struct{})
	ready := sync.OnceFunc(func() { close(first) })
	go func() {
		defer close(c.done)
		defer cancel()
		defer ready()
		b := s.opt.Binding
		login := s.opt.Login
		fail := func(code string) { st.State = "error"; st.Error = code; c.publish(st, nil) }
		expired := func() {
			c.publish(saaswire.ConnectorStatus{Enabled: true, State: "expired", Error: "authorization_required"}, nil)
		}
		if authorize {
			pending, err := saaslogin.BeginCloud(ctx, b, s.network.ID)
			if err != nil {
				fail("authorization_failed")
				return
			}
			c.publish(saaswire.ConnectorStatus{Enabled: true, State: "authorizing", AuthorizationURL: pending.URL, ExpiresAt: &pending.ExpiresAt}, nil)
			ready()
			session, err := pending.Wait(ctx)
			if err != nil {
				if errors.Is(err, saaslogin.ErrLoginRequired) || errors.Is(err, context.DeadlineExceeded) {
					expired()
				} else if errors.Is(err, saaslogin.ErrStorageUnavailable) {
					fail("authorization_storage_failed")
				} else {
					fail("authorization_failed")
				}
				return
			}
			login = session
		} else if login == nil {
			session, err := c.restore(ctx, func() (*saaslogin.Session, error) {
				return saaslogin.Restore(b.Server, b.TenantID)
			})
			if errors.Is(err, saaslogin.ErrLoginRequired) {
				expired()
				return
			}
			if err != nil {
				fail("invalid_credentials")
				return
			}
			login = session
		}
		// Consent survives a failed first probe or bind. Explicit disable
		// drains this worker before replacing the preference.
		if WritePrivate(s.connectorPath(), s.preference(true)) != nil {
			fail("save_failed")
			return
		}
		if authorize {
			c.publish(st, nil)
		}
		var l *localListener
		var closed <-chan struct{}
		defer func() {
			if l != nil {
				l.stop()
			}
		}()
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		var reply chan struct{}
		for ctx.Err() == nil {
			check, stop := context.WithTimeout(ctx, 10*time.Second)
			token, err := login.Token(check)
			if err == nil {
				_, err = s.network.Devices(check, token)
			}
			stop()
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, saaslogin.ErrLoginRequired) || errors.Is(err, saaswire.ErrTicket) {
				expired()
				return
			}
			if err != nil {
				st.State = "error"
				st.Error = "platform_unavailable"
			} else {
				st.Authorized = true
				if l == nil {
					l, err = s.listen(ctx, login)
					if err != nil {
						if st.Error != "listen_failed" && (errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, syscall.Errno(10048))) {
							s.logMessage("error", "连接器端口已被占用，请检查本机端口配置。")
						}
						st.State, st.Error = "error", "listen_failed"
					} else {
						closed = l.done
					}
				}
				if l != nil {
					st.State = "ready"
					st.Running = true
					st.Error = ""
				}
			}
			c.publish(st, l)
			ready()
			if reply != nil {
				close(reply)
				reply = nil
			}
			select {
			case <-ctx.Done():
				return
			case <-closed:
				st.Running = false
				fail("listener_closed")
				return
			case <-tick.C:
			case reply = <-c.diagnose:
			}
		}
	}()
	return first
}
