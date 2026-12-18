// Package app assembles the configured roles in one process.
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/backendenv"
	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/connectivity"
	"github.com/tzf1003/xmesh/internal/control"
	"github.com/tzf1003/xmesh/internal/delegateguard"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/identity"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/mesh"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/role/agent"
	"github.com/tzf1003/xmesh/internal/role/gateway"
	"github.com/tzf1003/xmesh/internal/sandbox"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Options struct {
	Local bool
	// InternalAgent keeps a local-only node's Agent behind the authenticated Gateway.
	InternalAgent                                bool
	Listen, StateDir, PasswordFile, TunnelListen string
	Ingress                                      bool
	// ControlAllowSIDs adds Windows principals to the control pipe's access list.
	ControlAllowSIDs []string
}

func StateDir(name string) (string, error) {
	root, e := os.UserConfigDir()
	if e != nil {
		return "", e
	}
	return filepath.Join(root, "xmesh", name), nil
}
func Run(ctx context.Context, store *config.Store, o Options) (runErr error) {
	c := store.Get()
	if o.Ingress && !c.HasRole("ingress") {
		copy := *c
		copy.Node.Roles = append(append([]string{}, c.Node.Roles...), "ingress")
		if copy.Ingress.Listen == "" || copy.Ingress.OAuth.Issuer == "" {
			return fmt.Errorf("--ingress 需要 ingress 配置")
		}
		if e := copy.Validate(); e != nil {
			return e
		}
		c = &copy
	}
	if o.StateDir == "" {
		var e error
		o.StateDir, e = StateDir(c.Node.Name)
		if e != nil {
			return e
		}
	}
	if e := privdir.Ensure(o.StateDir); e != nil {
		return e
	}
	auditDir := c.Audit.Dir
	if auditDir == "" {
		auditDir = filepath.Join(o.StateDir, "audit")
	}
	retention := config.Duration(c.Audit.Retention)
	if retention <= 0 {
		retention = 720 * time.Hour
	}
	log, e := audit.New(auditDir, retention)
	if e != nil {
		return e
	}
	defer log.Close()
	var network mesh.Network
	var devices *connectivity.Node
	self := identity.Principal{Node: "local", Tags: []string{"tag:peer"}}
	if !o.Local {
		devices, e = connectivity.Open(ctx, c, o.StateDir)
		network = devices
		if e != nil {
			return e
		}
		defer func() { runErr = errors.Join(runErr, network.Close()) }()
		devices.SetAudit(log)
		self, e = network.Self(ctx)
		if e != nil {
			return e
		}
	}
	// The variables of stdio backends (API keys) live in the state directory, apart from the
	// configuration. A file that cannot be read is left alone and backends start without variables.
	envStore, envErr := backendenv.Open(filepath.Join(o.StateDir, backendenv.FileName))
	if envErr != nil {
		fmt.Fprintln(os.Stderr, "后端环境变量文件无法读取，后端将不带环境变量启动，文件保持原样:", filepath.Join(o.StateDir, backendenv.FileName))
		envStore = nil
	}
	var a *agent.Agent
	if c.HasRole("agent") {
		// Registered before the agent's own Close, so the runner is released
		// only after exec and PTY executions have drained.
		runner, notes, unavailable := startSandbox(ctx, c, o.StateDir)
		if runner != nil {
			defer func() { runErr = errors.Join(runErr, closeSandbox(runner)) }()
		}
		a, e = agent.New(store, agent.WithBackendEnv(envStore))
		if e != nil {
			return e
		}
		a.SetAudit(log)
		a.SetSandbox(runnerOrNil(runner), notes...)
		a.SetSandboxUnavailable(unavailable)
		mode := c.Mesh.Mode
		if devices != nil {
			mode = c.Mesh.NetworkMode()
		}
		if o.Local {
			mode = "local"
		}
		a.SetNetwork(mode, self)
		if presence, ok := network.(mesh.Presence); ok {
			a.WatchPeers(presence.Online, 5*time.Second)
		}
		defer a.Close()
	}
	var accept hostclient.Accept
	if a != nil {
		accept = func(ctx context.Context, p identity.Principal, transport mcp.Transport) error {
			_, err := a.ConnectDevice(ctx, p, transport)
			return err
		}
		if devices != nil {
			devices.SetAgent(accept)
		}
	}
	servers := []*http.Server{}
	listeners := []net.Listener{}
	registry := newGatewayRegistry()
	management := new(sync.Mutex)
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	go store.Watch(watchCtx, time.Second)
	errc := make(chan error, 8)
	var wg sync.WaitGroup
	// roles starts, stops and moves the roles that follow the configuration; it exists once the
	// network is open.
	var roles *roleRuntime
	defer func() {
		if roles != nil {
			roles.close()
		}
		for _, g := range registry.all() {
			g.Close()
		}
		if a != nil {
			a.Close()
		}
		for _, s := range servers {
			_ = s.Close()
		}
		for _, l := range listeners {
			_ = l.Close()
		}
		wg.Wait()
	}()
	launch := func(listener net.Listener, handler http.Handler, label string, tlsConfig *tls.Config) {
		var connContext func(context.Context, net.Conn) context.Context
		if a != nil {
			connContext = a.ConnContext()
		}
		server := &http.Server{Handler: handler, ConnContext: connContext, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, TLSConfig: tlsConfig, ErrorLog: newHandshakeLog()}
		servers = append(servers, server)
		listeners = append(listeners, listener)
		wg.Add(1)
		go func() {
			defer wg.Done()
			var e error
			if tlsConfig != nil {
				e = server.ServeTLS(listener, "", "")
			} else {
				e = server.Serve(listener)
			}
			if e != nil && e != http.ErrServerClosed {
				select {
				case errc <- e:
				default:
				}
			}
		}()
		fmt.Fprintln(os.Stderr, label+": "+listener.Addr().String()+"/mcp")
	}
	if a != nil && devices == nil && !o.InternalAgent {
		var listener net.Listener
		auth := agent.Authenticate(agent.Local)
		if o.Local {
			address := o.Listen
			if address == "" {
				address = "127.0.0.1:7433"
			}
			host, _, err := net.SplitHostPort(address)
			if err != nil || host != "127.0.0.1" {
				return fmt.Errorf("本机模式必须监听 127.0.0.1")
			}
			listener, e = net.Listen("tcp", address)
		} else {
			listener, e = network.Listen(ctx)
			auth = network.Authenticate
		}
		if e != nil {
			return e
		}
		mux := http.NewServeMux()
		mux.Handle("/mcp", a.HTTP(auth))
		if !o.Local {
			mux.Handle("/control/drain", a.Control(auth, registry.drain))
		}
		var handler http.Handler = mux
		if lan, ok := network.(*mesh.LAN); ok {
			// Pairing handshakes reach only the pairing routes (docs/design/14-password-pairing.md).
			handler = lan.ServeAgent(mux)
		}
		launch(listener, handler, "Agent MCP", nil)
	}
	localPeer := mesh.Peer{}
	if a != nil {
		localPeer = mesh.Peer{ID: "self", Name: c.Node.Name, Online: true, Tags: self.Tags}
		if devices != nil {
			localPeer.ID = self.Node
		}
	}
	var discover gateway.Discover
	var changed <-chan struct{}
	if network != nil {
		discover = network.Peers
		if devices != nil {
			discover = func(ctx context.Context) ([]mesh.Peer, error) {
				peers, err := devices.Peers(ctx)
				if err != nil {
					return nil, err
				}
				out := make([]mesh.Peer, 0, len(peers))
				for _, peer := range peers {
					if peer.Online {
						out = append(out, peer)
					}
				}
				return out, nil
			}
		}
		if notifier, ok := network.(mesh.Notifier); ok {
			changed = notifier.Changed()
		}
	}
	gatewayChanged, ingressChanged := fanoutMeshChanges(watchCtx, changed)
	dialPeer := func(ctx context.Context, peer mesh.Peer, p gateway.Principal, opts mcpmux.Options) (*mcpmux.Bridge, error) {
		if peer.ID == localPeer.ID {
			principal := localAgentPrincipal(self, p)
			if p.ClientID != "" {
				principal.OAuthClient = p.ClientID
			}
			transport, e := a.Transport(ctx, principal)
			if e != nil {
				return nil, e
			}
			return mcpmux.Connect(ctx, transport, opts)
		}
		if network == nil {
			return nil, fmt.Errorf("尚未连接设备网络")
		}
		if devices != nil {
			transport, err := devices.Transport(ctx, peer, p.ClientID)
			if err != nil {
				return nil, err
			}
			return mcpmux.Connect(ctx, transport, opts)
		}
		return gateway.RemoteDial(network.HTTPClient(peer))(ctx, peer, p, opts)
	}
	// Both the catalogue refresh and the device info read dial through here; the pacing is per peer.
	dial := gateway.Paced(dialPeer, time.Now)
	if devices != nil {
		dial = dialPeer
	}
	var delegateGuard *delegateguard.Guard
	if a != nil {
		delegateGuard = a.DelegateGuard()
	}
	roles = newRoleRuntime(gatewayDeps{store: store, registry: registry, log: log, network: network, nodeID: self.Node, localPeer: localPeer, discover: discover, changed: gatewayChanged, dial: dial, mode: c.Mesh.Mode, delegateGuard: delegateGuard}, o.StateDir, func(e error) {
		select {
		case errc <- e:
		default:
		}
	})
	roles.configureIngress(ingressDeps{local: o.Local, self: self, stateDir: o.StateDir, passwordFile: o.PasswordFile, tunnelListen: o.TunnelListen}, c.HasRole("ingress") && !store.Get().HasRole("ingress"))
	roles.ingressDeps.changed = ingressChanged
	// Generations that take effect reach the running gateways; the agent re-reads its own sections
	// on every call. Sections in config.RestartPaths keep their startup values. The roles follow in
	// the worker, which starts below.
	unsubscribe := store.Subscribe(func(next *config.Config) {
		if devices != nil {
			devices.Reconfigure(next.Mesh)
		}
		if a != nil {
			setAgentNetwork(a, next, o.Local, self)
		}
		for _, g := range registry.all() {
			g.Reconfigure(next.Gateway.Quota, next.Gateway.ExposeBackends == "favorite")
			g.SetSurface(SurfaceFromConfig(next.Gateway))
		}
		roles.submit(next)
	})
	defer unsubscribe()
	if c.HasRole("gateway") {
		if e := roles.startGateway(c); e != nil {
			return e
		}
	}
	if c.HasRole("ingress") {
		if e := roles.startIngress(c); e != nil {
			return e
		}
	}
	_, serving := roles.gatewayListen()
	_, ingressServing := roles.ingressConfig()
	if len(servers) == 0 && !serving && !ingressServing && devices == nil {
		return fmt.Errorf("没有可启动的角色")
	}
	mode := c.Mesh.Mode
	if devices != nil {
		mode = c.Mesh.NetworkMode()
	}
	if o.Local {
		mode = "local"
	}
	// From here the roles follow the configuration. A generation that arrived while the node was
	// starting is applied first; applying the current one again does nothing if it changes nothing.
	roles.begin(watchCtx)
	roles.submit(store.Get())
	peerInfo := func() (map[string]gateway.DeviceInfo, bool) {
		if _, serving := roles.gatewayListen(); !serving {
			return nil, false
		}
		return readings(registry.all()), true
	}
	var pairing control.PairingAdmin
	if devices != nil {
		pairing = devicePairing{node: devices}
	}
	ciMgr, ciAccounts, stopCI := startCI(store, o.StateDir, c.Node.Name)
	defer stopCI()
	if devices != nil {
		devices.SetAdmin(deviceDrainControl(devices.Authenticate, c.Node.Name, self.Node, a, registry, management, func(bool) {
			if ciMgr != nil {
				ciMgr.SetDraining(true)
			}
		}))
	}
	defer startControl(controlDeps{management: management, ci: ciMgr, ciAccounts: ciAccounts, store: store, backendEnv: envStore, stateDir: o.StateDir, auditDir: auditDir, log: log, agent: a, network: network, self: self, mode: mode, allowSIDs: o.ControlAllowSIDs, pairing: pairing, peerInfo: peerInfo, roles: roles,
		isDraining: func() bool { return registry.draining(c.Node.Name) },
		drain: func(kill bool) {
			registry.drain(c.Node.Name)
			if ciMgr != nil {
				ciMgr.SetDraining(true)
			}
		},
		resume: func() {
			registry.resume(c.Node.Name, "")
			if ciMgr != nil {
				ciMgr.SetDraining(false)
			}
		}})()
	if accept != nil {
		var id *device.Identity
		if devices != nil {
			id = devices.Identity()
		}
		defer hostclient.Start(ctx, o.StateDir, id, accept, log)()
	}
	select {
	case <-ctx.Done():
		return nil
	case e := <-errc:
		return e
	}
}

