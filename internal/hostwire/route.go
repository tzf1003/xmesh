package hostwire

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Route selects the bound platform connection. The default private-direct
// route uses the regular management and relay paths alongside device QUIC.
type Route struct {
	Kind string `json:"kind"`
}

type routeKey struct{}

type activeRoute struct {
	ctx     context.Context
	binding Binding
}

var errRoute = errors.New("平台连接方式或设备绑定无效")

// StartRoute scopes management, negotiation and relay requests to one redeemed
// binding. Stop closes active upgrades as well as pending requests.
func StartRoute(ctx context.Context, route Route, b Binding, id *device.Identity) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if id == nil || b.DeviceID != id.ID || b.Peer.DeviceID == id.ID || b.Peer.Validate() != nil ||
		!ValidTenant(b.TenantID) || !ValidOrigin(b.Server) || !fpPattern.MatchString(b.FP) {
		return nil, nil, errRoute
	}
	switch route.Kind {
	case "", "private-direct", "relay", "auto":
	default:
		return nil, nil, errRoute
	}
	child, cancel := context.WithCancel(ctx)
	r := &activeRoute{ctx: child, binding: b}
	return context.WithValue(child, routeKey{}, r), cancel, nil
}

func (a *activeRoute) check(t *DeviceTransport, r *http.Request) error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	b := a.binding
	if t.id == nil || t.id.ID != b.DeviceID || t.server != b.Server || t.fp != b.FP || !relayRequest(r, b.TenantID) {
		return errRoute
	}
	return nil
}

func relayRequest(r *http.Request, tenant string) bool {
	u := r.URL
	if u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || len(r.Header.Values("Origin")) != 0 {
		return false
	}
	if saaswire.IsConnectorDevicePath(u.Path, tenant) {
		return r.Method == http.MethodPost && r.Header.Get("Upgrade") == ""
	}
	base := "/v1/relay/" + tenant
	switch u.Path {
	case base + "/negotiate":
		return r.Method == http.MethodPost && r.Header.Get("Upgrade") == ""
	case base + "/private":
		if r.Header.Get("Upgrade") == "" {
			return r.Method == http.MethodGet
		}
	}
	if r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!strings.EqualFold(r.Header.Get("Connection"), "Upgrade") || len(r.Header.Values("Sec-WebSocket-Protocol")) != 1 {
		return false
	}
	proto := r.Header.Get("Sec-WebSocket-Protocol")
	return u.Path == base+devicelink.LinkPath && proto == devicelink.Subprotocol ||
		u.Path == base+"/agent" && (proto == saaswire.Protocol || proto == saaswire.ProtocolV2) ||
		u.Path == base+"/private" && proto == saaswire.PrivateProtocol
}
