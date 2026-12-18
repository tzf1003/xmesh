package hostclient

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/audit"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/identity"
)

// Accept attaches a logical session to the Agent already running on this device.
type Accept func(context.Context, identity.Principal, mcp.Transport) error

func relayURL(b hostwire.Binding) string {
	return "wss://" + strings.TrimPrefix(b.Server, "https://") + "/v1/relay/" + b.TenantID + devicelink.LinkPath
}

func dialRelay(ctx context.Context, b hostwire.Binding, id *device.Identity, revoked context.CancelFunc) (*websocket.Conn, error) {
	link := hostwire.Link{Server: b.Server, FP: b.FP}
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: link.TLSConfig(id), Proxy: http.ProxyFromEnvironment,
			TLSHandshakeTimeout: 8 * time.Second, ResponseHeaderTimeout: 10 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	conn, resp, err := websocket.Dial(ctx, relayURL(b), &websocket.DialOptions{
		HTTPClient: client, Subprotocols: []string{devicelink.Subprotocol},
	})
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			revoked()
		}
		return nil, devicelink.ErrUnavailable
	}
	if conn.Subprotocol() != devicelink.Subprotocol {
		_ = conn.CloseNow()
		return nil, devicelink.ErrUnavailable
	}
	return conn, nil
}

// The binding is the persistent grant. Each activation gets a private snapshot
// containing exactly its server, even when two tenants share a relay identity.
func relayTrust(ctx context.Context, dir string, peer device.Document) (*device.TrustStore, error) {
	tmp, err := os.MkdirTemp(dir, ".trust-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	trust, err := device.OpenTrust(tmp)
	if err != nil {
		return nil, err
	}
	if err := trust.Grant(ctx, peer, []string{"tag:ingress"}, nil); err != nil {
		return nil, err
	}
	return trust, nil
}

func startRelay(ctx context.Context, stateDir string, id *device.Identity, b hostwire.Binding, accept Accept, log *audit.Logger, revoked context.CancelFunc) (func(), error) {
	if id == nil {
		var err error
		load, cancel := context.WithTimeout(ctx, time.Second)
		id, err = device.LoadIdentity(load, stateDir)
		cancel()
		if err != nil {
			return nil, err
		}
	}
	if b.DeviceID != id.ID || accept == nil {
		return nil, device.ErrUntrusted
	}
	trust, err := relayTrust(ctx, hostedDir(stateDir), b.Peer)
	if err != nil {
		return nil, err
	}
	dir := device.NewDirectory(ctx, trust, id.ID)
	if err := dir.SetProvider(device.ServerRelay, 1, true); err != nil {
		dir.Close()
		return nil, err
	}
	address := relayURL(b)
	manager, err := devicelink.NewManager(ctx, devicelink.Options{
		Identity: id, Trust: trust, Directory: dir,
		PathOrder: func() []device.PathKind { return []device.PathKind{device.ServerRelay} },
		Dial: func(ctx context.Context, peer string, path device.Path) (*websocket.Conn, error) {
			if peer != b.Peer.DeviceID || path.Kind != device.ServerRelay || path.Address != address {
				return nil, device.ErrUntrusted
			}
			if err := id.Refresh(ctx, stateDir); err != nil {
				return nil, err
			}
			return dialRelay(ctx, b, id, revoked)
		},
		Accept: func(ctx context.Context, p identity.Principal, s *devicelink.Session) error {
			if p.Node != b.Peer.DeviceID || p.OAuthClient == "" || len(p.Tags) != 1 || p.Tags[0] != "tag:ingress" {
				return device.ErrUntrusted
			}
			return accept(ctx, p, &devicelink.Transport{Session: s})
		},
		OnActivity: func(a devicelink.Activity) {
			if a.State == "revoked" {
				revoked()
			}
			if log != nil && a.State != "unstable" {
				_ = log.Event("device_link_"+a.State, id.ID+"/connectivity", "", a.DeviceID, "device.link.server_relay.out")
			}
		},
	})
	if err != nil {
		dir.Close()
		return nil, err
	}
	closeRelay := func() {
		_ = manager.Close()
		dir.Close()
	}
	if err := manager.MaintainRelay(b.Peer.DeviceID, address); err != nil {
		closeRelay()
		return nil, err
	}
	return closeRelay, nil
}