// fanoutMeshChanges gives each role its own coalesced peer refresh notification.
func fanoutMeshChanges(ctx context.Context, source <-chan struct{}) (<-chan struct{}, <-chan struct{}) {
	if source == nil {
		return nil, nil
	}
	gatewayChanged, ingressChanged := make(chan struct{}, 1), make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-source:
				if !ok {
					return
				}
				for _, changed := range []chan struct{}{gatewayChanged, ingressChanged} {
					select {
					case changed <- struct{}{}:
					default:
					}
				}
			}
		}
	}()
	return gatewayChanged, ingressChanged
}

// runnerOrNil converts an absent runner to a nil interface value, never a typed nil.
func runnerOrNil(r l2Runner) sandbox.Runner {
	if r == nil {
		return nil
	}
	return r
}

// localAgentPrincipal applies the same ingress grant to same-process Agent calls.
func localAgentPrincipal(self identity.Principal, p gateway.Principal) identity.Principal {
	if p.Ingress {
		self.Tags = []string{"tag:ingress"}
	}
	self.Delegated = p.Delegated
	return self
}

func setAgentNetwork(a *agent.Agent, cfg *config.Config, local bool, self identity.Principal) {
	mode := cfg.Mesh.NetworkMode()
	if local {
		mode = "local"
	}
	a.SetNetwork(mode, self)
}
