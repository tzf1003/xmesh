package saaslogin

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

var (
	errNetwork  = errors.New("无法安全连接授权服务器，请检查网络与 HTTPS 证书")
	errResponse = errors.New("授权服务器响应无效，请核对平台和租户")
	errDiscover = errors.New("授权服务器信息与绑定租户或 MCP 资源不一致")
	errDenied   = errors.New("浏览器授权未完成，请重新登录")
)

// All endpoints are derived from the verified issuer. Metadata is compared,
// never followed. Errors from the wire may include sensitive response bodies.
func (a *account) request(ctx context.Context, endpoint, contentType, body string, want int, result any) error {
	method := http.MethodGet
	if contentType != "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(body))
	if err != nil {
		return errTarget
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := a.client.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errNetwork
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return errors.New("平台授权请求过于频繁，请稍后重试")
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errResponse
	}
	const maxResponse = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return errResponse
	}
	if resp.StatusCode != want {
		var failure struct {
			Code string `json:"error"`
		}
		if endpoint == a.issuer+"/oauth/token" && (resp.StatusCode == 400 || resp.StatusCode == 401) &&
			jsonv2.Unmarshal(raw, &failure) == nil && (failure.Code == "invalid_grant" || failure.Code == "invalid_client") {
			return ErrLoginRequired
		}
		return errResponse
	}
	if jsonv2.Unmarshal(raw, result) != nil {
		return errResponse
	}
	return nil
}

func (a *account) discover(ctx context.Context) error {
	origin, tenant, _ := strings.Cut(a.issuer, "/t/")
	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
		Methods  []string `json:"bearer_methods_supported"`
	}
	if err := a.request(ctx, origin+"/.well-known/oauth-protected-resource/t/"+tenant+"/mcp", "", "", 200, &resource); err != nil {
		return err
	}
	if resource.Resource != a.issuer+"/mcp" || !slices.Equal(resource.Servers, []string{a.issuer}) || !slices.Contains(resource.Methods, "header") {
		return errDiscover
	}
	var meta struct {
		Issuer    string   `json:"issuer"`
		Authorize string   `json:"authorization_endpoint"`
		Token     string   `json:"token_endpoint"`
		Register  string   `json:"registration_endpoint"`
		Challenge []string `json:"code_challenge_methods_supported"`
		Grants    []string `json:"grant_types_supported"`
		Responses []string `json:"response_types_supported"`
		Methods   []string `json:"token_endpoint_auth_methods_supported"`
		ISS       bool     `json:"authorization_response_iss_parameter_supported"`
	}
	if err := a.request(ctx, origin+"/.well-known/oauth-authorization-server/t/"+tenant, "", "", 200, &meta); err != nil {
		return err
	}
	if meta.Issuer != a.issuer || meta.Authorize != a.issuer+"/oauth/authorize" || meta.Token != a.issuer+"/oauth/token" ||
		meta.Register != a.issuer+"/oauth/register" || !meta.ISS || !slices.Contains(meta.Challenge, "S256") ||
		!slices.Contains(meta.Grants, "authorization_code") || !slices.Contains(meta.Grants, "refresh_token") ||
		!slices.Contains(meta.Responses, "code") || !slices.Contains(meta.Methods, "none") {
		return errDiscover
	}
	return nil
}

func (a *account) register(ctx context.Context, redirect string) (string, error) {
	return a.registerClient(ctx, redirect, "XMesh SaaS Connector")
}

func (a *account) registerClient(ctx context.Context, redirect, name string) (string, error) {
	data, err := json.Marshal(map[string]any{
		"client_name": name, "redirect_uris": []string{redirect},
		"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"},
	})
	if err != nil {
		return "", errTarget
	}
	var reg struct {
		ID        string   `json:"client_id"`
		Secret    string   `json:"client_secret"`
		Redirects []string `json:"redirect_uris"`
		Method    string   `json:"token_endpoint_auth_method"`
	}
	if err := a.request(ctx, a.issuer+"/oauth/register", "application/json", string(data), 201, &reg); err != nil {
		return "", err
	}
	if !opaque.MatchString(reg.ID) || reg.Secret != "" || reg.Method != "none" || !slices.Equal(reg.Redirects, []string{redirect}) {
		return "", errResponse
	}
	return reg.ID, nil
}

func (a *account) authorize(ctx context.Context, out io.Writer) (*credential, error) {
	if err := a.discover(ctx); err != nil {
		return nil, err
	}
	state, verifier := randomValue(), oauth2.GenerateVerifier()
	callback, err := newCallback(a.issuer, state)
	if err != nil {
		return nil, err
	}
	defer callback.close()
	id, err := a.register(ctx, callback.redirect)
	if err != nil {
		return nil, err
	}
	conf := oauth2.Config{ClientID: id, RedirectURL: callback.redirect, Endpoint: oauth2.Endpoint{AuthURL: a.issuer + "/oauth/authorize"}}
	target := conf.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("resource", a.issuer+"/mcp"))
	code, err := callback.wait(ctx, a.client.open, target, out)
	if err != nil {
		return nil, err
	}
	return a.exchange(ctx, id, randomValue(), url.Values{
		"grant_type": {"authorization_code"}, "redirect_uri": {callback.redirect},
		"code": {code}, "code_verifier": {verifier},
	})
}

// Both grants use a public client and exactly the same RFC 8707 resource.
// One POST per exchange keeps a rotated refresh token single-use.
func (a *account) exchange(ctx context.Context, id, local string, form url.Values) (*credential, error) {
	form.Set("client_id", id)
	form.Set("resource", a.issuer+"/mcp")
	var token struct {
		Type     string `json:"token_type"`
		Access   string `json:"access_token"`
		Refresh  string `json:"refresh_token"`
		Lifetime int64  `json:"expires_in"`
		Error    string `json:"error"`
	}
	started := a.client.now()
	if err := a.request(ctx, a.issuer+"/oauth/token", "application/x-www-form-urlencoded", form.Encode(), 200, &token); err != nil {
		return nil, err
	}
	if token.Error != "" || !strings.EqualFold(token.Type, "Bearer") || !opaque.MatchString(token.Access) || !opaque.MatchString(token.Refresh) ||
		token.Access == token.Refresh || token.Refresh == form.Get("refresh_token") || token.Lifetime <= 0 || token.Lifetime > 3600 {
		return nil, errResponse
	}
	cred := &credential{Version: 1, Issuer: a.issuer, Client: id, Access: token.Access, Refresh: token.Refresh,
		Expires: started.Add(time.Duration(token.Lifetime) * time.Second).Unix(), Local: local}
	if err := a.save(cred, form.Get("grant_type") == "authorization_code"); err != nil {
		return nil, err
	}
	return cred, nil
}
