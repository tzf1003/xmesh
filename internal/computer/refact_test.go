package computer

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// upstreamPolicyMessage is the engine's own text for a headed-only ref action; the result must carry it unchanged.
const upstreamPolicyMessage = "This operation needs headed mode, which is not available headless. Use --headed only if the user explicitly asked for that."

// refusedAdapter returns the readAdapter fixture where every run of cmd fails with the given envelope error. An empty
// delivery omits the disposition, as an envelope without one would.
func refusedAdapter(t *testing.T, cmd, code, delivery string) (*AgentDesktop, *fakeRunner) {
	t.Helper()
	a, f := readAdapter(t)
	disp := ""
	if delivery != "" {
		disp = `,"disposition":{"delivery":"` + delivery + `","retry":"unsafe"}`
	}
	refused := `{"ok":false,"error":{"code":"` + code + `","message":"` + upstreamPolicyMessage + `","suggestion":"Re-run with --headed"` + disp + `}}`
	reply := f.reply
	f.reply = func(args []string) string {
		if args[0] == cmd {
			return refused
		}
		return reply(args)
	}
	return a, f
}

// A headed-only ref action that agent-desktop refuses keeps the engine's message, reports policy_denied with the
// headed_required reason and an alternative that does not recommend headed mode, and is never execution_unknown.
func TestRefActHeadedRequiredKeepsEngineMessage(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, op, cmd, delivery string }{
		{"expand without disposition", "expand", "expand", ""},
		{"expand not delivered", "expand", "expand", "not_delivered"},
		{"scroll_to delivered but unverified", "scroll_to", "scroll-to", "delivered_unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, f := refusedAdapter(t, tc.cmd, "POLICY_DENIED", tc.delivery)
			info, _ := a.Info(ctx)
			res, err := a.RefAct(ctx, RefExecution{Epoch: info.Epoch, ActionID: "a1", SnapshotID: "s9", Ref: "@s9:e3", Op: tc.op})
			if err != nil || res.State != "failed" || res.Error != "policy_denied" || res.Executed != 0 {
				t.Fatalf("%+v %v", res, err)
			}
			if res.Reason != reasonHeadedRequired || res.Message != upstreamPolicyMessage || res.Suggestion != suggestHeaded {
				t.Fatalf("%+v", res)
			}
			if strings.Contains(res.Suggestion, "--headed") {
				t.Fatalf("suggestion recommends headed mode: %q", res.Suggestion)
			}
			if !hasCall(f.calls, []string{tc.cmd, "@s9:e3"}) {
				t.Fatalf("ref command was not sent headless: %v", f.calls)
			}
			for _, c := range f.calls {
				if contains(c, "--headed") {
					t.Fatalf("headed mode was requested: %v", c)
				}
			}
		})
	}
}

// A secure field is refused before anything reaches the engine, with the sensitive_field reason and no engine message.
// Ordinary actions on the same element still run, so the refusal is scoped to value entry.
func TestRefActSensitiveFieldIsRefusedBeforeDispatch(t *testing.T) {
	ctx := context.Background()
	a, f := readAdapter(t)
	info, _ := a.Info(ctx)
	for _, op := range []string{"set_value", "type"} {
		res, err := a.RefAct(ctx, RefExecution{Epoch: info.Epoch, ActionID: "a-" + op, SnapshotID: "s9", Ref: "@s9:e2", Op: op, Text: "pw"})
		if err != nil || res.State != "failed" || res.Error != "policy_denied" || res.Executed != 0 ||
			res.Reason != reasonSensitiveField || res.Message != "" || res.Suggestion != suggestSensitive {
			t.Fatalf("%s: %+v %v", op, res, err)
		}
	}
	for _, c := range f.calls {
		if contains(c, "@s9:e2") {
			t.Fatalf("secure field reached the engine: %v", c)
		}
	}
	res, err := a.RefAct(ctx, RefExecution{Epoch: info.Epoch, ActionID: "a-click", SnapshotID: "s9", Ref: "@s9:e2", Op: "click"})
	if err != nil || res.State != "executed" || res.Reason != "" || res.Suggestion != "" {
		t.Fatalf("click on a secure field must still run: %+v %v", res, err)
	}
}

