package saasci

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/saasmigrate"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

const fleetFile = "instances.json"

type request = saaswire.CIRequest
type bindingView = saaswire.CIBinding

type record struct {
	ManagerIDs []string `json:"manager_ids,omitempty"`
	Detached   int      `json:"detached,omitempty"`
	Request    request  `json:"request"`
	Paused     bool     `json:"paused"`
	Adopted    bool     `json:"adopted"`
}

type instance struct {
	record
	dir       string
	processes []*listener
	lease     *os.File
	rollback  *adoptionRollback
	revival   backoff
}

type fleet struct {
	ctx          context.Context
	dir          string
	gate         chan struct{}
	transferID   string
	transferDone chan struct{}
	client       *http.Client
	items        map[string]*instance
	jobs         jobHistory
	roots        []string
	classic      *classicTakeover
	prepare      func(context.Context, request, string, bool) error
	start        func(context.Context, request, string, func(string)) (*listener, error)
	running      func(context.Context, string, bool) (bool, error)
	service      func(context.Context, external, string) (handoff, error)
	holds        func(context.Context, external) bool
}

func openFleet(ctx context.Context, dir string, transport http.RoundTripper, source *saasmigrate.SourceLock) (*fleet, error) {
	f := &fleet{ctx: ctx, dir: dir, gate: make(chan struct{}, 1), items: map[string]*instance{},
		roots: filepath.SplitList(os.Getenv("XMESH_SAAS_CI_RUNNER_DIRS")), running: runnerProcess, service: oldService, holds: launchdHolds,
		client: &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	f.platformTakeover(source.Protects)
	f.start = startListener
	f.prepare = f.configure
	path := filepath.Join(dir, fleetFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, errState
	}
	var saved struct {
		Items []record `json:"items"`
	}
	data, err := os.ReadFile(path)
	if err != nil || !saaswire.Decode(data, &saved) || saved.Items == nil || len(saved.Items) > 48 {
		return nil, errState
	}
	for _, r := range saved.Items {
		in := r.Request
		if in.Source.Secret != "" || f.items[in.ID] != nil {
			return nil, errState
		}
		in.Source.Secret = strings.Repeat("a", 40)
		raw, _ := json.Marshal(in)
		checked, ok := saaswire.ParseCI(saaswire.Command{Action: "ci.install", Input: raw}).(request)
		if !ok || !reflect.DeepEqual(checked, in) || r.Adopted && (in.Mode != "host" || in.Source.Provider != "github" || in.Concurrency != 1) {
			return nil, errState
		}
		i := &instance{record: r, dir: f.path(in.ID)}
		if !i.validManagers() || i.Detached < 0 || i.Detached > len(i.ManagerIDs) || i.Detached != 0 && !i.Paused {
			return nil, errState
		}
		f.items[in.ID] = i
	}
	if len(f.items) > 0 {
		f.gate <- struct{}{}
		go f.restore()
	}
	return f, nil
}

func (f *fleet) path(id string) string {
	return filepath.Join(f.dir, fmt.Sprintf("runner-%x", sha256.Sum256([]byte(id))))
}
func (f *fleet) restore() {
	defer func() { <-f.gate }()
	for _, i := range f.items {
		if f.ctx.Err() != nil {
			return
		}
		if i.Adopted {
			ext, ok := f.find(i.Request.ID)
			if !ok || !matches(ext, i.Request) || f.claim(f.ctx, i, ext) != nil {
				continue
			}
		}
		if !i.Paused && auto(i.Request) {
			_ = f.launch(i)
		}
	}
}
func auto(in request) bool { return in.Autostart == nil || *in.Autostart }
func (f *fleet) save() error {
	return f.publish(nil)
}
func (f *fleet) publish(ready func() bool) error {
	rows := make([]record, 0, len(f.items))
	for _, i := range f.items {
		if i.rollback != nil {
			continue // provisional owner draining a job from a failed handoff
		}
		rows = append(rows, i.record)
	}
	slices.SortFunc(rows, func(a, b record) int { return strings.Compare(a.Request.ID, b.Request.ID) })
	return saveJSONIf(f.dir, fleetFile, map[string]any{"items": rows}, ready)
}
func (f *fleet) close() {
	f.gate <- struct{}{}
	defer func() { <-f.gate }()
	// Cancelling f.ctx interrupts provider requests. Let the owner finish
	// its compensation and reacquire the gate before closing the fleet.
	for f.transferDone != nil {
		done := f.transferDone
		<-f.gate
		<-done
		f.gate <- struct{}{}
	}
	for _, i := range f.items {
		if i.rollback != nil {
			// The manager context has already shut down all children.
			_ = f.finishRollback(i)
		}
		i.close()
	}
}
func (i *instance) close() {
	i.stop()
	if i.lease != nil {
		i.lease.Close()
		i.lease = nil
	}
}
func (i *instance) stop() {
	for _, p := range i.processes {
		p.stop()
	}
	i.processes = nil
}
func (i *instance) state() string {
	if i.rollback != nil {
		if i.rollback.failed {
			return "failed"
		}
		return "draining"
	}
	if i.Paused {
		for _, p := range i.processes {
			if p.state() == "busy" {
				return "draining"
			}
		}
		return "paused"
	}
	status := "online"
	if len(i.processes) == 0 {
		if !auto(i.Request) {
			return "stopped"
		}
		return "failed"
	}
	for _, p := range i.processes {
		switch p.state() {
		case "busy":
			return "busy"
		case "failed":
			status = "failed"
		case "starting":
			if status != "failed" {
				status = "starting"
			}
		}
	}
	return status
}
func account(mode string) string {
	if mode == "isolated" {
		return "container:" + containerUser()
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}
func (i *instance) view() bindingView {
	in := i.Request
	s := in.Source
	b := bindingView{ID: in.ID, Name: in.Name, SourceID: s.ID, Source: s, Revision: s.Revision, Provider: s.Provider, BaseURL: s.BaseURL, Mode: in.Mode, Scope: in.Scope, Target: in.Target, Status: i.state(), Managed: true, Adopted: i.Adopted, Labels: slices.Clone(in.Labels), Concurrency: in.Concurrency, Autostart: auto(in), KeepAwake: in.KeepAwake, Account: account(in.Mode)}
	if in.Scope == "repo" {
		b.Repo = in.Target
	}
	return b
}
func (f *fleet) status() []Runner {
	select {
	case f.gate <- struct{}{}:
		defer func() { <-f.gate }()
	case <-f.ctx.Done():
		return nil
	}
	out := []Runner{}
	for _, i := range f.items {
		out = append(out, Runner{Repo: i.Request.Target, Name: i.Request.Name, Status: i.state()})
	}
	return out
}

// Local discovery is read-only. Bound the entire batch under the fleet
// gate, keeping the original order even when probes complete out of order.
func probeInventory(ctx context.Context, entries []external, probe func(context.Context, external) string) []bindingView {
	out := make([]bindingView, len(entries))
	var group sync.WaitGroup
	workers := min(len(entries), 4)
	for n := range workers {
		group.Go(func() {
			for k := n; k < len(entries); k += workers {
				view := entries[k].bindingView
				view.TakeoverState = "unavailable"
				if ctx.Err() == nil {
					view.TakeoverState = probe(ctx, entries[k])
				}
				out[k] = view
			}
		})
	}
	group.Wait()
	return out
}

func (f *fleet) snapshot(ctx context.Context, discover bool) saaswire.CIResult {
	out := saaswire.CIResult{Runners: []bindingView{}, External: []bindingView{}, Jobs: f.jobs.list()}
	for _, i := range f.items {
		out.Runners = append(out.Runners, i.view())
	}
	slices.SortFunc(out.Runners, func(a, b bindingView) int { return strings.Compare(a.ID, b.ID) })
	if discover {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		var candidates []external
		for _, ext := range f.discoverContext(ctx) {
			if f.items[ext.ID] == nil {
				candidates = append(candidates, ext)
			}
		}
		out.External = probeInventory(ctx, candidates, func(c context.Context, e external) string {
			if e.ID == f.transferID {
				return "transferring"
			}
			if f.classic != nil {
				state, _ := f.classic.probe(c, e, 0)
				return state
			}
			return takeoverState(c, e)
		})
	}
	return out
}

func ciCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrBusy):
		return "ci_busy"
	case errors.Is(err, errRunnerUnverified):
		return "ci_runner_unverified"
	case errors.Is(err, errServiceUnavailable):
		return "ci_service_unavailable"
	case errors.Is(err, errHandoffTimeout):
		return "ci_handoff_timeout"
	case errors.Is(err, errSourceUnauthorized):
		return "ci_source_unauthorized"
	case errors.Is(err, errSourceForbidden):
		return "ci_source_forbidden"
	case errors.Is(err, errRegistrationMissing):
		return "ci_registration_missing"
	case errors.Is(err, errRunnerMismatch):
		return "ci_runner_mismatch"
	case errors.Is(err, errProviderLimited):
		return "ci_provider_limited"
	case errors.Is(err, ErrNotAllowed):
		return "ci_not_allowed"
	case errors.Is(err, ErrUnavailable):
		return "ci_unavailable"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "agent_unavailable"
	}
	return "ci_failed"
}

