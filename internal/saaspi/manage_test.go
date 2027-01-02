package saaspi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tzf1003/xmesh/internal/saaswire"
	"github.com/zalando/go-keyring"
)

func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}

func fixture(base string) saaswire.PiProfile {
	return saaswire.PiProfile{ID: "gateway", Name: "网关", Revision: 3, Provider: "custom", Protocol: saaswire.PiCompletions, BaseURL: base, Models: []string{"first", "second"}, DefaultModel: "second", ModelNames: map[string]string{"second": "模型二"}, Secret: rand.Text()}
}
func command(t *testing.T, action string, input any) saaswire.Command {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	rand.Read(id)
	return saaswire.Command{ID: hex.EncodeToString(id), Action: action, Input: raw}
}
func call(t *testing.T, m *Manager, action string, input any) map[string]any {
	t.Helper()
	cmd := command(t, action, input)
	if cmd.Parse() == nil {
		t.Fatalf("wire rejected %s", action)
	}
	out, code := m.Manage(t.Context(), cmd, nil)
	if code != "" {
		t.Fatalf("%s: %s", action, code)
	}
	return out.(map[string]any)
}
func rejected(t *testing.T, m *Manager, action string, input any, want string) {
	t.Helper()
	out, code := m.Manage(t.Context(), command(t, action, input), nil)
	if code != want || out != nil {
		t.Fatalf("%s got %q, want %q", action, code, want)
	}
}
func publicKey(t *testing.T, m *Manager) []byte {
	t.Helper()
	raw, _ := json.Marshal(call(t, m, "pi.public_key", struct{}{}))
	var k struct {
		PublicKey []byte `json:"public_key"`
	}
	if !saaswire.Decode(raw, &k) || len(k.PublicKey) != 32 {
		t.Fatal("invalid public key reply")
	}
	return k.PublicKey
}
func deployProfile(t *testing.T, m *Manager, p saaswire.PiProfile) {
	t.Helper()
	payload, err := saaswire.SealPi(p, publicKey(t, m))
	if err != nil {
		t.Fatal(err)
	}
	call(t, m, "pi.deploy", payload)
}
func TestSealedAssignments(t *testing.T) {
	dir := t.TempDir()
	m, other := New(dir), New(t.TempDir())
	pub := publicKey(t, m)
	if !bytes.Equal(pub, publicKey(t, New(dir))) || bytes.Equal(pub, publicKey(t, other)) {
		t.Fatal("device binding")
	}
	p := fixture("https://gateway.example/v1")
	p.Secret = strings.Repeat(p.Secret, 160)[:4096]
	seal := func() saaswire.PiSealed {
		v, err := saaswire.SealPi(p, pub)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	rejected(t, other, "pi.deploy", seal(), "invalid_request")
	check := func(active bool) {
		t.Helper()
		raw, _ := json.Marshal(call(t, New(dir), "pi.profiles", struct{}{}))
		var data struct {
			Profiles []saaswire.PiProfile `json:"profiles"`
		}
		if json.Unmarshal(raw, &data) != nil || data.Profiles == nil || bytes.Contains(raw, []byte(`"secret"`)) || bytes.Contains(raw, []byte(p.Secret)) {
			t.Fatal("invalid profiles response")
		}
		if !active {
			if len(data.Profiles) != 0 {
				t.Fatal("still assigned")
			}
			return
		}
		if len(data.Profiles) != 1 {
			t.Fatal("missing assignment")
		}
		got := data.Profiles[0]
		if got.ID != p.ID || got.Revision != p.Revision || !slices.Equal(got.Models, p.Models) || got.DefaultModel != p.DefaultModel {
			t.Fatal("assignment mismatch")
		}
		key, err := m.secret(profileView{got, true})
		if err != nil || key != p.Secret {
			t.Fatal("credential mismatch")
		}
	}
	deploy := func() {
		t.Helper()
		raw, _ := json.Marshal(call(t, m, "pi.deploy", seal()))
		if bytes.Contains(raw, []byte(p.Secret)) {
			t.Fatal("credential in deploy reply")
		}
		check(true)
	}
	check(false)
	deploy()
	deploy()
	p.Models = []string{"first"}
	p.DefaultModel = "first"
	p.ModelNames = nil
	deploy()
	rejected(t, m, "pi.test", saaswire.PiTest{ProfileID: p.ID, Model: "second"}, "invalid_request")
	old := p
	p.Secret = rand.Text()
	rejected(t, m, "pi.deploy", seal(), "revision_conflict")
	p = old
	remove := saaswire.PiRemove{ProfileID: p.ID, Revision: p.Revision}
	erased := func() {
		for i := 0; i < 4; i++ {
			if _, err := keyring.Get(keyService, m.chunkAccount(keyID(old), i)); !errors.Is(err, keyring.ErrNotFound) {
				t.Fatal("retained credential")
			}
		}
	}
	call(t, m, "pi.remove", remove)
	call(t, m, "pi.remove", remove)
	check(false)
	erased()
	p.Revision--
	rejected(t, m, "pi.deploy", seal(), "revision_conflict")
	p = old
	deploy()
	p.Revision++
	p.Secret = rand.Text()
	deploy()
	erased()
	rejected(t, m, "pi.remove", remove, "revision_conflict")
	oldKey := keyID(p)
	next := p
	next.Revision++
	next.Secret = ""
	deployProfile(t, m, next)
	if _, err := keyring.Get(keyService, m.chunkAccount(oldKey, 0)); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatal("explicit credential removal")
	}
	rejected(t, m, "pi.deploy", p, "invalid_request")
	files, err := os.ReadDir(m.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		raw, e := os.ReadFile(filepath.Join(m.dir, f.Name()))
		info, _ := f.Info()
		if e != nil || !regular(info) || bytes.Contains(raw, []byte(old.Secret[:32])) || bytes.Contains(raw, []byte(p.Secret)) {
			t.Fatal("unsafe state")
		}
	}
}
func TestKeyringUnavailable(t *testing.T) {
	keyring.MockInitWithError(errors.New("private error"))
	defer keyring.MockInit()
	m := New(t.TempDir())
	rejected(t, m, "pi.public_key", struct{}{}, "pi_failed")
}

