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
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaslink"
	"github.com/tzf1003/xmesh/internal/saaslogin"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type connectorSettings struct {
	Route string `json:"route"`
	STUN  string `json:"stun,omitempty"`
}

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

// A stale runtime file left by a crash is not proof of a running instance.
func running(state string) bool {
	if privdir.Verify(state) != nil {
		return false
	}
	probe, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	lock, err := filelock.Acquire(probe, state+".lock")
	if err == nil {
		lock.Close()
		return false
	}
	return errors.Is(err, context.DeadlineExceeded)
}
func local(state, origin string) (string, *http.Client, error) {
	if !running(state) {
		return "", nil, errStopped
	}
	c, err := readConsent(state, origin)
	if err != nil {
		return "", nil, err
	}
	var endpoint struct {
		URL string `json:"url"`
		Ref string `json:"local_token_ref"`
	}
	raw, err := os.ReadFile(filepath.Join(state, "connector.json"))
	if err != nil || !saaswire.Decode(raw, &endpoint) {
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
func status(ctx context.Context, state, origin string) (saaslink.Metrics, error) {
	var m saaslink.Metrics
	u, client, err := local(state, origin)
	if err != nil {
		return m, err
	}
	defer client.CloseIdleConnections()
	ctx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	r, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(u, "/mcp")+"/status", nil)
	res, err := client.Do(r)
	if err != nil {
		return m, errStopped
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&m) != nil || m.URL != u {
		return m, errStopped
	}
	return m, nil
}
func showStatus(ctx context.Context, state, origin string, out io.Writer) error {
	m, err := status(ctx, state, origin)
	if err != nil {
		var runtime struct {
			Route  string `json:"route"`
			Online bool   `json:"online"`
		}
		raw, e := os.ReadFile(filepath.Join(state, "runtime.json"))
		if e != nil || !saaswire.Decode(raw, &runtime) || !running(state) {
			return err
		}
		return json.NewEncoder(out).Encode(runtime)
	}
	route := "relay"
	if m.Path == "lan" || m.Path == "ipv6" || m.Path == "udp" {
		route = "private-direct"
	}
	return json.NewEncoder(out).Encode(map[string]any{"route": route, "connector": m})
}
func waitConnected(ctx context.Context, state, origin string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		if m, e := status(ctx, state, origin); e == nil && m.Path != "connecting" && m.Path != "offline" {
			fmt.Fprintln(out, "本地 MCP 已就绪", m.URL, "\nAI 客户端配置", filepath.Join(state, "mcp-stdio.json"))
			return nil
		}
		select {
		case <-ctx.Done():
			return errStopped
		case <-time.After(300 * time.Millisecond):
		}
	}
	return errStopped
}

// Stdio clients can consume generated config without a secret in any config
// file, command line, environment variable or shell history.
func stdio(ctx context.Context, state, origin string) error {
	endpoint, client, err := local(state, origin)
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
