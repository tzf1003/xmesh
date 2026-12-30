// Package saasci manages device-owned CI runners and legacy GitHub bindings.
package saasci

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/tzf1003/xmesh/internal/ci"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/saasmigrate"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Runner is the entire owner-visible projection of a supervised instance.
type Runner struct {
	Repo   string `json:"repo"`
	Status string `json:"status"`
	Name   string `json:"name"`
}

// Manager belongs to a single device and tenant state directory.
type Manager struct {
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	closeErr error
	allowed  map[string]bool
	disabled error
	dir      string
	gh       *github
	core     *ci.Manager
	fleet    *fleet

	// Serialize changes, including their GitHub checks. Supervisor callbacks
	// can still read the last committed snapshot while a request is pending.
	edits      chan struct{}
	saved      atomic.Pointer[bindings]
	restarting atomic.Bool
}

// New opens the device state once for both management protocols.
func New(ctx context.Context, stateDir string) (*Manager, error) {
	return NewWithClassicSource(ctx, stateDir, nil)
}

// NewWithClassicSource borrows the Agent's source lock for the manager's lifetime.
func NewWithClassicSource(ctx context.Context, stateDir string, source *saasmigrate.SourceLock) (*Manager, error) {
	return newManager(ctx, stateDir, nil, source)
}

func newManager(ctx context.Context, stateDir string, transport http.RoundTripper, source *saasmigrate.SourceLock) (*Manager, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m := &Manager{ctx: ctx}
	dir, lock, err := openState(ctx, stateDir)
	if err != nil {
		return nil, err
	}
	saved, err := loadBindings(dir)
	if err != nil {
		lock.Close()
		return nil, err
	}
	m.dir = dir
	m.saved.Store(&saved)
	m.edits = make(chan struct{}, 1)
	m.ctx, m.cancel = context.WithCancel(ctx)
	m.done = make(chan struct{})
	m.fleet, err = openFleet(m.ctx, dir, transport, source)
	if err != nil {
		m.cancel()
		lock.Close()
		return nil, err
	}
	m.initLegacy(transport)
	go func() {
		defer close(m.done)
		for repo, b := range saved {
			if m.core == nil || m.ctx.Err() != nil {
				break
			}
			_ = m.change(m.ctx, repo, b.ID, false)
		}
		<-m.ctx.Done()
		m.edits <- struct{}{} // wait for the last commit and exclude new ones
		m.fleet.close()
		if m.core != nil {
			m.core.Shutdown(config.DefaultCIStopTimeout)
		}
		if lock.Close() != nil {
			m.closeErr = errState
		}
	}()
	return m, nil
}

// Close releases the state directory. Call PrepareRestart before planned restarts.
func (m *Manager) Close() error {
	if m.cancel != nil {
		m.cancel()
		<-m.done
	}
	return m.closeErr
}

func (m *Manager) config() config.CI {
	c := config.CI{Accounts: []config.CIAccount{{ID: "github", Host: host}}}
	for repo, b := range *m.saved.Load() {
		if m.allowed[repo] {
			c.Bindings = append(c.Bindings, config.CIBinding{
				ID: b.ID, Target: repo, Scope: "repo", Concurrency: 1,
				Source: "account", Account: "github", Paused: !b.active,
			})
		}
	}
	return c
}

// Jobs lists the recent job records the supervised listeners produced, newest
// first. They live in memory only, so a platform that wants history keeps them.
func (m *Manager) Jobs() []saaswire.CIJob {
	if m.ctx.Err() != nil || m.fleet == nil {
		return nil
	}
	return m.fleet.jobs.list()
}

// Status returns a snapshot, sorted by repository, including draining instances.
func (m *Manager) Status() []Runner {
	out := []Runner{}
	if m.ctx.Err() != nil {
		return out
	}
	if m.fleet != nil {
		out = append(out, m.fleet.status()...)
	}
	if m.core == nil {
		return out
	}
	for _, b := range m.core.Bindings() {
		for _, in := range b.Instances {
			status := string(in.State)
			if b.Removing {
				status = "removing"
			}
			out = append(out, Runner{Repo: b.Target, Status: status, Name: in.Name})
		}
	}
	slices.SortFunc(out, func(a, b Runner) int { return strings.Compare(a.Repo, b.Repo) })
	return out
}

