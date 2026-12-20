package saaslogin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saaswire"
	"golang.org/x/oauth2"
)

// CloudAuthorization lives for a single browser confirmation. Only the public
// authorization URL and expiry are sent to the owner's management session.
type CloudAuthorization struct {
	URL                           string
	ExpiresAt                     time.Time
	a                             *account
	client                        *http.Client
	state, verifier, redirect, id string
}

func (*CloudAuthorization) String() string   { return "[connector authorization]" }
func (*CloudAuthorization) GoString() string { return "[connector authorization]" }

func BeginCloud(ctx context.Context, b hostwire.Binding, id *device.Identity) (*CloudAuthorization, error) {
	if id == nil || b.DeviceID == "" || id.ID != b.DeviceID {
		return nil, errTarget
	}
	a, err := defaultClient.account(b.Server, b.TenantID)
	if err != nil {
		return nil, err
	}
	tr := hostwire.Link{Server: b.Server, FP: b.FP}.Transport(id)
	c := &CloudAuthorization{a: a, client: newClient(tr, nil).http, state: randomValue(), verifier: oauth2.GenerateVerifier(), redirect: b.Server + "/v1/connector/" + b.TenantID + "/callback"}
	if err = c.begin(ctx, b.DeviceID); err != nil {
		tr.CloseIdleConnections()
		return nil, err
	}
	return c, nil
}
func (c *CloudAuthorization) begin(ctx context.Context, deviceID string) error {
	if err := c.a.discover(ctx); err != nil {
		return err
	}
	id, err := c.a.registerClient(ctx, c.redirect, "XMesh SaaS Connector · "+deviceID)
	if err != nil {
		return err
	}
	c.id = id
	result, err := c.request(ctx, "start")
	if err != nil {
		return err
	}
	if result.State != "authorizing" || result.ExpiresAt == nil || result.Code != "" || !result.ExpiresAt.After(time.Now()) || time.Until(*result.ExpiresAt) > 6*time.Minute {
		return errResponse
	}
	c.ExpiresAt = *result.ExpiresAt
	config := oauth2.Config{ClientID: id, RedirectURL: c.redirect, Endpoint: oauth2.Endpoint{AuthURL: c.a.issuer + "/oauth/authorize"}}
	c.URL = config.AuthCodeURL(c.state, oauth2.S256ChallengeOption(c.verifier), oauth2.SetAuthURLParam("resource", c.a.issuer+"/mcp"))
	return nil
}
func (c *CloudAuthorization) request(ctx context.Context, op string) (saaswire.ConnectorGrant, error) {
	var result saaswire.ConnectorGrant
	data, _ := json.Marshal(saaswire.ConnectorRequest{State: c.state})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimSuffix(c.redirect, "callback")+op, strings.NewReader(string(data)))
	if err != nil {
		return result, errTarget
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client.Do(req)
	if err != nil {
		return result, errNetwork
	}
	defer res.Body.Close()
	if res.StatusCode == 410 {
		return result, ErrLoginRequired
	}
	if res.StatusCode >= 500 || res.StatusCode == 429 {
		return result, errNetwork
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 2049))
	if err != nil || len(raw) > 2048 || res.StatusCode != 200 || !saaswire.Decode(raw, &result) {
		return result, errResponse
	}
	return result, nil
}
func (c *CloudAuthorization) Wait(ctx context.Context) (*Session, error) {
	defer c.client.CloseIdleConnections()
	ctx, cancel := context.WithDeadline(ctx, c.ExpiresAt)
	defer cancel()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
		v, err := c.request(ctx, "poll")
		if errors.Is(err, errNetwork) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if v.State == "authorizing" && v.Code == "" {
			continue
		}
		if v.State != "approved" || len(v.Code) != 43 || !opaque.MatchString(v.Code) {
			return nil, errResponse
		}
		a := c.a
		if err = a.lock(ctx); err != nil {
			return nil, err
		}
		defer a.unlock()
		cred, err := a.exchange(ctx, c.id, randomValue(), url.Values{"grant_type": {"authorization_code"}, "redirect_uri": {c.redirect}, "code": {v.Code}, "code_verifier": {c.verifier}})
		if err != nil {
			return nil, err
		}
		return a.activate(cred), nil
	}
}

// OpenCloudConsent only launches an issuer and callback from the saved binding.
func OpenCloudConsent(ctx context.Context, origin, tenant, target string) error {
	a, err := defaultClient.account(origin, tenant)
	if err != nil {
		return err
	}
	u, err := url.Parse(target)
	if err != nil || u.User != nil || u.Fragment != "" || u.RawPath != "" || u.Scheme+"://"+u.Host+u.Path != a.issuer+"/oauth/authorize" {
		return errTarget
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) != 7 || q.Get("redirect_uri") != origin+"/v1/connector/"+tenant+"/callback" || q.Get("resource") != a.issuer+"/mcp" || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || len(q.Get("state")) != 43 || len(q.Get("code_challenge")) != 43 || !opaque.MatchString(q.Get("client_id")) {
		return errTarget
	}
	for _, v := range q {
		if len(v) != 1 {
			return errTarget
		}
	}
	return a.client.open(ctx, target)
}
