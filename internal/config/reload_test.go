package config

import (
	"context"
	"encoding/json"
	"github.com/tzf1003/xmesh/internal/computer"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// reloadFixture is the example configuration written to a temporary file, with edit applied to
// its JSON document on each write.
type reloadFixture struct {
	t    *testing.T
	path string
	base []byte
}

func newReloadFixture(t *testing.T) *reloadFixture {
	t.Helper()
	b, err := os.ReadFile("../../docs/contracts/schemas/examples/xmesh.config.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &reloadFixture{t: t, path: filepath.Join(t.TempDir(), "config.json"), base: b}
	f.write(nil)
	return f
}

func (f *reloadFixture) write(edit func(doc map[string]any)) {
	f.t.Helper()
	body := f.base
	if edit != nil {
		var doc map[string]any
		if err := json.Unmarshal(f.base, &doc); err != nil {
			f.t.Fatal(err)
		}
		edit(doc)
		var err error
		if body, err = json.Marshal(doc); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := os.WriteFile(f.path, body, 0600); err != nil {
		f.t.Fatal(err)
	}
}

func section(doc map[string]any, name string) map[string]any {
	m, _ := doc[name].(map[string]any)
	if m == nil {
		m = map[string]any{}
		doc[name] = m
	}
	return m
}

func Test_NeedsRestartPointers(t *testing.T) {
	restart := []string{"", "/node", "/node/name", "/node/roles", "/mesh/mode", "/audit/retention", "/agent/policy/windows_appcontainer", "/agent/policy", "/agent/computer/endpoint"}
	for _, ptr := range restart {
		if !NeedsRestart(ptr) {
			t.Errorf("%q should need a restart", ptr)
		}
	}
	hot := []string{"/ingress", "/ingress/oauth/issuer", "/ingress/listen", "/agent/policy/allow_dangerous", "/agent/policy/exec/deny_patterns", "/gateway", "/gateway/listen", "/gateway/expose_backends", "/gateway/tool_surface", "/gateway/listed_groups", "/gateway/pinned_tools", "/gateway/max_listed_tools", "/gateway/quota/calls_per_hour", "/gateway/pats/ci", "/gateway/listen_x", "/agent/quota", "/agent/authz/tag:peer", "/node_x"}
	for _, ptr := range hot {
		if NeedsRestart(ptr) {
			t.Errorf("%q should apply without a restart", ptr)
		}
	}
}

// Every section restartChanged reports must be one NeedsRestart recognises, so the store's
// pending list and the control diff agree.
func Test_RestartChangedUsesRestartPaths(t *testing.T) {
	f := newReloadFixture(t)
	startup, err := Parse(f.base)
	if err != nil {
		t.Fatal(err)
	}
	edits := map[string]func(doc map[string]any){
		"/agent/computer/endpoint": func(doc map[string]any) {
			section(section(doc, "agent"), "computer")["endpoint"] = computer.DefaultEndpoint()
		},
		"/node/name":                         func(doc map[string]any) { section(doc, "node")["name"] = "other-node" },
		"/node/roles":                        func(doc map[string]any) { section(doc, "node")["roles"] = []string{"gateway"} },
		"/audit":                             func(doc map[string]any) { section(doc, "audit")["retention"] = "24h" },
		"/agent/policy/windows_appcontainer": func(doc map[string]any) { section(section(doc, "agent"), "policy")["windows_appcontainer"] = true },
	}
	for want, edit := range edits {
		var doc map[string]any
		_ = json.Unmarshal(f.base, &doc)
		edit(doc)
		body, _ := json.Marshal(doc)
		next, err := Parse(body)
		if err != nil {
			t.Fatal(want, err)
		}
		got := restartChanged(startup, next)
		if !slices.Contains(got, want) {
			t.Fatalf("%s: restartChanged = %v", want, got)
		}
		for _, ptr := range got {
			if !NeedsRestart(ptr) || !slices.Contains(RestartPaths, ptr) {
				t.Fatalf("%s: %q is not a restart path", want, ptr)
			}
		}
	}
}

func Test_RolesNeedRestart(t *testing.T) {
	cases := []struct {
		before, after []string
		restart       bool
	}{
		{[]string{"agent", "gateway"}, []string{"agent"}, false},
		{[]string{"agent"}, []string{"agent", "gateway"}, false},
		{[]string{"gateway", "agent"}, []string{"agent", "gateway"}, false},
		{[]string{"agent", "gateway"}, []string{"gateway"}, true},
		{[]string{"gateway"}, []string{"gateway", "agent"}, true},
		{[]string{"agent", "gateway"}, []string{"agent", "ingress"}, false},
		{[]string{"agent"}, []string{"agent", "gateway", "ingress"}, false},
		{[]string{"agent", "gateway"}, []string{"gateway", "ingress"}, true},
	}
	for _, c := range cases {
		if got := RolesNeedRestart(c.before, c.after); got != c.restart {
			t.Errorf("%v -> %v: restart = %v", c.before, c.after, got)
		}
	}
}

func Test_ComputerGenerationAdvancesOnlyOnAdoption(t *testing.T) {
	f := newReloadFixture(t)
	s, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if startup := s.Get().Agent.Computer.Generation; startup != 0 {
		t.Fatalf("startup generation = %d, want 0", startup)
	}
	f.write(func(doc map[string]any) { section(section(doc, "agent"), "computer")["enabled"] = false })
	adopted := s.Get().Agent.Computer.Generation
	if adopted != 1 {
		t.Fatalf("first adopted generation = %d, want 1", adopted)
	}
	if again := s.Get().Agent.Computer.Generation; again != adopted {
		t.Fatalf("unchanged file moved generation from %d to %d", adopted, again)
	}
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	if got := s.Get().Agent.Computer.Generation; !s.Failing() || got != adopted {
		t.Fatalf("missing file: failing = %t, generation = %d, want true, %d", s.Failing(), got, adopted)
	}
	if err := os.WriteFile(f.path, []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	if got := s.Get().Agent.Computer.Generation; !s.Failing() || got != adopted {
		t.Fatalf("invalid file: failing = %t, generation = %d, want true, %d", s.Failing(), got, adopted)
	}
	f.write(nil)
	if got := s.Get().Agent.Computer.Generation; got != adopted+1 {
		t.Fatalf("generation after recovery = %d, want %d", got, adopted+1)
	}
}

// The gateway role comes and goes with the generation: it is in the roles of the generation in
// effect at once and asks for no restart, while a role outside HotRoles waits for one.
func Test_HotRolesFollowTheGeneration(t *testing.T) {
	f := newReloadFixture(t)
	s, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.write(func(doc map[string]any) { section(doc, "node")["roles"] = []string{"agent"} })
	if got := s.Get().Node.Roles; !slices.Equal(got, []string{"agent"}) {
		t.Fatalf("gateway not removed from the roles in effect: %v", got)
	}
	if pending := s.RestartPending(); len(pending) != 0 {
		t.Fatalf("removing the gateway asked for a restart: %v", pending)
	}
	f.write(nil)
	if got := s.Get().Node.Roles; !slices.Equal(got, []string{"agent", "gateway"}) {
		t.Fatalf("gateway not added back: %v", got)
	}
	f.write(func(doc map[string]any) { section(doc, "node")["roles"] = []string{"gateway"} })
	if got := s.Get().Node.Roles; !slices.Equal(got, []string{"agent", "gateway"}) {
		t.Fatalf("a role that needs a restart left the running roles: %v", got)
	}
	if pending := s.RestartPending(); !slices.Equal(pending, []string{"/node/roles"}) {
		t.Fatalf("RestartPending = %v", pending)
	}
}

func Test_RestartPendingListsSections(t *testing.T) {
	f := newReloadFixture(t)
	s, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.write(func(doc map[string]any) {
		section(doc, "node")["name"] = "renamed"
		section(doc, "agent")["policy"].(map[string]any)["allow_dangerous"] = true
	})
	if !s.Refresh() {
		t.Fatal("a valid edit did not take effect")
	}
	if got := s.RestartPending(); !slices.Equal(got, []string{"/node/name"}) {
		t.Fatalf("RestartPending = %v", got)
	}
	if !s.Get().Agent.Policy.AllowDangerous {
		t.Fatal("hot section did not apply")
	}
	if s.Get().Node.Name == "renamed" {
		t.Fatal("restart-only section applied before restart")
	}
}

func Test_RefreshReportsAdoption(t *testing.T) {
	f := newReloadFixture(t)
	s, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Refresh() {
		t.Fatal("an unchanged file reported adoption")
	}
	f.write(func(doc map[string]any) { section(section(doc, "agent"), "policy")["allow_dangerous"] = true })
	if !s.Refresh() {
		t.Fatal("a changed file was not adopted")
	}
	if s.Refresh() {
		t.Fatal("the same generation was adopted twice")
	}
	if err := os.WriteFile(f.path, []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	if s.Refresh() {
		t.Fatal("an invalid file was adopted")
	}
	if !s.Failing() {
		t.Fatal("invalid file not reported as failing")
	}
}

func Test_SubscribeReceivesEachAdoptedGeneration(t *testing.T) {
	f := newReloadFixture(t)
	s, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	var seen []bool
	unsubscribe := s.Subscribe(func(c *Config) { seen = append(seen, c.Agent.Policy.AllowDangerous) })
	f.write(func(doc map[string]any) { section(section(doc, "agent"), "policy")["allow_dangerous"] = true })
	s.Get()
	s.Get()
	if err := os.WriteFile(f.path, []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	s.Get()
	f.write(nil)
	s.Get()
	unsubscribe()
	f.write(func(doc map[string]any) { section(section(doc, "agent"), "policy")["allow_dangerous"] = true })
	s.Get()
	if want := []bool{true, false}; !slices.Equal(seen, want) {
		t.Fatalf("subscriber saw %v, want %v", seen, want)
	}
}

func Test_WatchDeliversEditsWithoutRequests(t *testing.T) {
	f := newReloadFixture(t)
	s, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	delivered := make(chan struct{}, 1)
	s.Subscribe(func(c *Config) {
		if c.Agent.Policy.AllowDangerous {
			select {
			case delivered <- struct{}{}:
			default:
			}
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		s.Watch(ctx, 5*time.Millisecond)
		close(done)
	}()
	f.write(func(doc map[string]any) { section(section(doc, "agent"), "policy")["allow_dangerous"] = true })
	select {
	case <-delivered:
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not deliver the edit")
	}
	cancel()
	<-done
}

func Test_WatchReturnsForStaticStore(t *testing.T) {
	b, err := os.ReadFile("../../docs/contracts/schemas/examples/xmesh.config.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	s := Static(c)
	done := make(chan struct{})
	go func() {
		s.Watch(context.Background(), time.Hour)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Watch on a static store did not return")
	}
	if s.Refresh() {
		t.Fatal("static store adopted a generation")
	}
}

// The ingress comes and goes with the generation like the gateway, and its section is read from the
// file at once instead of waiting for a restart.
func Test_IngressRoleAndSectionAreHot(t *testing.T) {
	b, err := os.ReadFile("../../docs/contracts/schemas/examples/xmesh.ingress-public.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &reloadFixture{t: t, path: filepath.Join(t.TempDir(), "config.json"), base: b}
	f.write(nil)
	s, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.write(func(doc map[string]any) {
		section(doc, "ingress")["max_pty_per_client"] = 3
		section(section(doc, "ingress"), "oauth")["dynamic_client_scopes"] = []string{"devices:read"}
	})
	if got := s.Get().Ingress; got.MaxPTYPerClient != 3 || len(got.OAuth.DynamicClientScopes) != 1 {
		t.Fatalf("the ingress section did not take effect: %+v", got)
	}
	if pending := s.RestartPending(); len(pending) != 0 {
		t.Fatalf("changing the ingress section asked for a restart: %v", pending)
	}
	f.write(func(doc map[string]any) { section(doc, "node")["roles"] = []string{"agent", "gateway"} })
	if got := s.Get().Node.Roles; !slices.Equal(got, []string{"agent", "gateway"}) || s.Get().HasRole("ingress") {
		t.Fatalf("the ingress was not removed from the roles in effect: %v", got)
	}
	if pending := s.RestartPending(); len(pending) != 0 {
		t.Fatalf("removing the ingress asked for a restart: %v", pending)
	}
	f.write(nil)
	if got := s.Get().Node.Roles; !slices.Equal(got, []string{"agent", "gateway", "ingress"}) {
		t.Fatalf("the ingress was not added back: %v", got)
	}
}

func Test_ReloadSnapshotReadsAfterAdoptionLock(t *testing.T) {
	f := newReloadFixture(t)
	s, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	s.Subscribe(func(*Config) { close(entered); <-release })
	f.write(func(doc map[string]any) { section(section(doc, "agent"), "policy")["allow_dangerous"] = true })
	first := make(chan bool, 1)
	go func() { first <- s.Refresh() }()
	<-entered
	// The second read waits behind notification of A, and must read B after it acquires the lock.
	f.write(nil)
	done := make(chan ReloadSnapshot, 1)
	go func() { done <- s.RefreshSnapshot() }()
	s.mu.Lock()
	for id := range s.subscribers {
		delete(s.subscribers, id)
	}
	s.mu.Unlock()
	close(release)
	if !<-first {
		t.Fatal("A was not adopted")
	}
	snapshot := <-done
	if snapshot.ReadError != nil || !snapshot.Adopted || string(snapshot.Raw) != string(f.base) || snapshot.config.Agent.Policy.AllowDangerous {
		t.Fatalf("stale snapshot: %+v", snapshot)
	}
}

func TestComputerEndpointReloadKeepsStartupAndReportsRestart(t *testing.T) {
	f := newReloadFixture(t)
	s, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.write(func(doc map[string]any) {
		section(section(doc, "agent"), "computer")["endpoint"] = computer.DefaultEndpoint()
	})
	if !s.Refresh() {
		t.Fatal("valid endpoint edit was not adopted")
	}
	if s.Get().Agent.Computer.Endpoint != "" || !slices.Equal(s.RestartPending(), []string{"/agent/computer/endpoint"}) {
		t.Fatalf("endpoint state: %+v pending=%v", s.Get().Agent.Computer, s.RestartPending())
	}
	restarted, err := NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.Get().Agent.Computer.Endpoint != computer.DefaultEndpoint() {
		t.Fatal("restart did not adopt endpoint")
	}
	f.write(nil)
	s.Refresh()
	if len(s.RestartPending()) != 0 {
		t.Fatal("restoring endpoint kept restart pending")
	}
}
