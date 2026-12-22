package saasci

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/ci"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type external struct {
	bindingView
	dir     string
	agentID int64
	service bool
}

func realDir(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.IsDir()
}
func regular(path string, limit int64) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular() && st.Size() > 0 && st.Size() <= limit
}

// Only local configuration can select directories. A device command carries an opaque ID.
func discoveryRoots() []string {
	if raw := os.Getenv("XMESH_SAAS_CI_RUNNER_DIRS"); raw != "" {
		return filepath.SplitList(raw)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	config, _ := os.UserConfigDir()
	roots := classicCIRoots(config)
	return append(roots, filepath.Join(home, "actions-runner*"), filepath.Join(home, ".xmesh", "ci"),
		filepath.Join(home, "Library", "Application Support", "xmesh", "ci"), filepath.Join(home, ".config", "xmesh", "ci"))
}

// Classic app.StateDir uses the user config directory on every platform.
// Enumerate node names only. A node's workspace and other state stay outside
// the discovery walk, which starts at ci/<binding>/<slot>.
func classicCIRoots(config string) []string {
	root := filepath.Join(config, "xmesh")
	if !filepath.IsAbs(config) || !realDir(root) {
		return nil
	}
	d, err := os.Open(root)
	if err != nil {
		return nil
	}
	entries, _ := d.ReadDir(512)
	d.Close()
	var roots []string
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		path := filepath.Join(root, entry.Name(), "ci")
		if realDir(path) {
			roots = append(roots, path)
		}
	}
	if direct := filepath.Join(root, "ci"); realDir(direct) {
		roots = append(roots, direct)
	}
	return roots
}

func runnerProcess(ctx context.Context, dir string, workerOnly bool) (bool, error) {
	if runtime.GOOS == "darwin" {
		return macRunnerActive(ctx, dir, workerOnly)
	}
	if runtime.GOOS == "windows" {
		return false, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// Request executable names only, never arguments or process environments.
	out, err := exec.CommandContext(ctx, "ps", "-axww", "-o", "comm=").Output()
	if err != nil {
		return false, ErrUnavailable
	}
	for _, line := range strings.Split(string(out), "\n") {
		path := strings.TrimSpace(line)
		name := filepath.Base(path)
		if name != "Runner.Worker" && (workerOnly || name != "Runner.Listener") {
			continue
		}
		if !filepath.IsAbs(path) {
			return false, ErrUnavailable
		}
		if filepath.Clean(filepath.Dir(filepath.Dir(path))) == dir {
			return true, nil
		}
	}
	return false, nil
}

func inspect(dir string) (external, bool) {
	return inspectContext(context.Background(), dir)
}

func inspectContext(ctx context.Context, dir string) (external, bool) {
	var empty external
	if ctx.Err() != nil || !filepath.IsAbs(dir) || !realDir(dir) {
		return empty, false
	}
	path := filepath.Join(dir, ".runner")
	if !regular(path, 64<<10) {
		return empty, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return empty, false
	}
	var data struct {
		ID   int64  `json:"agentId"`
		URL  string `json:"gitHubUrl"`
		Work string `json:"workFolder"`
	}
	if json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), &data) != nil || data.ID < 1 {
		return empty, false
	}
	u, err := url.Parse(data.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return empty, false
	}
	inspector := ci.New(ci.Options{RunningIn: func(string) bool { return false }})
	defer inspector.Shutdown(0)
	meta, err := inspector.Inspect(dir)
	if err != nil || meta.Ephemeral || !strings.EqualFold(u.Host, meta.Host) || strings.Trim(u.Path, "/") != meta.Target {
		return empty, false
	}
	if path := migratedPlist(dir); path != "" && !meta.ServiceInstalled && regular(path, 64<<10) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		a, ok := readAgent(ctx, path)
		meta.ServiceInstalled = ok && a.WorkingDirectory == dir
	}
	base := "https://" + meta.Host
	src := saaswire.CISource{ID: "external", Name: "external", Revision: 1, AuthType: "pat", Provider: "github", BaseURL: base, Secret: "validation"}
	check := request{ID: "external", Name: meta.RunnerName, Source: src, Scope: "repo", Target: meta.Target}
	input, _ := json.Marshal(check)
	if saaswire.ParseCI(saaswire.Command{Action: "ci.install", Input: input}) == nil {
		return empty, false
	}
	id := fmt.Sprintf("external-%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s\x00%s\x00%s", dir, data.ID, data.URL, meta.RunnerName, data.Work))))
	b := bindingView{ID: id, Provider: "github", Name: meta.RunnerName, Scope: "repo", Target: meta.Target, Repo: meta.Target, BaseURL: base, Mode: "host", Concurrency: 1, Status: "external", Account: account("host"), Autostart: meta.ServiceInstalled}
	return external{b, dir, data.ID, meta.ServiceInstalled}, true
}

func (f *fleet) discover() []external {
	return f.discoverContext(f.ctx)
}

