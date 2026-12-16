package mcpmux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// peerRefusal is the JSON-RPC error a peer returns as the body of an HTTP error status.
const peerRefusal = `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"peer refused the request"}}`

// flakyHTTP is an HTTP backend whose failures a test switches on.
type flakyHTTP struct {
	// status, when not zero, is the HTTP status every request is answered with.
	status atomic.Int32
	// jsonBody makes that status carry peerRefusal as its body.
	jsonBody atomic.Bool
	// refuse makes the client fail to dial, as a stopped listener would.
	refuse atomic.Bool
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// connectFlakyHTTP connects a Bridge to an HTTP backend that exposes an echo tool. The standalone SSE
// stream is disabled, so closing the test server never waits on an open stream.
func connectFlakyHTTP(t *testing.T, flaky *flakyHTTP) *Bridge {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "flaky", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := int(flaky.status.Load()); status != 0 {
			if flaky.jsonBody.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, peerRefusal)
				return
			}
			w.WriteHeader(status)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if flaky.refuse.Load() {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	transport := &mcp.StreamableClientTransport{Endpoint: httpServer.URL, HTTPClient: client, MaxRetries: -1, DisableStandaloneSSE: true}
	bridge, e := Connect(t.Context(), transport, Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = bridge.Close() })
	return bridge
}

// conformance: CTR-BE-01
func Test_CTRBE01_TransportRejectionIsNotAnAnswer(t *testing.T) {
	cases := []struct {
		name     string
		status   int  // the HTTP status the backend answers with; 0 refuses the connection
		jsonBody bool // whether that status carries peerRefusal as its body
		sentinel bool // whether the SDK wraps its transport sentinel around the error
	}{
		{"connection refused", 0, false, true},
		{"http 429 with no body", 429, false, true},
		{"http 500 with no body", 500, false, true},
		{"http 502 with no body", 502, false, true},
		{"http 503 with no body", 503, false, true},
		{"http 504 with no body", 504, false, true},
		{"http 429 with a JSON-RPC body", 429, true, true},
		{"http 500 with a JSON-RPC body", 500, true, true},
		{"http 502 with a JSON-RPC body", 502, true, true},
		{"http 503 with a JSON-RPC body", 503, true, true},
		{"http 504 with a JSON-RPC body", 504, true, true},
		{"http 400 with no body", 400, false, false},
		{"http 401 with no body", 401, false, false},
		{"http 403 with no body", 403, false, false},
		{"http 404 with no body", 404, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			flaky := &flakyHTTP{}
			bridge := connectFlakyHTTP(t, flaky)
			if _, e := bridge.Call(t.Context(), "echo", map[string]any{}, Progress{}); e != nil {
				t.Fatalf("echo while the backend is up = %v", e)
			}
			if tc.status == 0 {
				flaky.refuse.Store(true)
			} else {
				flaky.jsonBody.Store(tc.jsonBody)
				flaky.status.Store(int32(tc.status))
			}
			_, e := bridge.Call(t.Context(), "echo", map[string]any{}, Progress{})
			// Check the error before the classification: ProtocolError(nil) is false, so a call that
			// succeeded would pass the check below without testing anything.
			if e == nil {
				t.Fatal("echo through a broken transport succeeded")
			}
			if tc.sentinel {
				// The failure must carry the SDK's transport sentinel, or this row would not exercise it.
				var rpc *jsonrpc.Error
				if !errors.As(e, &rpc) || rpc.Code != transportRejectedCode || rpc.Message != transportRejectedMessage {
					t.Fatalf("error = %v; want the SDK's transport rejection", e)
				}
			}
			if msg, answered := ProtocolError(e); answered {
				t.Fatalf("ProtocolError(%v) = %q, true; a transport refusal is not a peer answer", e, msg)
			}
		})
	}
}

// conformance: CTR-BE-01
func Test_CTRBE01_PeerJSONRPCErrorOverHTTPIsAnAnswer(t *testing.T) {
	t.Run("unknown tool", func(t *testing.T) {
		bridge := connectFlakyHTTP(t, &flakyHTTP{})
		_, e := bridge.Call(t.Context(), "no_such_tool", map[string]any{}, Progress{})
		if e == nil {
			t.Fatal("unknown tool succeeded")
		}
		msg, answered := ProtocolError(e)
		if !answered || msg == "" {
			t.Fatalf("ProtocolError(%v) = %q, %v; want the peer's JSON-RPC answer", e, msg, answered)
		}
	})
	// The SDK decodes a JSON-RPC body on these statuses and keeps the connection open, so the peer's
	// error is an answer and the next call on the same connection succeeds.
	for _, status := range []int{400, 401, 403, 404} {
		t.Run(fmt.Sprintf("http %d with a JSON-RPC body", status), func(t *testing.T) {
			flaky := &flakyHTTP{}
			bridge := connectFlakyHTTP(t, flaky)
			flaky.jsonBody.Store(true)
			flaky.status.Store(int32(status))
			_, e := bridge.Call(t.Context(), "echo", map[string]any{}, Progress{})
			if e == nil {
				t.Fatal("echo through a refusing peer succeeded")
			}
			msg, answered := ProtocolError(e)
			if !answered || msg != "peer refused the request" {
				t.Fatalf("ProtocolError(%v) = %q, %v; want the peer's JSON-RPC error", e, msg, answered)
			}
			flaky.status.Store(0)
			if _, e := bridge.Call(t.Context(), "echo", map[string]any{}, Progress{}); e != nil {
				t.Fatalf("echo after the peer answered = %v; the connection should survive an answer", e)
			}
		})
	}
}
