package saaspi

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestPiShowFile(t *testing.T) {
	bare := &DeviceTools{Specs: []ToolSpec{{Name: "fs_read"}}}
	if WithShowFile(bare); len(bare.Specs) != 1 {
		t.Fatal("offered without fs_stat")
	}

	var asked []string
	var stat any
	failed := false
	d := &DeviceTools{Specs: []ToolSpec{{Name: "fs_stat"}}, Notify: func(saaswire.PiToolEvent) {},
		Call: func(_ context.Context, name string, args json.RawMessage) (any, bool) {
			asked = append(asked, name+string(args))
			return stat, failed
		}}
	var admitted []string
	d.Admit = func(_ context.Context, name string, _ int) (func(bool, int), error) {
		admitted = append(admitted, name)
		return func(bool, int) {}, nil
	}
	WithShowFile(d)
	if len(d.Specs) != 2 || d.Specs[1].Name != "show_file" {
		t.Fatal("not offered", d.Specs)
	}

	// It needs the permission of fs_stat and nothing else.
	m := New(t.TempDir())
	if m.toolTurn("turn", saaswire.PiSend{DeviceMode: "read", Tools: []string{"fs_read"}}, d) != nil {
		t.Fatal("offered without permission")
	}
	turn := m.toolTurn("turn", saaswire.PiSend{DeviceMode: "read", Tools: []string{"fs_stat"}}, d)
	if turn == nil {
		t.Fatal("refused with fs_stat permission")
	}
	args := json.RawMessage(`{"path":"report.txt"}`)
	for _, c := range []struct {
		out    any
		failed bool
		want   string
	}{
		{map[string]any{"resolved_path": "/w/report.txt", "exists": true, "type": "file", "size": 12}, false, `"shown":true`},
		{map[string]any{"resolved_path": "/w/gone", "exists": false}, false, "not_found"},
		{map[string]any{"resolved_path": "/w", "exists": true, "type": "dir"}, false, "is_a_directory"},
		{"odd", false, "device_unavailable"},
		{map[string]string{"error": "path_denied"}, true, "path_denied"},
	} {
		stat, failed = c.out, c.failed
		answer, err := turn.invoke(t.Context(), "", toolCall{"show_file", args})
		if err != nil || answer.Failed == strings.Contains(c.want, "shown") || !strings.Contains(answer.Text, c.want) {
			t.Fatal(c.want, answer, err)
		}
	}
	// A link is reported as what it leads to, admitted once.
	links := []any{map[string]any{"resolved_path": "/w/target", "exists": true, "type": "symlink", "size": 9},
		map[string]any{"resolved_path": "/w/target", "exists": true, "type": "dir"}}
	linked := &DeviceTools{Specs: []ToolSpec{{Name: "fs_stat"}}, Call: func(context.Context, string, json.RawMessage) (any, bool) {
		next := links[0]
		links = links[1:]
		return next, false
	}}
	WithShowFile(linked)
	if out, failed := linked.Call(t.Context(), "show_file", args); !failed || len(links) != 0 || out.(map[string]string)["error"] != "is_a_directory" {
		t.Fatal("link not followed", out, failed)
	}

	if slices.ContainsFunc(asked, func(a string) bool { return a != "fs_stat"+string(args) }) ||
		slices.ContainsFunc(admitted, func(a string) bool { return a != "fs_stat" }) || len(admitted) != 5 {
		t.Fatal("not a plain fs_stat", asked, admitted)
	}
}

// A console that predates show_file has to be able to answer its confirmation.
func TestPiShowFileConfirmation(t *testing.T) {
	m := New(t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	id := strings.Repeat("a", 32)
	if err := m.begin(id, flight{cancel: cancel}, 1); err != nil {
		t.Fatal(err)
	}
	defer m.finish(id)
	var seen []string
	live := &liveTurn{changed: make(chan struct{})}
	d := &DeviceTools{Specs: []ToolSpec{{Name: "fs_stat"}}, Call: func(context.Context, string, json.RawMessage) (any, bool) {
		return map[string]any{"resolved_path": "/w/a", "exists": true, "type": "file", "size": 1}, false
	}, Notify: func(e saaswire.PiToolEvent) {
		seen = append(seen, e.State+" "+e.Name)
		live.tool(e)
		if e.State == "approval" {
			call(t, m, "pi.approve", saaswire.PiApproval{RequestID: id, CallID: e.CallID, Allow: new(true)})
		}
	}}
	WithShowFile(d)
	turn := m.toolTurn(id, saaswire.PiSend{DeviceMode: "ask", Tools: []string{"fs_stat"}}, d)
	if _, err := turn.invoke(ctx, "", toolCall{"show_file", json.RawMessage(`{"path":"a"}`)}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, ",") != "approval fs_stat,running show_file,done show_file" ||
		len(live.entry.Blocks) != 1 || live.entry.Blocks[0].Name != "show_file" {
		t.Fatal(seen, live.entry.Blocks)
	}
}
