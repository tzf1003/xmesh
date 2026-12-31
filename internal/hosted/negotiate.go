package hosted

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// One operation per lease. The same one-shot slot protects both QUIC and
// relay redemption. All mutable fields are protected by tenant.enrollment.
type lease struct {
	ticket                                  saaswire.Ticket
	check                                   func() bool
	channel                                 *agentChannel
	ctx                                     context.Context
	cancel                                  context.CancelFunc
	used, relay, callerJoined, targetJoined bool
	pair                                    chan net.Conn
	pipe                                    context.Context
	closePipe                               context.CancelFunc
}

func (t *tenant) closeLeasesLocked(id string) {
	for key, l := range t.leases {
		c := l.ticket.Claims
		if c.Target != id && c.Caller != id {
			continue
		}
		delete(t.leases, key)
		l.cancel()
		if c.Caller == id && c.Target != id && l.channel.ctx.Err() == nil {
			// Interrupt the active stream at its destination even when a client stops
			// cooperating. A failed delivery tears down the associated control cycle.
			go func() {
				if saaswire.Send(l.channel.ctx, l.channel.conn, saaswire.Command{ID: c.Session, Action: "link.cancel", Input: json.RawMessage(`{}`)}) != nil {
					l.channel.cancel()
				}
			}()
		}
	}
}
func (t *tenant) newLease(c saaswire.Claims, check func() bool) (*lease, error) {
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	ch := t.agents[c.Target]
	grant, ok := t.trust.Find(c.Target)
	if !ok || len(t.leases) >= 256 || ch == nil || ch.ctx.Err() != nil || !t.reg.active(t.id, c.Target) || (t.agents[c.Caller] == nil || !t.reg.active(t.id, c.Caller)) {
		return nil, errInvalid
	}
	c.Tenant = t.id
	c.Alias = grant.Alias
	ticket, err := saaswire.Issue(t.identity, c, time.Now())
	if err != nil {
		return nil, err
	}
	id := ticket.Claims.Session
	ctx, cancel := context.WithDeadline(ch.ctx, time.Unix(ticket.Claims.Expires, 0))
	l := &lease{ticket: ticket, ctx: ctx, cancel: cancel, channel: ch, check: check, pair: make(chan net.Conn)}
	l.pipe, l.closePipe = context.WithCancel(ctx)
	t.leases[id] = l
	context.AfterFunc(ctx, func() {
		t.enrollment.Lock()
		defer t.enrollment.Unlock()
		if t.leases[id] == l {
			delete(t.leases, id)
		}
	})
	return l, nil
}
func (t *tenant) signal(ctx context.Context, l *lease, action string, in, out any) bool {
	ch := l.channel
	if !ch.reserve() {
		return false
	}
	defer ch.release()
	b, err := json.Marshal(in)
	if err != nil || l.ctx.Err() != nil {
		return false
	}
	reply := t.exchange(ctx, l.ticket.Claims.Target, ch, saaswire.Command{ID: l.ticket.Claims.Session, Action: action, Input: b})
	return reply.Error == "" && saaswire.Decode(reply.Result, out) && l.ctx.Err() == nil
}

