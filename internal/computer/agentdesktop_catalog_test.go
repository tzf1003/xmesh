package computer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// adReadmeCommands is the Commands table of the agent-desktop 1.3.1 README: 61 command names. The catalog
// must list each of them exactly once, so a command missing from the table cannot slip past review.
var adReadmeCommands = strings.Fields(`
	snapshot find get is screenshot list-surfaces
	click double-click triple-click right-click type set-value clear focus select toggle check uncheck expand collapse scroll scroll-to
	press hover drag mouse-move mouse-click mouse-wheel key-down key-up mouse-down mouse-up
	launch close-app list-apps list-windows list-displays focus-window resize-window move-window minimize maximize restore open-system-surface
	list-notifications dismiss-notification dismiss-all-notifications notification-action
	clipboard-get clipboard-set clipboard-clear
	wait
	session trace cursor-overlay
	sandbox
	status permissions version batch skills`)

// adAdapterMapping is what the adapter invokes today: upstream command to xmesh tool.
var adAdapterMapping = map[string]string{
	"permissions":   "computer_info",
	"list-displays": "computer_info",
	"screenshot":    "computer_observe",
	"snapshot":      "computer_snapshot",
	"mouse-move":    "computer_act",
	"mouse-click":   "computer_act",
	"mouse-wheel":   "computer_act",
	"drag":          "computer_act",
	"press":         "computer_act",
	"list-apps":     "computer_list_apps",
	"list-windows":  "computer_list_windows",
}

// adRefOps is the op enum of computer_ref_act and the upstream command each op runs.
var adRefOps = map[string]string{
	"click": "click", "right_click": "right-click", "focus": "focus", "set_value": "set-value", "type": "type",
	"clear": "clear", "select": "select", "toggle": "toggle", "check": "check", "uncheck": "uncheck",
	"expand": "expand", "collapse": "collapse", "scroll": "scroll", "scroll_to": "scroll-to",
}

// adRefReadOps is the op enum of computer_ref_read and the upstream command each op runs.
var adRefReadOps = map[string]string{"get": "get", "is": "is"}

func TestCatalogListsEveryCommandOfTheUpstreamTableOnce(t *testing.T) {
	if len(adReadmeCommands) != 61 {
		t.Fatalf("the reference table has %d names, want 61", len(adReadmeCommands))
	}
	names := make([]string, 0, len(adCatalogTable.Commands))
	for _, cmd := range adCatalogTable.Commands {
		names = append(names, cmd.Name)
	}
	want := slices.Clone(adReadmeCommands)
	slices.Sort(want)
	slices.Sort(names)
	if !slices.Equal(names, want) {
		t.Fatalf("catalog names differ from the upstream table\ncatalog: %v\ntable:   %v", names, want)
	}
}

func TestMappingsAreTheCallsTheAdapterMakes(t *testing.T) {
	for command, tool := range adAdapterMapping {
		cmd, ok := adCatalogTable.mapped([]string{command})
		if !ok || cmd.Tool != tool {
			t.Fatalf("%s maps to %q, want %q", command, cmd.Tool, tool)
		}
	}
	for op, command := range adRefOps {
		got, ok := adCatalogTable.commandForOp("computer_ref_act", op)
		if !ok || got != command {
			t.Fatalf("ref op %s runs %q, want %q", op, got, command)
		}
	}
	for op, command := range adRefReadOps {
		got, ok := adCatalogTable.commandForOp("computer_ref_read", op)
		if !ok || got != command {
			t.Fatalf("ref read op %s runs %q, want %q", op, got, command)
		}
	}
	if reads := MappedOps("computer_ref_read"); len(reads) != len(adRefReadOps) {
		t.Fatalf("computer_ref_read maps %v, want %d ops", reads, len(adRefReadOps))
	}
	ops := MappedOps("computer_ref_act")
	if len(ops) != len(adRefOps) {
		t.Fatalf("computer_ref_act maps %d ops, want %d: %v", len(ops), len(adRefOps), ops)
	}
	for _, op := range ops {
		if _, ok := adRefOps[op]; !ok {
			t.Fatalf("unexpected mapped op %q", op)
		}
	}
	if want := len(adAdapterMapping) + len(adRefOps) + len(adRefReadOps); len(adCatalogTable.Commands) != len(adReadmeCommands) || countMapped() != want {
		t.Fatalf("mapped commands = %d, want %d of %d", countMapped(), want, len(adReadmeCommands))
	}
}

