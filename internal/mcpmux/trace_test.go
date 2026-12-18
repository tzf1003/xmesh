package mcpmux

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBridgeTraceID(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := mcp.NewServer(&mcp.Implementation{Name: "agent", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "probe", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if string(req.Params.Arguments) != `{}` {
			t.Error("trace changed the tool arguments")
		}
		if token := req.Params.GetProgressToken(); token != nil {
			if err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Progress: 1}); err != nil {
				return nil, err
			}
		}
		return &mcp.CallToolResult{Meta: req.Params.Meta, Content: []mcp.Content{}}, nil
	})
	left, right := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, left, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	b, err := Connect(ctx, right, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	const first = "0123456789abcdef0123456789abcdef"
	const second = "fedcba9876543210fedcba9876543210"
	parent := WithTraceID(ctx, first)
	var wg sync.WaitGroup
	for _, tc := range []struct {
		ctx  context.Context
		want string
	}{
		{parent, first}, {WithTraceID(parent, second), second}, {ctx, ""},
		{WithTraceID(parent, ""), ""}, {WithTraceID(parent, strings.ToUpper(first)), ""},
		{WithTraceID(parent, first[:31]), ""}, {WithTraceID(parent, first+"0"), ""},
		{WithTraceID(parent, "g"+first[1:]), ""}, {WithTraceID(parent, first+"\n"), ""},
	} {
		wg.Go(func() {
			var progress Progress
			notified := false
			if tc.want != "" {
				progress = Progress{Original: tc.want, Send: func(_ context.Context, p *mcp.ProgressNotificationParams) error {
					notified = p.ProgressToken == tc.want
					return nil
				}}
			}
			out, err := b.Call(tc.ctx, "probe", map[string]any{}, progress)
			if err != nil {
				t.Error(err)
				return
			}
			if tc.want == "" {
				if len(out.Meta) != 0 {
					t.Error("unexpected metadata on an untraced call")
				}
			} else if out.Meta["xmesh/trace_id"] != tc.want || !notified {
				t.Error("trace or progress routed to the wrong call")
			}
		})
	}
	wg.Wait()
}
