package hosted

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/hostaccount"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

const (
	connectTTL      = 10 * time.Minute
	connectRetry    = time.Minute
	connectCapacity = 2048
	connectAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

	connectStartsPerMinute    = 240
	connectPollsPerMinute     = 60
	connectMissesPerMinute    = 1200
	connectApprovalsPerMinute = 60
)

var errConnectCode = errors.New("invalid_connect_code")

type connectChallenge struct {
	Code       string    `json:"code"`
	DeviceCode string    `json:"device_code"`
	ExpiresAt  time.Time `json:"expires_at"`
	Interval   int       `json:"interval"`
}

type connectResult struct {
	URL   string `json:"url"`
	Email string `json:"email"`
}

type connectSession struct {
	codeHash   string
	expires    time.Time
	approving  bool
	result     connectResult
	retryUntil time.Time
	polls      attempt
}

func (s *connectSession) expired(now time.Time) bool {
	return !now.Before(s.expires) || !s.retryUntil.IsZero() && !now.Before(s.retryUntil)
}

// The two indexes point at the same session. Only the device can retrieve a
// link. The browser code stays reserved through approval and recovery.
type connectStore struct {
	mu               sync.Mutex
	now              func() time.Time
	byCode, byDevice map[string]*connectSession
	starts, misses   attempt
	approvals        map[string]attempt
	issuing          sync.WaitGroup
	done             chan struct{}
}

func newConnectStore(ctx context.Context) *connectStore {
	c := &connectStore{
		now:       time.Now,
		done:      make(chan struct{}),
		approvals: make(map[string]attempt),
		byCode:    make(map[string]*connectSession),
		byDevice:  make(map[string]*connectSession),
	}
	go func() {
		defer close(c.done)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				c.mu.Lock()
				c.byCode, c.byDevice, c.approvals = nil, nil, nil
				c.mu.Unlock()
				c.issuing.Wait()
				return
			case <-ticker.C:
				c.mu.Lock()
				c.sweep(c.now())
				c.mu.Unlock()
			}
		}
	}()
	return c
}

func (c *connectStore) sweep(now time.Time) {
	for key, s := range c.byDevice {
		if !now.Before(s.expires) {
			delete(c.byDevice, key)
			delete(c.byCode, s.codeHash)
		} else if s.expired(now) {
			// Retire the link but reserve the code for the full ten minutes.
			s.result = connectResult{}
		}
	}
	for tenant, a := range c.approvals {
		if now.Sub(a.start) >= time.Minute {
			delete(c.approvals, tenant)
		}
	}
}

// Many devices share one reverse proxy. Budget starts and unknown polls
// separately, then charge known polls per session and approvals per tenant.
func (a *attempt) take(now time.Time, perMinute int) bool {
	if now.Sub(a.start) >= time.Minute {
		*a = attempt{start: now}
	}
	if a.n >= perMinute {
		return false
	}
	a.n++
	return true
}

func newConnectCode() string {
	var code [10]byte
	rand.Read(code[:])
	for i := range code {
		// Rejection sampling keeps every character equally likely.
		for int(code[i]) >= 256-256%len(connectAlphabet) {
			rand.Read(code[i : i+1])
		}
		code[i] = connectAlphabet[int(code[i])%len(connectAlphabet)]
	}
	return string(code[:])
}

func (c *connectStore) start() (connectChallenge, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.byDevice == nil || !c.starts.take(now, connectStartsPerMinute) {
		return connectChallenge{}, false
	}
	if len(c.byDevice) >= connectCapacity {
		c.sweep(now)
		if len(c.byDevice) >= connectCapacity {
			return connectChallenge{}, false
		}
	}
	for {
		code := newConnectCode()
		var secret [32]byte
		rand.Read(secret[:])
		deviceCode := base64.RawURLEncoding.EncodeToString(secret[:])
		codeHash, deviceHash := hostwire.TokenHash(code), hostwire.TokenHash(deviceCode)
		if c.byCode[codeHash] != nil || c.byDevice[deviceHash] != nil {
			continue
		}
		s := &connectSession{codeHash: codeHash, expires: now.Add(connectTTL)}
		c.byCode[codeHash], c.byDevice[deviceHash] = s, s
		return connectChallenge{Code: code, DeviceCode: deviceCode, ExpiresAt: s.expires.UTC(), Interval: 2}, true
	}
}