func (p *Platform) privatePeer(r *http.Request) (*tenant, string) {
	if len(r.TLS.PeerCertificates) != 1 || len(r.Header.Values("Origin")) != 0 || r.URL.RawQuery != "" {
		return nil, ""
	}
	t, err := p.getTenant(r.PathValue("tenant"))
	if err != nil {
		return nil, ""
	}
	g, err := t.trust.VerifyCertificate(r.TLS.PeerCertificates[0], "")
	if err != nil || !t.reg.active(t.id, g.Document.DeviceID) || !t.inPlan(g.Document.DeviceID) {
		return nil, ""
	}
	return t, g.Document.DeviceID
}
func candidatesOK(c []string) bool {
	if len(c) > 8 {
		return false
	}
	for _, s := range c {
		ap, e := netip.ParseAddrPort(s)
		if e != nil || ap.Port() == 0 || ap.Addr().Zone() != "" || ap.Addr().IsUnspecified() || ap.Addr().IsMulticast() {
			return false
		}
	}
	return true
}
func (p *Platform) negotiate(w http.ResponseWriter, r *http.Request) {
	t, id := p.privatePeer(r)
	if t == nil {
		reject(w, 401, "device_identity_required")
		return
	}
	var req saaswire.Signal
	if !readJSON(r, &req) || !candidatesOK(req.Candidates) {
		reject(w, 400, "invalid_request")
		return
	}
	out := saaswire.SignalResult{OK: true}
	info := TenantContext{TenantID: t.id, DeviceID: id}
	switch req.Op {
	case "devices", "call", "catalog":
		tok, ok := t.auth.Authenticate(r)
		if !ok || len(r.Header.Values("Authorization")) != 1 || tok.Family == "" || !oauth.Allows(tok.Scopes, "", "devices_list", "") {
			reject(w, 401, "login_required")
			return
		}
		if !t.admit(r.Context(), info, "private."+req.Op) {
			reject(w, 403, "policy_denied")
			return
		}
		if req.Op == "devices" {
			for _, d := range t.devices() {
				t.enrollment.Lock()
				ch := t.agents[d.ID]
				t.enrollment.Unlock()
				online := ch != nil && ch.ctx.Err() == nil && t.inPlan(d.ID)
				out.Devices = append(out.Devices, saaswire.Device{ID: d.ID, Name: d.Name, Online: online, Private: online})
			}
			break
		}
		if !t.inPlan(req.Target) {
			reject(w, 409, "agent_unavailable")
			return
		}
		l, err := t.newLease(saaswire.Claims{Caller: id, Target: req.Target, Client: tok.ClientID, Purpose: req.Op, Scopes: tok.Scopes, Expires: tok.Expires.Unix()}, t.auth.AccessCheck(r, tok))
		if err != nil {
			reject(w, 409, "agent_unavailable")
			return
		}
		var target struct {
			Candidates []string `json:"candidates"`
		}
		if !t.signal(r.Context(), l, "link.prepare", saaswire.Offer{Ticket: l.ticket, Candidates: req.Candidates}, &target) || !candidatesOK(target.Candidates) {
			l.cancel()
			reject(w, 409, "agent_unavailable")
			return
		}
		out.Offer = &saaswire.Offer{Ticket: l.ticket, Candidates: target.Candidates}
	case "fallback", "redeem", "finish":
		t.enrollment.Lock()
		l := t.leases[req.Session]
		if l == nil || l.ctx.Err() != nil {
			t.enrollment.Unlock()
			reject(w, 403, "invalid_ticket")
			return
		}
		c := l.ticket.Claims
		info.DeviceID = c.Target
		info.TraceID = c.Session
		switch req.Op {
		case "fallback":
			if id != c.Caller || l.relay || l.used || !l.check() {
				t.enrollment.Unlock()
				reject(w, 403, "invalid_ticket")
				return
			}
			l.relay = true
			t.enrollment.Unlock()
			if !t.signal(r.Context(), l, "link.relay", l.ticket, &struct{}{}) {
				l.cancel()
				reject(w, 409, "agent_unavailable")
				return
			}
		case "redeem":
			if l.used || id != c.Target || !l.check() || (req.Path != "relay" && req.Path != "direct") || (req.Path == "relay") != l.relay || (!t.reg.active(t.id, c.Caller) || !t.inPlan(c.Caller)) {
				t.enrollment.Unlock()
				reject(w, 403, "invalid_ticket")
				return
			}
			l.used = true
			t.enrollment.Unlock()
			if !t.admit(r.Context(), info, "private.redeem") || c.Purpose == "call" && t.billing.Admit(t.id) != nil {
				l.cancel()
				reject(w, 429, "quota_unavailable")
				return
			}
		case "finish":
			if !l.used || id != c.Target || req.Rx < 0 || req.Tx < 0 || req.Rx > 128<<20 || req.Tx > 128<<20 {
				t.enrollment.Unlock()
				reject(w, 403, "invalid_ticket")
				return
			}
			delete(t.leases, req.Session)
			t.enrollment.Unlock()
			defer l.cancel()
			ev := UsageEvent{TenantContext: info, ToolGroup: c.Purpose, Client: "本地连接器", RxBytes: req.Rx, TxBytes: req.Tx, Duration: time.Since(time.Unix(c.Issued, 0))}
			if t.usage != nil {
				t.usage(ev)
			}
			// The call itself is encrypted between the two devices, so the
			// history lists the session without a tool name.
			if c.Purpose == "call" && t.control != nil {
				t.control.recordCall(ev)
			}
			if t.billing.Record(t.id, req.Rx, req.Tx) != nil {
				slog.Warn("usage write failed")
			}
			slog.Info("private session", "trace_id", c.Session, "purpose", c.Purpose, "relay", l.relay, "rx_bytes", req.Rx, "tx_bytes", req.Tx)
		}
	default:
		reject(w, 400, "invalid_request")
		return
	}
	respond(w, 200, out)
}

// Pair already enrolled devices for a single session. Endpoints run their own
// mutually pinned TLS 1.3 inside the pipe. No arbitrary destination is accepted.
func (p *Platform) privateRelay(w http.ResponseWriter, r *http.Request) {
	t, id := p.privatePeer(r)
	if t == nil || r.Method != "GET" || r.Header.Get("Sec-WebSocket-Protocol") != saaswire.PrivateProtocol {
		reject(w, 401, "device_identity_required")
		return
	}
	role := r.Header.Get("X-XMesh-Side")
	target := role == "target"
	t.enrollment.Lock()
	l := t.leases[r.Header.Get("X-XMesh-Session")]
	if l == nil || l.ctx.Err() != nil || !l.relay || l.used || target && (l.targetJoined || id != l.ticket.Claims.Target) || !target && (role != "caller" || l.callerJoined || id != l.ticket.Claims.Caller) {
		t.enrollment.Unlock()
		reject(w, 403, "invalid_ticket")
		return
	}
	if target {
		l.targetJoined = true
	} else {
		l.callerJoined = true
	}
	t.enrollment.Unlock()
	defer l.closePipe()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{saaswire.PrivateProtocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	wire := websocket.NetConn(l.pipe, ws, websocket.MessageBinary)
	ws.SetReadLimit(64 << 10)
	if target {
		select {
		case l.pair <- wire:
			<-l.pipe.Done()
		case <-l.pipe.Done():
		}
		return
	}
	select {
	case <-l.pipe.Done():
		return
	case other := <-l.pair:
		copyPipe := func(out, in net.Conn) { defer l.closePipe(); _, _ = io.Copy(out, io.LimitReader(in, 128<<20)) }
		go copyPipe(other, wire)
		copyPipe(wire, other)
	}
}