// Manage serializes one tenant's CI mutations, including registration and durable publication.
func (m *Manager) Manage(ctx context.Context, cmd saaswire.Command) (any, string) {
	if m == nil || m.fleet == nil {
		return nil, "ci_unavailable"
	}
	if legacy, ok := cmd.Parse().(saaswire.Repository); ok {
		op := m.Bind
		if cmd.Action == "ci.unbind" {
			op = m.Unbind
		}
		if err := op(ctx, legacy.Repo); err != nil {
			return nil, ciCode(err)
		}
		return map[string]bool{"ok": true}, ""
	}
	in, ok := saaswire.ParseCI(cmd).(request)
	if !ok {
		return nil, "invalid_request"
	}
	f := m.fleet
	ctx, cancel := context.WithTimeout(ctx, saaswire.CommandTimeout(cmd.Action))
	defer cancel()
	stop := context.AfterFunc(f.ctx, cancel)
	defer stop()
	select {
	case f.gate <- struct{}{}:
		defer func() { <-f.gate }()
	case <-ctx.Done():
		return nil, "agent_unavailable"
	}
	if f.ctx.Err() != nil || ctx.Err() != nil {
		return nil, "agent_unavailable"
	}
	switch cmd.Action {
	case "ci.list", "ci.status", "ci.discover", "ci.jobs":
		return f.snapshot(ctx, cmd.Action == "ci.discover" || cmd.Action == "ci.list"), ""
	}
	if m.restarting.Load() || f.transferDone != nil {
		return nil, "ci_busy"
	}
	switch cmd.Action {
	case "ci.test", "ci.targets":
		return f.targets(ctx, in.Source)
	case "ci.takeover_check":
		if code := f.checkTakeover(ctx, in); code != "" {
			return nil, code
		}
		return map[string]bool{"ok": true}, ""
	case "ci.validate":
		if err := preflight(in); err != nil {
			return nil, ciCode(err)
		}
		return map[string]any{"account": account(in.Mode), "mode": in.Mode}, ""
	case "ci.install", "ci.bind", "ci.takeover":
		if code := f.install(ctx, in, cmd.Action == "ci.takeover"); code != "" {
			return nil, code
		}
	default:
		if code := f.change(ctx, in.ID, cmd.Action); code != "" {
			return nil, code
		}
	}
	out := f.snapshot(ctx, false)
	if cmd.Action == "ci.takeover" {
		for _, b := range out.Runners {
			if b.ID == in.ID && b.Status == "failed" {
				return nil, "ci_failed"
			}
		}
	}
	return out, ""
}