func countMapped() int {
	n := 0
	for _, cmd := range adCatalogTable.Commands {
		if cmd.Tool != "" {
			n++
		}
	}
	return n
}

func TestUnmappedCommandsAreExactlyTheRest(t *testing.T) {
	got := adCatalogTable.unmapped()
	if len(got) != len(adReadmeCommands)-countMapped() {
		t.Fatalf("unmapped %d, want %d", len(got), len(adReadmeCommands)-countMapped())
	}
	if !slices.IsSorted(got) {
		t.Fatalf("unmapped is not sorted: %v", got)
	}
	for _, name := range []string{"find", "batch", "clipboard-set", "launch", "wait"} {
		if !slices.Contains(got, name) {
			t.Fatalf("%s should be unmapped", name)
		}
	}
	for command := range adAdapterMapping {
		if slices.Contains(got, command) {
			t.Fatalf("%s is mapped but reported as unmapped", command)
		}
	}
}

func TestCatalogRejectsMalformedEntries(t *testing.T) {
	cases := map[string]string{
		"unknown key":             `{"schema":1,"table_version":"1.0.2","tols":{},"commands":[]}`,
		"unsupported schema":      `{"schema":2,"table_version":"1.0.2","commands":[]}`,
		"empty table version":     `{"schema":1,"table_version":"","commands":[]}`,
		"unknown risk":            `{"schema":1,"table_version":"1.0.2","commands":[{"name":"x","risk":"root"}]}`,
		"duplicate name":          `{"schema":1,"table_version":"1.0.2","commands":[{"name":"x","risk":"observe"},{"name":"x","risk":"observe"}]}`,
		"malformed name":          `{"schema":1,"table_version":"1.0.2","commands":[{"name":"Mouse Click","risk":"pointer"}]}`,
		"tool outside computer":   `{"schema":1,"table_version":"1.0.2","commands":[{"name":"x","risk":"observe","tool":"fs_read"}]}`,
		"op on a non-ref tool":    `{"schema":1,"table_version":"1.0.2","commands":[{"name":"x","risk":"observe","tool":"computer_observe","op":"click"}]}`,
		"ref tool without op":     `{"schema":1,"table_version":"1.0.2","commands":[{"name":"x","risk":"pointer","tool":"computer_ref_act"}]}`,
		"read tool without op":    `{"schema":1,"table_version":"1.0.2","commands":[{"name":"x","risk":"observe","tool":"computer_ref_read"}]}`,
		"empty requirement":       `{"schema":1,"table_version":"1.0.2","tool_requires":{"computer_snapshot":[]},"commands":[]}`,
		"requirement on non-tool": `{"schema":1,"table_version":"1.0.2","tool_requires":{"snapshot":["refs"]},"commands":[]}`,
	}
	for name, raw := range cases {
		if _, err := parseADCatalog([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := parseADCatalog(agentDesktopCatalogJSON); err != nil {
		t.Fatalf("embedded catalog rejected: %v", err)
	}
}

func TestMappedRefusesUnlistedAndFlaggedInvocations(t *testing.T) {
	cases := []struct {
		args []string
		ok   bool
	}{
		{[]string{"permissions", "--request"}, true},
		{[]string{"--headed", "mouse-move", "--xy", "1,2"}, true},
		{[]string{"press", "a"}, true},
		{[]string{"batch", "{}"}, false},
		{[]string{"find", "x"}, false},
		{[]string{"--timeout", "5", "press", "a"}, false},
		{[]string{"--headed"}, false},
		{nil, false},
	}
	for _, c := range cases {
		if _, ok := adCatalogTable.mapped(c.args); ok != c.ok {
			t.Errorf("mapped(%v) = %v, want %v", c.args, ok, c.ok)
		}
	}
}

func TestAdapterRefusesUnmappedCommandBeforeTheCLIRuns(t *testing.T) {
	a, f := newADFake(t, 800, 600)
	_, aerr, err := a.call(context.Background(), "batch", "{}")
	if !errors.Is(err, errUnmappedCommand) || aerr != nil {
		t.Fatalf("err = %v, envelope error = %v", err, aerr)
	}
	if len(f.calls) != 0 {
		t.Fatalf("unmapped command reached the CLI: %v", f.calls)
	}
}

func TestInfoReportsTheUnmappedCommandsOfTheCatalog(t *testing.T) {
	a, _ := newADFake(t, 800, 600)
	info, err := a.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(info.UnmappedCommands, adCatalogTable.unmapped()) {
		t.Fatalf("unmapped_commands = %v", info.UnmappedCommands)
	}
	if !slices.Contains(info.UnmappedCommands, "find") || !slices.Contains(info.UnmappedCommands, "sandbox") || slices.Contains(info.UnmappedCommands, "mouse-click") {
		t.Fatalf("unmapped_commands = %v", info.UnmappedCommands)
	}
}

// Every command the adapter can issue, across all of its flows, passes the catalog gate. The gate refuses
// anything else before the fake sees it, so a flow that needed an unmapped command would fail here.
func TestEveryCommandTheAdapterIssuesIsMapped(t *testing.T) {
	a, f := newADFake(t, 800, 600)
	ctx := context.Background()
	reply := f.reply
	f.reply = func(args []string) string {
		if args[0] == "get" {
			return `{"ok":true,"data":{"property":"title","ref":"@s1:e2","value":"Close"}}`
		}
		if args[0] == "is" {
			return `{"ok":true,"data":{"applicable":true,"property":"visible","ref":"@s1:e2","result":true}}`
		}
		if args[0] == "snapshot" {
			return `{"ok":true,"data":{"snapshot_id":"s1","complete":true,"tree":{"role":"window","children":[{"role":"textfield","ref_id":"@s1:e1","value":"x"},{"role":"button","ref_id":"@s1:e2"}]}}}`
		}
		return reply(args)
	}
	info, err := a.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Capture(ctx, CaptureRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Snapshot(ctx, SnapshotQuery{App: "Notes", Skeleton: true}); err != nil {
		t.Fatal(err)
	}
	for _, op := range MappedOps("computer_ref_act") {
		r := RefExecution{Epoch: info.Epoch, ActionID: "a-" + op, SnapshotID: "s1", Ref: "@s1:e1", Op: op}
		switch op {
		case "set_value", "type", "select":
			r.Text = "hi"
		case "scroll":
			r.Direction, r.Amount = "down", 3
		}
		if res, err := a.RefAct(ctx, r); err != nil || res.State != "executed" {
			t.Fatalf("ref op %s: %+v %v", op, res, err)
		}
	}
	for _, op := range MappedOps("computer_ref_read") {
		prop := map[string]string{"get": "title", "is": "visible"}[op]
		if res, err := a.RefRead(ctx, RefReadExecution{SnapshotID: "s1", Ref: "@s1:e2", Op: op, Property: prop}); err != nil || res.Property != prop {
			t.Fatalf("ref read op %s: %+v %v", op, res, err)
		}
	}
	frame := Frame{Epoch: info.Epoch, DisplayID: "1", LayoutVersion: info.LayoutVersion, Width: 800, Height: 600, Region: Region{Width: 800, Height: 600}}
	x, y := adIntPtr(10), adIntPtr(20)
	res, err := a.Execute(ctx, Execution{Epoch: info.Epoch, Frame: &frame, Actions: []Action{
		{Type: "move", X: x, Y: y},
		{Type: "click", X: x, Y: y, Clicks: 2, Button: "right"},
		{Type: "scroll", X: x, Y: y, DeltaY: 2},
		{Type: "drag", X: x, Y: y, ToX: adIntPtr(30), ToY: adIntPtr(40), DurationMS: 5},
		{Type: "key", Keys: []string{"Control", "a"}},
		{Type: "text", Text: "hi"},
		{Type: "wait", DurationMS: 1},
	}})
	if err != nil || res.State != "executed" {
		t.Fatalf("foreground flow: %+v %v", res, err)
	}
	for _, call := range f.calls {
		if _, ok := adCatalogTable.mapped(call); !ok {
			t.Fatalf("adapter issued an unmapped command: %v", call)
		}
	}
	if len(f.calls) < 20 {
		t.Fatalf("the flows issued only %d commands", len(f.calls))
	}
}

func adIntPtr(v int) *int { return &v }