// Refusals that are not policy_denied keep their classes, and do not carry the policy fields.
func TestRefActOtherFailuresKeepTheirClass(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ delivery, state, code string }{
		{"not_delivered", "failed", "action_failed"},
		{"delivered_unverified", "unknown", "execution_unknown"},
	} {
		a, _ := refusedAdapter(t, "expand", "ACTION_FAILED", tc.delivery)
		info, _ := a.Info(ctx)
		res, err := a.RefAct(ctx, RefExecution{Epoch: info.Epoch, ActionID: "a1", SnapshotID: "s9", Ref: "@s9:e3", Op: "expand"})
		if err != nil || res.State != tc.state || res.Error != tc.code || res.Reason != "" || res.Suggestion != "" {
			t.Fatalf("%s: %+v %v", tc.delivery, res, err)
		}
	}
}

// POLICY_DENIED is a refusal made before anything is sent, so it is not delivered whatever disposition accompanies it.
func TestPolicyDeniedIsNotDeliveredWithoutDisposition(t *testing.T) {
	for _, tc := range []struct {
		code, delivery string
		want           bool
	}{
		{"POLICY_DENIED", "", true},
		{"POLICY_DENIED", "delivered_unverified", true},
		{"ACTION_FAILED", "", false},
		{"ACTION_FAILED", "not_delivered", true},
	} {
		e := &adError{Code: tc.code}
		e.Disposition.Delivery = tc.delivery
		if got := e.notDelivered(); got != tc.want {
			t.Fatalf("%s/%q: notDelivered = %v, want %v", tc.code, tc.delivery, got, tc.want)
		}
	}
}

// A POLICY_DENIED from the computer_act path is failed and not dispatched, never execution_unknown.
func TestExecutePolicyDeniedIsNotDelivered(t *testing.T) {
	ctx := context.Background()
	a, f := newADFake(t, 800, 600)
	info, _ := a.Info(ctx)
	fr, _ := a.Capture(ctx, CaptureRequest{})
	base := f.reply
	f.reply = func(args []string) string {
		if args[0] == "--headed" {
			return `{"ok":false,"error":{"code":"POLICY_DENIED","message":"refused"}}`
		}
		return base(args)
	}
	res, _ := a.Execute(ctx, Execution{Epoch: info.Epoch, Frame: &fr, Actions: []Action{{Type: "move", X: p(1), Y: p(1)}}})
	if res.State != "failed" || res.Executed != 0 || res.Error != "policy_denied" {
		t.Fatalf("%+v", res)
	}
}

// The policy fields are part of the wire result: present when set, omitted otherwise.
func TestActionResultPolicyFieldsOnTheWire(t *testing.T) {
	raw, err := json.Marshal(ActionResult{ActionID: "a1", State: "failed", Error: "policy_denied", Reason: reasonSensitiveField, Suggestion: suggestSensitive})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["reason"] != reasonSensitiveField || got["suggestion"] != suggestSensitive {
		t.Fatalf("policy fields missing: %s", raw)
	}
	if _, ok := got["message"]; ok {
		t.Fatalf("empty message must be omitted: %s", raw)
	}
	plain, err := json.Marshal(ActionResult{ActionID: "a2", State: "executed", Executed: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"reason", "message", "suggestion"} {
		if strings.Contains(string(plain), `"`+key+`"`) {
			t.Fatalf("executed result carries %s: %s", key, plain)
		}
	}
}

// The manager passes the engine's policy details through to both the action result and its later status.
func TestManagerRefActKeepsPolicyDeniedDetails(t *testing.T) {
	m, d := refManager(t, true)
	s := open(t, m, "caller", "control")
	base := SessionRequest{SessionID: s.ID, Epoch: s.Epoch, Token: s.Token}
	ctx := context.Background()
	if _, err := m.Snapshot(ctx, "caller", SnapshotRequest{SessionRequest: base, SnapshotQuery: SnapshotQuery{App: "Notes"}}); err != nil {
		t.Fatal(err)
	}
	d.act = &ActionResult{State: "failed", Error: "policy_denied", Reason: reasonHeadedRequired, Message: upstreamPolicyMessage, Suggestion: suggestHeaded}
	r, err := m.RefAct(ctx, "caller", RefActRequest{SessionRequest: base, ActionID: "a1", SnapshotID: "s1", Ref: "@s1:e1", Op: "expand"})
	if err != nil || r.ActionID != "a1" || r.State != "failed" || r.Error != "policy_denied" || r.Reason != reasonHeadedRequired ||
		r.Message != upstreamPolicyMessage || r.Suggestion != suggestHeaded {
		t.Fatalf("%+v %v", r, err)
	}
	st, err := m.ActionStatus("caller", StatusRequest{SessionRequest: base, ActionID: "a1"})
	if err != nil || st.Reason != reasonHeadedRequired || st.Message != upstreamPolicyMessage || st.Suggestion != suggestHeaded {
		t.Fatalf("%+v %v", st, err)
	}
}
