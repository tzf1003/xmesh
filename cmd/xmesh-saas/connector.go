package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
	"github.com/tzf1003/xmesh/internal/saaslogin"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type connectorSettings struct {
	Version int    `json:"version,omitempty"`
	Legacy  bool   `json:"legacy_connector,omitempty"`
	Route   string `json:"route"`
	STUN    string `json:"stun,omitempty"`
}

var openConnectorConsent = saaslogin.OpenCloudConsent

var errStopped = errors.New("连接器未就绪，请检查本机授权和后台服务")

func readConsent(state, origin string) (consent, error) {
	var c consent
	if privdir.Verify(state) != nil {
		return c, errStopped
	}
	raw, err := os.ReadFile(filepath.Join(state, "consent.json"))
	if err != nil || !saaswire.Decode(raw, &c) || c.Server != origin || !hostwire.ValidTenant(c.Tenant) || c.Device == "" {
		return c, errStopped
	}
	return c, nil
}

type localTransport struct {
	address, token string
	tr             *http.Transport
}

func (t localTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "http" || r.URL.Host != t.address || r.URL.User != nil || r.URL.RawQuery != "" || r.URL.Path != "/mcp" && r.URL.Path != "/status" {
		return nil, errStopped
	}
	copy := r.Clone(r.Context())
	copy.Header.Set("Authorization", "Bearer "+t.token)
	return t.tr.RoundTrip(copy)
}
func (t localTransport) CloseIdleConnections() { t.tr.CloseIdleConnections() }

func (o options) checkGrant(state string, c consent) error {
	if o.readOnly && !c.ReadOnly && !saasagent.IsReadOnly(state, c.Tenant) {
		return errors.New("请先在控制台的「设备配置」中切换为只读")
	}
	if o.workspace != "" {
		path, err := filepath.Abs(o.workspace)
		if err != nil {
			return err
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil || real != c.Workspace {
			return errors.New("请先通过 connect 确认工作区变更")
		}
	}
	return nil
}

func local(ctx context.Context, state, origin string) (string, *http.Client, error) {
	c, err := readConsent(state, origin)
	if err != nil {
		return "", nil, err
	}
	var live saasagent.ConnectorStatus
	if saasdaemon.CallIPC(ctx, state, "connector.status", &live) != nil || !live.Running || !live.Authorized || live.State != "ready" {
		return "", nil, errStopped
	}
	var endpoint struct {
		URL string `json:"url"`
		Ref string `json:"local_token_ref"`
	}
	raw, err := os.ReadFile(filepath.Join(state, "connector.json"))
	if err != nil || !saaswire.Decode(raw, &endpoint) || endpoint.URL != live.URL {
		return "", nil, errStopped
	}
	u, err := url.Parse(endpoint.URL)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" || endpoint.URL != "http://"+u.Host+"/mcp" {
		return "", nil, errStopped
	}
	secret, err := saaslogin.ResolveLocalToken(origin, c.Tenant, endpoint.Ref)
	if err != nil {
		return "", nil, err
	}
	return endpoint.URL, &http.Client{Transport: localTransport{u.Host, secret, &http.Transport{DialContext: (&net.Dialer{Timeout: time.Second}).DialContext}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}
func connectorCommand(ctx context.Context, state, origin, action string, out io.Writer) error {
	c, err := readConsent(state, origin)
	if err != nil {
		return err
	}
	var st saasagent.ConnectorStatus
	if err := saasdaemon.CallIPC(ctx, state, "connector."+action, &st); err != nil {
		return err
	}
	if action != "enable" && action != "reauthorize" {
		return json.NewEncoder(out).Encode(map[string]any{"connector": st})
	}
	ctx, stop := context.WithTimeout(ctx, 6*time.Minute)
	defer stop()
	opened := false
	for {
		switch st.State {
		case "ready":
			if !st.Running || !st.Authorized || st.URL == "" {
				return errStopped
			}
			fmt.Fprintln(out, "本地 MCP 已就绪", st.URL, "\nAI 客户端配置", filepath.Join(state, "mcp-stdio.json"))
			return nil
		case "authorizing":
			if !opened {
				opened = true
				fmt.Fprintln(out, "请在浏览器或云端控制台确认设备和 MCP 授权。")
				if err := openConnectorConsent(ctx, origin, c.Tenant, st.AuthorizationURL); err != nil {
					fmt.Fprintln(out, "请从控制台打开此设备的连接器授权页面。")
				}
			}
		case "starting":
		case "expired":
			return saaslogin.ErrLoginRequired
		default:
			return errStopped
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		st = saasagent.ConnectorStatus{}
		if err := saasdaemon.CallIPC(ctx, state, "connector.status", &st); err != nil {
			return err
		}
	}
}

// Agent readiness is independent from a user's decision to enable local MCP.
func waitDaemon(ctx context.Context, state string) error {
	wait, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	for {
		var st saasagent.ConnectorStatus
		if saasdaemon.CallIPC(wait, state, "connector.status", &st) == nil {
			return nil
		}
		select {
		case <-wait.Done():
			return saasdaemon.ErrIPC
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Stdio clients can consume generated config without a secret in any config
// file, command line, environment variable or shell history.
func stdio(ctx context.Context, state, origin string) error {
	endpoint, client, err := local(ctx, state, origin)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	b, err := mcpmux.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client, MaxRetries: -1, DisableStandaloneSSE: true}, mcpmux.Options{})
	if err != nil {
		return errStopped
	}
	defer b.Close()
	tools, err := b.Tools(ctx)
	if err != nil {
		return errStopped
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "xmesh-local", Version: version}, nil)
	for _, tool := range tools {
		s.AddTool(tool, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return b.Call(ctx, tool.Name, r.Params.Arguments, mcpmux.Progress{Original: r.Params.GetProgressToken(), Send: r.Session.NotifyProgress})
		})
	}
	return s.Run(ctx, &mcp.StdioTransport{})
}
