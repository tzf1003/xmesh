package saaspi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/privdir"
)

func TestBindingIsolationAndSelection(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "account-a"))
	b := New(filepath.Join(dir, "account-b"))
	if err := b.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Chat(t.Context(), "hello"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("unconfigured chat: %v", err)
	}
	if err := a.Configure("openrouter", "vendor/model-v2.0:free"); err != nil {
		t.Fatal(err)
	}
	if err := a.update(t.Context(), func(s *session) error {
		s.Destination = strings.Repeat("a", 64)
		s.append(turn{User: "question", Assistant: "answer"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if privdir.Verify(a.dir) != nil {
		t.Fatal("conversation directory is not private")
	}
	a = New(filepath.Join(dir, "account-a"))
	if p, m := a.Model(); p != "openrouter" || m != "vendor/model-v2.0:free" {
		t.Fatal("selection was not restored")
	}
	if err := a.Configure(a.Model()); err != nil {
		t.Fatal(err)
	}
	if s, err := a.read(); err != nil || len(s.History) != 1 {
		t.Fatal("reapplying the current selection lost history")
	}
	if p, m := b.Model(); p != "" || m != "" {
		t.Fatal("second account inherited the first selection")
	}
	if err := a.Configure("openai", "gpt-4o-mini"); err != nil {
		t.Fatal(err)
	}
	assertPrivate(t, a.dir, "question", "answer", "openrouter")
}

func TestRemoteInput(t *testing.T) {
	m := New(t.TempDir())
	if err := m.Configure("local", "qwen2.5:7b"); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"", "unknown", "OPENAI", "local\n", "https://example.invalid", "local/api", "__proto__"} {
		if err := m.Configure(provider, "model"); !errors.Is(err, ErrInvalid) {
			t.Fatal("unexpected provider accepted")
		}
	}
	for _, model := range []string{"", "https://example.invalid", "127.0.0.1:88", "../name", "a//b", "a/../b", "model?api_key=x", "sk-example", "a b", "a\n", "--option", strings.Repeat("x", 161)} {
		if err := m.Configure("local", model); !errors.Is(err, ErrInvalid) {
			t.Fatal("unexpected model accepted")
		}
	}
	if p, id := m.Model(); p != "local" || id != "qwen2.5:7b" {
		t.Fatal("invalid request changed state")
	}
	for _, text := range []string{"", "\t \n", "\xff", "a\x00b", strings.Repeat("字", maxInput/3+1)} {
		if _, err := m.Chat(t.Context(), text); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid input accepted")
		}
	}
}

func TestDeviceCredentials(t *testing.T) {
	for _, raw := range []string{"http://localhost:11434/v1/", "http://127.0.0.1:1234", "https://[::1]/api/v1"} {
		if localURL(raw) != strings.TrimSuffix(raw, "/") {
			t.Fatalf("loopback URL rejected: %s", raw)
		}
	}
	for _, raw := range []string{"", "http://10.0.0.1", "https://example.invalid", "http://localhost.example.invalid", "http://127.0.0.1:0", "http://127.0.0.1:70000", "file:///v1", "http://name@localhost", "http://localhost/v1?key=", "http://localhost/#x", "http://localhost/../v1", "http://localhost/%2f", "http://localhost\\host", "http://[::]"} {
		if localURL(raw) != "" {
			t.Fatalf("unsafe local service address accepted: %s", raw)
		}
	}
	t.Setenv("OPENAI_API_KEY", rand.Text())
	t.Setenv("OPENAI_BASE_URL", "http://example.invalid")
	t.Setenv("XMESH_PI_OPENAI_API_KEY", "")
	t.Setenv("XMESH_PI_LOCAL_BASE_URL", "http://127.0.0.1:11434/v1")
	t.Setenv("XMESH_PI_LOCAL_API_KEY", rand.Text())
	if _, _, err := credentials("openai"); !errors.Is(err, ErrNotConfigured) {
		t.Fatal("ambient credential used for a provider")
	}
	for id, endpoint := range providers {
		name := strings.ToUpper(id)
		if endpoint == "" {
			name, endpoint = "LOCAL", os.Getenv("XMESH_PI_LOCAL_BASE_URL")
		} else if !strings.HasPrefix(endpoint, "https://") {
			t.Fatal("cloud provider requires HTTPS")
		}
		key := rand.Text()
		t.Setenv("XMESH_PI_"+name+"_API_KEY", key)
		if got, actualKey, err := credentials(id); err != nil || got != endpoint || actualKey != key {
			t.Fatalf("provider mapping: %s", id)
		}
	}
	for _, invalid := range []string{"", "\n", "a b", "a\rb", strings.Repeat("x", 4097)} {
		t.Setenv("XMESH_PI_LOCAL_API_KEY", invalid)
		if _, _, err := credentials("local"); !errors.Is(err, ErrNotConfigured) {
			t.Fatal("invalid credential accepted")
		}
	}
}

func TestHistoryBounds(t *testing.T) {
	var s session
	for i := 0; i < maxTurns+3; i++ {
		s.append(turn{User: fmt.Sprint(i), Assistant: "ok"})
	}
	if len(s.History) != maxTurns || s.History[0].User != "3" {
		t.Fatal("expected newest turns")
	}
	large := turn{User: strings.Repeat("a", maxInput), Assistant: strings.Repeat("b", maxReply)}
	s.append(large)
	s.append(large)
	if len(s.History) != 1 || !reflect.DeepEqual(s.History[0], large) {
		t.Fatal("history byte budget must preserve the latest complete pair")
	}
}

func TestConcurrentManagers(t *testing.T) {
	dir := t.TempDir()
	m := New(dir)
	if err := m.Configure("local", "mock-chat"); err != nil {
		t.Fatal(err)
	}
	lock, err := filelock.Acquire(t.Context(), filepath.Join(m.dir, "session.lock"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err = New(dir).Chat(ctx, "timed out")
	lock.Close()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait deadline: %v", err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			err := New(dir).update(t.Context(), func(s *session) error {
				s.Destination = strings.Repeat("a", 64)
				s.append(turn{User: fmt.Sprint(i), Assistant: "ok"})
				return nil
			})
			if err != nil {
				t.Error(err)
			}
			if p, id := m.Model(); p != "local" || id != "mock-chat" {
				t.Error("torn model read")
			}
		})
	}
	wg.Wait()
	if s, err := m.read(); err != nil || len(s.History) != 8 {
		t.Fatal("concurrent update lost a turn")
	}
}

func TestDamagedState(t *testing.T) {
	m := New(t.TempDir())
	if err := m.Configure("local", "mock-chat"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.dir, "session.json")
	for _, bad := range []string{"{", `{"provider":"openai","model":"x","url":"bogus"}`, `{"provider":"local","model":"x","model":"y"}`, `{"provider":"unknown","model":"x"}`, strings.Repeat("x", maxState+1)} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if p, id := m.Model(); p != "" || id != "" {
			t.Fatal("exposed invalid settings")
		}
		if _, err := m.Chat(t.Context(), "hello"); !errors.Is(err, ErrState) {
			t.Fatalf("invalid state: %v", err)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(m.dir, "session.lock"), path); err != nil {
			t.Fatal(err)
		}
		if err := m.Reset(); !errors.Is(err, ErrState) {
			t.Fatalf("linked state: %v", err)
		}
	}
}