func TestStopCommitBoundary(t *testing.T) {
	m := New(t.TempDir())
	beforeCtx, beforeCancel := context.WithCancel(t.Context())
	defer beforeCancel()
	if err := m.begin("before", flight{profile: "p", cancel: beforeCancel}, 1); err != nil {
		t.Fatal(err)
	}
	if !m.stop("before") || beforeCtx.Err() != context.Canceled {
		t.Fatal("stop was not accepted before commit")
	}
	m.finish("before")

	afterCtx, afterCancel := context.WithCancel(t.Context())
	defer afterCancel()
	if err := m.begin("after", flight{profile: "p", cancel: afterCancel}, 1); err != nil {
		t.Fatal(err)
	}
	if !m.beginCommit("after", afterCtx) || m.stop("after") || afterCtx.Err() != nil {
		t.Fatal("commit boundary did not reject stop")
	}
	m.finish("after")
}

func TestInterruptedCredentialUpdate(t *testing.T) {
	dir := t.TempDir()
	m := New(dir)
	p := fixture("https://gateway.example/v1")
	deployProfile(t, m, p)
	next := p
	next.Revision++
	next.Secret = rand.Text()
	err := m.locked(t.Context(), func() error {
		c, err := m.catalog(t.Context())
		if err != nil {
			return err
		}
		// Simulate process exit after writing the key but before activation.
		return m.stage(t.Context(), c, next, next.Secret)
	})
	if err != nil {
		t.Fatal(err)
	}
	m = New(dir)
	profiles := call(t, m, "pi.profiles", struct{}{})["profiles"].([]profileOut)
	if len(profiles) != 1 || profiles[0].Revision != p.Revision {
		t.Fatal("interrupted deployment activated")
	}
	if _, err := keyring.Get(keyService, m.chunkAccount(keyID(next), 0)); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatal("staged credential retained")
	}
	if key, err := m.secret(profiles[0].profileView); err != nil || key != p.Secret {
		t.Fatal("lost original credential")
	}
	deployProfile(t, m, next)
}

func TestRuntimeAndPresets(t *testing.T) {
	m := New(t.TempDir())
	items := call(t, m, "pi.presets", struct{}{})["presets"].([]result)
	seen := map[string]bool{}
	for _, item := range items {
		provider := item["provider"].(string)
		if seen[provider] || provider != "custom" && !saaswire.PiBaseURL(item["base_url"].(string)) {
			t.Fatal("invalid preset", provider)
		}
		seen[provider] = true
	}
	for _, id := range []string{"openai", "google", "anthropic", "deepseek", "qwen", "moonshot", "openrouter", "xai", "groq", "mistral", "custom", "local"} {
		if !seen[id] {
			t.Error("missing preset", id)
		}
	}
	requireWorker(t)
	status := call(t, m, "pi.runtime", struct{}{})
	if status["ok"] != true || status["bundle"] != true || status["node_version"] == nil || status["minimum_node"] != "22.19.0" || status["install_url"] != "https://nodejs.org/en/download" {
		t.Fatal("runtime status", status)
	}
}
