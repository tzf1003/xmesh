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
	if slices.ContainsFunc(asked, func(a string) bool { return a != "fs_stat"+string(args) }) ||
		slices.ContainsFunc(admitted, func(a string) bool { return a != "fs_stat" }) || len(admitted) != 5 {
		t.Fatal("not a plain fs_stat", asked, admitted)
	}
}
