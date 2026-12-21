package saasdaemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Exercise the real Task Scheduler's XML round-trip on a disposable runner.
// The task and trigger stay disabled throughout, including in Session 0.
func TestNativeClassicTaskRemoval(t *testing.T) {
	if os.Getenv("XMESH_TEST_SAAS_LOGIN_BINARY") == "" {
		t.Skip("requires the native service test runner")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	s, err := currentUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := sha256.Sum256([]byte(s.user))
	s.platform = "windows"
	s.name = fmt.Sprintf("xmesh-retire-%s-%x", strings.ToLower(rand.Text()[:10]), sid[:6])
	root := t.TempDir()
	s.executable = filepath.Join(root, "xmesh-background.exe")
	if err := os.WriteFile(s.executable, []byte("disabled fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if !ownedProgram(s.executable) {
		t.Log("runner owns files through a shared group, preserving the program")
	}
	s.origin = "https://example.invalid"
	doc, err := s.taskXMLEnabled(false)
	if err != nil {
		t.Fatal(err)
	}
	var args bytes.Buffer
	if err := xml.EscapeText(&args, []byte(windows.ComposeCommandLine([]string{"serve", "--config", filepath.Join(root, "xmesh.yaml"), "--state-dir", root}))); err != nil {
		t.Fatal(err)
	}
	doc = strings.Replace(doc, "connector run --server "+s.origin, args.String(), 1)
	doc = strings.Replace(doc, "<LogonTrigger><Enabled>true</Enabled>", "<LogonTrigger><Enabled>false</Enabled>", 1)
	if _, err := runWithScheduler(ctx, s, func(f *windowsFolder) (bool, error) { return true, f.register(doc, false) }); err != nil {
		t.Fatal("create disabled classic test task", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		_, err := runWithScheduler(cleanup, s, func(f *windowsFolder) (bool, error) {
			current, e := f.classic()
			if errors.Is(e, errNotNode) {
				return true, nil
			}
			if e != nil || current.Source != root || current.Executable != s.executable || current.Enabled || current.Running {
				return false, errClassicChanged
			}
			return true, f.remove()
		})
		if err != nil {
			t.Error("test task cleanup", err)
		}
	}()
	old, err := FindClassic(ctx, root)
	if err != nil || old.Name != s.name || old.Running || old.Enabled || old.Executable != s.executable {
		t.Fatal("classic task discovery", err)
	}
	state := filepath.Join(root, "platform")
	r, err := old.PlanRemoval(ctx)
	if err != nil || len(r.Programs) != 0 {
		t.Fatal("unexpected program selection", err)
	}
	if err := r.Backup(ctx, old, state); err != nil {
		t.Fatal("private backup", err)
	}
	if err := r.Uninstall(ctx, old, state); err != nil {
		t.Fatal("unregister", err)
	}
	if _, err := s.classicInfo(ctx); !IsAbsent(err) {
		t.Fatal("registration survived removal", err)
	}
	if err := r.Reinstall(ctx, old, state); err != nil {
		t.Fatal("restore task", err)
	}
	if live, err := s.classicInfo(ctx); err != nil || live != old {
		t.Fatal("restored registration differs", err)
	}
}