// Register the spelling used by GitHub locally so the record can also
// be reopened by Agents which check persisted scopes case-sensitively.
func takeoverRequest(in request, ext external) request {
	in.Name, in.Scope, in.Target = ext.Name, "repo", ext.Repo
	if in.Source.Repo != "" {
		in.Source.Repo = ext.Repo
	}
	if in.Source.Target != "" {
		in.Source.Target = ext.Repo
	}
	in.Concurrency = 1
	in.PreserveRegistration = nil
	return in
}

func samePublicSource(a, b saaswire.CISource) bool {
	if a.Provider == "github" && b.Provider == "github" && a.Scope != "org" && a.Scope != "enterprise" {
		a.Repo, a.Target = strings.ToLower(a.Repo), strings.ToLower(a.Target)
		b.Repo, b.Target = strings.ToLower(b.Repo), strings.ToLower(b.Target)
	}
	return a == b
}

func (f *fleet) checkCapacity(public request) string {
	if len(f.items) >= 48 {
		return "agent_busy"
	}
	for _, other := range f.items {
		r := other.Request
		if r.Source.ID == public.Source.ID && r.Source.Revision == public.Source.Revision && (!samePublicSource(r.Source, public.Source) || r.Source.AuthType == "registration_token" || r.Source.AuthType == "runner_secret") {
			return "revision_conflict"
		}
		if r.Source.ID == public.Source.ID && r.Source.Revision > public.Source.Revision {
			return "revision_conflict"
		}
		sameDestination := r.Source.BaseURL == public.Source.BaseURL && r.Target == public.Target
		if r.Source.Provider == "github" && public.Source.Provider == "github" && r.Scope == "repo" && public.Scope == "repo" {
			sameDestination = strings.EqualFold(strings.TrimRight(r.Source.BaseURL, "/"), strings.TrimRight(public.Source.BaseURL, "/")) &&
				strings.EqualFold(r.Target, public.Target)
		}
		if r.Name == public.Name && sameDestination {
			return "revision_conflict"
		}
	}
	return ""
}