// Bind authorizes the repository and commits the binding. Installation and
// runner registration continue asynchronously, as reported by Status.
func (m *Manager) Bind(ctx context.Context, repo string) error {
	return m.change(ctx, repo, "", false)
}

// Unbind commits removal, then internal/ci drains the runner, attempts GitHub
// deregistration and removes the managed directory. Repeated calls are safe.
func (m *Manager) Unbind(ctx context.Context, repo string) error {
	return m.change(ctx, repo, "", true)
}

func (m *Manager) change(ctx context.Context, raw, restoreID string, remove bool) error {
	repo, err := canonical(raw)
	if err != nil {
		return err
	}
	if m.allowed != nil && !m.allowed[repo] {
		return ErrNotAllowed
	}
	if m.disabled != nil {
		return m.disabled
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.ctx.Done():
		return m.ctx.Err()
	case m.edits <- struct{}{}:
		defer func() { <-m.edits }()
	}
	if err := m.ctx.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.restarting.Load() {
		return ErrBusy
	}
	saved := *m.saved.Load()
	b, exists := saved[repo]
	if restoreID != "" && b.ID != restoreID {
		// An owner request removed or replaced this binding during startup.
		return nil
	}
	if remove && !exists || !remove && b.active {
		return nil
	}
	next := maps.Clone(saved)
	var token string
	if remove {
		delete(next, repo)
	} else {
		b, token, err = m.authorize(ctx, repo, b)
		if err != nil {
			return err
		}
		next[repo] = b
	}
	if remove || !exists {
		if err := saveBindings(m.dir, next); err != nil {
			return err
		}
	}
	m.saved.Store(&next)
	if !remove {
		m.core.HoldToken(b.ID, token)
	}
	m.core.Apply(m.config())
	return nil
}

func (m *Manager) authorize(ctx context.Context, repo string, b binding) (binding, string, error) {
	for _, prior := range m.core.Bindings() {
		if prior.Target == repo && prior.Removing {
			return b, "", errors.New("该仓库正在解绑，请稍后重试")
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()
	id, token, err := m.gh.registration(ctx, repo, b.RepoID)
	if err := ctx.Err(); err != nil {
		return b, "", err
	}
	if err != nil {
		return b, "", err
	}
	if b.ID == "" {
		b = binding{ID: strings.ToLower(rand.Text()[:26]), RepoID: id}
	}
	b.active = true
	return b, token, nil
}

func (m *Manager) initLegacy(transport http.RoundTripper) {
	m.allowed, m.disabled = allowlist(os.Getenv(allowEnv))
	if m.disabled != nil {
		return
	}
	pat := os.Getenv(tokenEnv)
	if pat == "" || strings.ContainsAny(pat, " \t\r\n") {
		m.disabled = fmt.Errorf("%w，请在设备上配置有效的 %s", ErrUnavailable, tokenEnv)
		return
	}
	platform, ok := ci.Platform()
	if !ok {
		m.disabled = fmt.Errorf("%w，当前平台缺少官方运行器", ErrUnavailable)
		return
	}
	m.gh = newGitHub(m.ctx, transport, pat)
	m.core = ci.New(ci.Options{
		StateDir: m.dir, Node: "saas", Env: runnerEnv,
		Cache:  &ci.Cache{Dir: filepath.Join(m.dir, "cache"), Source: m.gh, Platform: platform},
		Config: m.config,
		Token: func(_ context.Context, b config.CIBinding) (string, error) {
			current := (*m.saved.Load())[b.Target]
			if current.ID != b.ID || !current.active {
				return "", ErrNotAllowed
			}
			_, token, err := m.gh.registration(m.ctx, b.Target, current.RepoID)
			return token, err
		},
		RemoveToken: func(ctx context.Context, b config.CIBinding) (string, error) {
			token, err := m.gh.api.RemoveToken(ctx, host, m.gh.pat, b.Target)
			if err != nil {
				return "", errGitHub
			}
			return token, nil
		},
	})
	// Restored bindings start paused. Verify them in the background so a slow
	// GitHub connection cannot block the device management channel at startup.
	m.core.Apply(m.config())
}
