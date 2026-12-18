package computer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Keep the CI desktop confined to the selected window even if the adapter later
// adds a fallback. Only the one qualified click selected from its snapshot can run.
type fixtureRunner struct {
	ExecRunner
	windowID, ref string
}

func (r *fixtureRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	switch {
	case slices.Equal(args, []string{"permissions"}), slices.Equal(args, []string{"list-displays"}):
	case slices.Equal(args, []string{"snapshot", "-i", "--compact", "--window-id", r.windowID}):
	case r.ref != "" && slices.Equal(args, []string{"click", r.ref}):
		r.ref = "" // never replay an uncertain delivery
	default:
		return nil, fmt.Errorf("unexpected agent-desktop command in ref fixture")
	}
	return r.ExecRunner.Run(ctx, args...)
}

func fixtureButton(s Snapshot, windowID, title string) (string, error) {
	type node struct {
		Role, Name string
		Ref        string `json:"ref_id"`
		Children   []node
	}
	var data struct {
		Window struct{ ID, Title string }
		Tree   node
	}
	if err := json.Unmarshal(s.Tree, &data); err != nil {
		return "", err
	}
	if !s.Complete || data.Window.ID != windowID || data.Window.Title != title {
		return "", fmt.Errorf("incomplete snapshot or unexpected fixture window")
	}
	var refs []string
	var visit func(node)
	visit = func(n node) {
		if n.Role == "button" && n.Name == "Click target" {
			refs = append(refs, n.Ref)
		}
		for _, child := range n.Children {
			visit(child)
		}
	}
	visit(data.Tree)
	if len(refs) != 1 {
		return "", fmt.Errorf("expected a single Click target, got %d", len(refs))
	}
	if m := refPattern.FindStringSubmatch(refs[0]); m == nil || m[1] != s.SnapshotID {
		return "", fmt.Errorf("fixture button ref does not belong to the snapshot")
	}
	return refs[0], nil
}

func TestFixtureButtonRequiresUniqueBoundRef(t *testing.T) {
	const button = `{"role":"button","name":"Click target","ref_id":"@s1:e2"}`
	const data = `{"window":{"id":"w-4","title":"fixture"},"tree":{"children":[{"children":[` + button + `]}]}}`
	s := Snapshot{SnapshotID: "s1", Complete: true, Tree: json.RawMessage(data)}
	if ref, err := fixtureButton(s, "w-4", "fixture"); err != nil || ref != "@s1:e2" {
		t.Fatalf("unexpected fixture button: %q %v", ref, err)
	}
	for _, invalid := range []string{
		strings.Replace(data, "w-4", "w-5", 1), strings.Replace(data, "fixture", "fixture copy", 1),
		strings.Replace(data, "button", "text", 1), strings.Replace(data, "@s1:", "@s2:", 1),
		strings.Replace(data, button, button+","+button, 1),
	} {
		s.Tree = json.RawMessage(invalid)
		if _, err := fixtureButton(s, "w-4", "fixture"); err == nil {
			t.Errorf("accepted unsafe fixture snapshot %s", invalid)
		}
	}
}

// scripts/agent_desktop_validate.py starts a fresh GTK or WinForms fixture,
// supplies the verified engine and independently checks the click counter.
func TestAgentDesktopFixtureRef(t *testing.T) {
	path := os.Getenv("XMESH_TEST_AD_BINARY")
	if path == "" {
		t.Skip("requires the agent-desktop CI fixture")
	}
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		t.Fatal("requires a GitHub-hosted runner")
	}
	kind := map[string]string{"linux": "gtk", "windows": "winforms"}[runtime.GOOS]
	title, id := os.Getenv("XMESH_TEST_AD_TITLE"), os.Getenv("XMESH_TEST_AD_WINDOW_ID")
	if kind == "" || id == "" || !regexp.MustCompile(`^xmesh-ad-`+kind+`-[0-9a-f]{16}$`).MatchString(title) {
		t.Fatal("missing or invalid fixture identity")
	}
	tmp := t.TempDir()
	run := &fixtureRunner{ExecRunner: ExecRunner{Path: path, TempDir: tmp}, windowID: id}
	a := NewAgentDesktop(run, nil, tmp)
	ctx := t.Context()
	info, err := a.Info(ctx)
	if err != nil || !info.Available || !slices.Contains(info.Capabilities, "refs") {
		t.Fatalf("agent-desktop refs unavailable: %s %v", info.Reason, err)
	}
	s, err := a.Snapshot(ctx, SnapshotQuery{WindowID: id})
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	ref, err := fixtureButton(s, id, title)
	if err != nil {
		t.Fatal(err)
	}
	run.ref = ref
	res, err := a.RefAct(ctx, RefExecution{Epoch: info.Epoch, ActionID: "fixture-click", SnapshotID: s.SnapshotID, Ref: ref, Op: "click"})
	if err != nil || res.State != "executed" || res.Executed != 1 || run.ref != "" {
		t.Fatalf("RefAct: state=%q executed=%d error=%q reason=%q err=%v", res.State, res.Executed, res.Error, res.Reason, err)
	}
	t.Logf("Snapshot + RefAct click: window_id=%s snapshot_id=%s ref=%s state=%s", id, s.SnapshotID, ref, res.State)
}