func (f *fleet) install(ctx context.Context, in request, adopt bool) string {
	var ext external
	if adopt {
		var code string
		ext, code = f.takeoverCandidate(ctx, in)
		if code != "" {
			return code
		}
		in = takeoverRequest(in, ext)
	}
	public := in
	public.Source.Secret = ""
	if prev := f.items[in.ID]; prev != nil {
		if prev.rollback != nil {
			return "ci_busy"
		}
		if prev.Adopted == adopt && reflect.DeepEqual(prev.Request, public) {
			if adopt && !prev.ownsRegistration() {
				return "ci_failed"
			}
			if adopt && !prev.adoptionReady() {
				if prev.state() == "failed" {
					return "ci_failed"
				}
				return "ci_busy"
			}
			return ""
		}
		return "revision_conflict"
	}
	if code := f.checkCapacity(public); code != "" {
		return code
	}
	i := &instance{record: record{Request: public, Adopted: adopt}, dir: f.path(in.ID)}
	if adopt {
		if f.classic != nil {
			if _, err := f.classic.probe(ctx, ext, 0); err != nil {
				return ciCode(err)
			}
		}
		return f.adopt(ctx, i, in, ext)
	}
	if err := os.Mkdir(i.dir, 0700); err != nil {
		return "ci_failed"
	}
	committed := false
	defer func() {
		if !committed {
			i.close()
			_ = i.removeManaged()
			delete(f.items, in.ID)
		}
	}()
	for slot := 0; slot < in.Concurrency; slot++ {
		dir := i.slot(slot)
		if os.Mkdir(dir, 0700) != nil {
			return "ci_failed"
		}
		if in.Source.Provider == "gitlab" && i.initManager(dir) != nil {
			return "ci_failed"
		}
		if err := f.prepare(ctx, slotRequest(in, slot), dir, false); err != nil {
			return ciCode(err)
		}
	}
	if err := ctx.Err(); err != nil {
		return ciCode(err)
	}
	if err := f.launch(i); err != nil {
		return ciCode(err)
	}
	if ctx.Err() != nil {
		return ciCode(ctx.Err())
	}
	f.items[in.ID] = i
	if f.save() != nil {
		return "ci_failed"
	}
	committed = true
	return ""
}
func (i *instance) slot(n int) string {
	if i.Adopted {
		return i.dir
	}
	return filepath.Join(i.dir, fmt.Sprint(n))
}
func slotRequest(in request, n int) request {
	if in.Concurrency > 1 {
		in.Name = fmt.Sprintf("%s-%d", in.Name, n+1)
	}
	return in
}
func (f *fleet) launch(i *instance) error {
	if i.Adopted {
		// Hold the exact bin entry and any versioned target across the last
		// process check and creation of the adopted listener.
		if f.classic != nil && f.classic.pinBin != nil {
			release, ok := f.classic.pinBin(i.dir)
			if !ok {
				return errRunnerUnverified
			}
			defer release()
		}
		if err := f.checkStopped(f.ctx, i); err != nil {
			return err
		}
	}
	if !realDir(i.dir) {
		return errState
	}
	for n := 0; n < i.Request.Concurrency; n++ {
		p, err := f.startSlot(i, n)
		if err != nil {
			i.stop()
			return err
		}
		i.processes = append(i.processes, p)
	}
	return nil
}
func (f *fleet) startSlot(i *instance, n int) (*listener, error) {
	dir := i.slot(n)
	if !realDir(dir) || i.ensureWork(n) != nil {
		return nil, errState
	}
	return f.start(f.ctx, slotRequest(i.Request, n), dir, f.jobs.handler(slotRequest(i.Request, n)))
}
func (f *fleet) change(ctx context.Context, id, action string) string {
	i := f.items[id]
	remove := action == "ci.remove" || action == "ci.unbind"
	if i == nil {
		if remove {
			return ""
		}
		return "ci_not_allowed"
	}
	if i.rollback != nil {
		if i.rollback.failed && (remove || action == "ci.repair") {
			return ciCode(f.finishRollback(i))
		}
		return "ci_busy"
	}
	if i.Detached > 0 && !remove {
		return "ci_not_allowed"
	}
	if i.state() == "draining" && action != "ci.drain" {
		return "ci_busy"
	}
	if action == "ci.resume" && i.state() != "paused" && i.state() != "failed" && i.state() != "stopped" {
		return ""
	}
	if i.Adopted && action == "ci.upgrade" {
		return "ci_not_allowed"
	}
	// A busy or unverifiable slot at boot has a saved owner but no lease.
	// Recover only the exact registration after the conflict has cleared.
	if f.classic != nil && i.Adopted && i.lease == nil && !remove && action != "ci.pause" && action != "ci.drain" {
		ext, ok := f.findContext(ctx, id)
		if !ok || !matches(ext, i.Request) {
			return "ci_not_allowed"
		}
		if err := f.claim(ctx, i, ext); err != nil {
			return ciCode(err)
		}
	}
	// A Worker can be visible before its start line reaches the local log.
	// Do not stop an adopted slot on the strength of an idle log alone.
	if i.Adopted && len(i.processes) != 0 && !i.Paused && i.state() != "busy" {
		if active, err := f.running(ctx, i.dir, true); err != nil || active {
			return "ci_busy"
		}
	}
	if action == "ci.drain" {
		if i.Paused {
			return ""
		}
		i.Paused = true
		if f.save() != nil {
			i.Paused = false
			return "ci_failed"
		}
		for _, p := range i.processes {
			p.drain()
		}
		return ""
	}
	if i.state() == "busy" || i.state() == "draining" {
		return "ci_busy"
	}
	if remove && len(i.ManagerIDs) > 0 {
		if !i.Paused {
			i.Paused = true
			if f.save() != nil {
				i.Paused = false
				return "ci_failed"
			}
		}
		i.stop()
		for i.Detached < len(i.ManagerIDs) {
			if err := f.detachManager(ctx, i, i.Detached); err != nil {
				return ciCode(err)
			}
			i.Detached++
			if f.save() != nil {
				return "ci_failed"
			}
		}
	}
	was := i.Paused
	if remove {
		delete(f.items, id)
	} else {
		i.Paused = action == "ci.pause"
	}
	if f.save() != nil {
		i.Paused = was
		f.items[id] = i
		return "ci_failed"
	}
	i.stop()
	if remove {
		i.close()
		if !i.Adopted && i.removeManaged() != nil {
			return "ci_failed"
		}
		return ""
	}
	if i.Paused {
		return ""
	}
	if action == "ci.upgrade" || action == "ci.repair" && !i.Adopted {
		for n := 0; n < i.Request.Concurrency; n++ {
			if err := f.prepare(ctx, slotRequest(i.Request, n), i.slot(n), true); err != nil {
				return ciCode(err)
			}
		}
	}
	return ciCode(f.launch(i))
}