func (c *connectStore) poll(deviceCode string) (connectResult, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	s := c.byDevice[hostwire.TokenHash(deviceCode)]
	if s == nil || s.expired(now) {
		if !c.misses.take(now, connectMissesPerMinute) {
			return connectResult{}, 429
		}
		return connectResult{}, 410
	}
	if !s.polls.take(now, connectPollsPerMinute) {
		return connectResult{}, 429
	}
	if s.result.URL == "" {
		return connectResult{}, 202
	}
	if s.retryUntil.IsZero() {
		s.retryUntil = now.Add(connectRetry)
	}
	return s.result, 200
}

// Reserve the code before touching tenant storage. Concurrent polls can still
// see pending while the registry commits the single invite.
func (c *connectStore) claim(code, tenantID string) (*connectSession, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	a, known := c.approvals[tenantID]
	if c.approvals == nil || (!known && len(c.approvals) >= connectCapacity) || !a.take(now, connectApprovalsPerMinute) {
		return nil, 429
	}
	c.approvals[tenantID] = a
	s := c.byCode[hostwire.TokenHash(code)]
	if s == nil || s.expired(now) || s.approving || s.result.URL != "" {
		return nil, 409
	}
	s.approving = true
	c.issuing.Add(1)
	return s, 200
}

func (c *connectStore) validClaim(s *connectSession) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byCode[s.codeHash] == s && s.approving && !s.expired(c.now())
}

func (c *connectStore) finish(s *connectSession, result connectResult) {
	c.mu.Lock()
	s.approving, s.result = false, result
	c.mu.Unlock()
	c.issuing.Done()
}

// A connect request is exactly {} or one named string. JSON v2 rejects
// duplicate keys and trailing values. Pointers distinguish null from "".
func readConnect(r *http.Request, field string) (string, bool) {
	if r.URL.ForceQuery || r.URL.RawQuery != "" || len(r.Header.Values("Content-Type")) != 1 {
		return "", false
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		return "", false
	}
	var body map[string]*string
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1025))
	if err != nil || len(raw) > 1024 || json.Unmarshal(raw, &body) != nil || body == nil {
		return "", false
	}
	if field == "" {
		return "", len(body) == 0
	}
	if len(body) != 1 || body[field] == nil {
		return "", false
	}
	return *body[field], true
}

func rejectConnectLimit(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	reject(w, 429, "rate_limited")
}

func (p *Platform) connectDevice(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Origin")) != 0 {
		reject(w, 403, "invalid_origin")
		return
	}
	if r.URL.Path == "/v1/connect/start" {
		if _, ok := readConnect(r, ""); !ok {
			reject(w, 400, "invalid_request")
			return
		}
		challenge, ok := p.connect.start()
		if !ok {
			rejectConnectLimit(w)
			return
		}
		respond(w, 201, challenge)
		return
	}
	deviceCode, ok := readConnect(r, "device_code")
	if !ok {
		reject(w, 400, "invalid_request")
		return
	}
	result, status := p.connect.poll(deviceCode)
	switch status {
	case 200:
		respond(w, 200, result)
	case 202:
		respond(w, 202, map[string]bool{"pending": true})
	case 410:
		reject(w, 410, "connect_expired")
	case 429:
		rejectConnectLimit(w)
	}
}

func (p *Platform) approveConnect(w http.ResponseWriter, r *http.Request, a hostaccount.Account) {
	if len(r.Header.Values("Origin")) != 1 {
		reject(w, 403, "invalid_origin")
		return
	}
	code, ok := readConnect(r, "code")
	if !ok {
		reject(w, 400, "invalid_request")
		return
	}
	s, status := p.connect.claim(code, a.TenantID)
	switch status {
	case 429:
		rejectConnectLimit(w)
		return
	case 409:
		reject(w, 409, errConnectCode.Error())
		return
	}
	t, err := p.getTenant(a.TenantID)
	if err != nil {
		p.connect.finish(s, connectResult{})
		reject(w, 503, "tenant_unavailable")
		return
	}
	invite, err := p.issueBootstrap(t, s)
	if err != nil {
		p.connect.finish(s, connectResult{})
		rejectBootstrap(w, err)
		return
	}
	p.connect.finish(s, connectResult{URL: invite.URL, Email: a.Email})
	respond(w, 200, map[string]bool{"ok": true})
}