func (f *fleet) discoverContext(ctx context.Context) []external {
	var out []external
	seen := map[string]bool{}
	budget := 512
	var visit func(string, int)
	visit = func(dir string, depth int) {
		if budget <= 0 || len(out) >= 32 || ctx.Err() != nil || !filepath.IsAbs(dir) || !realDir(dir) {
			return
		}
		budget--
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil || seen[resolved] || resolved == f.dir || strings.HasPrefix(resolved, f.dir+string(filepath.Separator)) {
			return
		}
		seen[resolved] = true
		if _, err := os.Lstat(filepath.Join(resolved, ".runner")); err == nil {
			if ext, ok := inspectContext(ctx, resolved); ok {
				out = append(out, ext)
			}
			return
		}
		if depth <= 0 {
			return
		}
		d, err := os.Open(resolved)
		if err != nil {
			return
		}
		entries, _ := d.ReadDir(budget)
		d.Close()
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				visit(filepath.Join(resolved, e.Name()), depth-1)
			}
		}
	}
	roots := f.roots
	if len(roots) == 0 {
		// New classic registrations can appear after the Agent starts.
		roots = discoveryRoots()
	}
	for _, root := range roots {
		if ctx.Err() != nil || budget <= 0 || len(out) >= 32 {
			break
		}
		if filepath.Base(root) == "actions-runner*" {
			paths, _ := filepath.Glob(root)
			for _, p := range paths {
				visit(p, 1)
			}
		} else {
			visit(root, 2)
		}
	}
	if runtime.GOOS == "darwin" && os.Getenv("XMESH_SAAS_CI_RUNNER_DIRS") == "" {
		for _, dir := range launchAgentDirs(ctx) {
			visit(dir, 0)
		}
	}
	return out
}
func (f *fleet) find(id string) (external, bool) {
	return f.findContext(f.ctx, id)
}

func (f *fleet) findContext(ctx context.Context, id string) (external, bool) {
	for _, ext := range f.discoverContext(ctx) {
		if ext.ID == id {
			return ext, true
		}
	}
	return external{}, false
}
func matches(ext external, in request) bool {
	s := in.Source
	return s.Provider == "github" && (s.AuthType == "pat" || s.AuthType == "app_token") && strings.EqualFold(strings.TrimRight(s.BaseURL, "/"), ext.BaseURL) && (s.Scope == "" || s.Scope == "repo") && (s.Repo == "" || s.Repo == ext.Repo) && (s.Target == "" || s.Target == ext.Repo) && (in.Target == "" || in.Target == ext.Repo) && (in.Name == "" || in.Name == ext.Name)
}
func (f *fleet) claim(ctx context.Context, i *instance, ext external) error {
	// Restoring a saved binding must obey the same platform limit as a new
	// takeover, including before creation of the directory lock.
	if f.discoveryOnly {
		return ErrNotAllowed
	}
	path := filepath.Join(ext.dir, ".xmesh-manager.lock")
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() || err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrNotAllowed
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	lock, err := filelock.Acquire(ctx, path)
	if err != nil {
		return ErrNotAllowed
	}
	current, ok := inspect(ext.dir)
	if !ok || current.ID != ext.ID || current.service != ext.service || !matches(current, i.Request) {
		lock.Close()
		return ErrNotAllowed
	}
	i.lease = lock
	i.dir = ext.dir
	return nil
}
func (f *fleet) checkStopped(ctx context.Context, i *instance) error {
	if !i.ownsRegistration() {
		return ErrNotAllowed
	}
	if active, err := f.running(ctx, i.dir, false); err != nil || active {
		return ErrNotAllowed
	}
	return nil
}

func (i *instance) ownsRegistration() bool {
	if i.lease == nil {
		return false
	}
	held, err := i.lease.Stat()
	current, statErr := os.Lstat(filepath.Join(i.dir, ".xmesh-manager.lock"))
	if err != nil || statErr != nil || !current.Mode().IsRegular() || !os.SameFile(held, current) {
		return false
	}
	ext, ok := inspect(i.dir)
	return ok && ext.ID == i.Request.ID && matches(ext, i.Request)
}

// Sample again after backup and while holding the directory lease. A busy
// answer at this boundary aborts this attempt, even if the first GET was idle.
func (f *fleet) beforeBootout(ctx context.Context, i *instance, in request, ext external, standalone bool) error {
	if active, err := f.running(ctx, ext.dir, true); err != nil || active {
		return ErrBusy
	}
	r, err := f.externalActivity(ctx, in, ext)
	if err != nil {
		return err
	}
	if !i.ownsRegistration() {
		return ErrNotAllowed
	}
	if active, err := f.running(ctx, ext.dir, true); err != nil || active || r.Busy {
		return ErrBusy
	}
	if standalone && r.Status != "online" {
		return errRunnerUnverified
	}
	return ctx.Err()
}

type runnerActivity struct {
	ID           int64
	Name, Status string
	Busy         bool
}

// The handoff needs the actual busy bit, including when the new process
// is already online and the listener log is still catching up.
func (f *fleet) externalActivity(ctx context.Context, in request, ext external) (runnerActivity, error) {
	var r struct {
		ID           int64
		Name, Status string
		Busy         *bool
	}
	path := fmt.Sprintf("/repos/%s/actions/runners/%d", ext.Repo, ext.agentID)
	if err := f.api(ctx, in.Source, "GET", path, nil, &r); err != nil {
		return runnerActivity{}, err
	}
	if r.ID != ext.agentID || r.Name != ext.Name || r.Status != "online" && r.Status != "offline" || r.Busy == nil {
		return runnerActivity{}, ErrNotAllowed
	}
	return runnerActivity{ID: r.ID, Name: r.Name, Status: r.Status, Busy: *r.Busy}, nil
}
