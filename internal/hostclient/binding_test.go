package hostclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

func testIssuer(t *testing.T, gate func()) hostwire.Link {
	t.Helper()
	peer, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	fp := hostwire.Fingerprint(peer.TLSCertificate().Leaf)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gate != nil {
			gate()
		}
		b := hostwire.Binding{Server: "https://" + r.Host, FP: fp, TenantID: "t-123456789abc", Peer: peer.Document("edge"), DeviceID: r.TLS.PeerCertificates[0].Subject.CommonName}
		_ = json.NewEncoder(w).Encode(b)
	}))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{*peer.TLSCertificate()}, ClientAuth: tls.RequireAnyClientCert}
	s.StartTLS()
	t.Cleanup(s.Close)
	return hostwire.Link{Server: s.URL, FP: fp, Token: hostwire.NewToken()}
}

func TestResumeInterruptedBinding(t *testing.T) {
	state := t.TempDir()
	dir := hostedDir(state)
	path := filepath.Join(dir, bindingFile)
	// Make the final rename fail after the server has already redeemed the link.
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	link := testIssuer(t, nil)
	if _, err := Bind(t.Context(), state, link, "agent"); err == nil {
		t.Fatal("expected a publication error")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	checkPrivate := func(path string) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
			t.Fatal("missing private binding state", err)
		}
		raw, err := os.ReadFile(path)
		if err != nil || bytes.Contains(raw, []byte(link.Token)) || bytes.Contains(raw, []byte("private_key")) {
			t.Fatal("invalid binding state or persisted secret")
		}
	}
	checkPrivate(filepath.Join(dir, receiptFile))
	other := testIssuer(t, func() { t.Error("redeemed another link before recovering the receipt") })
	if _, err := Bind(t.Context(), state, other, "agent"); !errors.Is(err, errPending) {
		t.Fatal("new bind displaced an unpublished receipt", err)
	}
	b, err := Resume(t.Context(), state)
	if err != nil || b.Server != link.Server || b.FP != link.FP || b.TenantID != "t-123456789abc" {
		t.Fatal("resume failed", err)
	}
	checkPrivate(path)
	if _, err := os.Stat(filepath.Join(dir, receiptFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("receipt remained after publication")
	}
	if _, err := Unbind(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if _, err := Resume(t.Context(), state); err == nil {
		t.Fatal("resume reinstated an unbound device")
	}
	id, err := device.LoadIdentity(t.Context(), state)
	if err != nil || id.ID != b.DeviceID {
		t.Fatal("unbind changed the persistent identity")
	}
}

func TestConcurrentBindAcrossProcesses(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if state := os.Getenv("XMESH_TEST_BIND_COMPETITOR"); state != "" {
		var link hostwire.Link
		if err := json.NewDecoder(os.Stdin).Decode(&link); err != nil {
			t.Fatal(err)
		}
		if _, err := Bind(ctx, state, link, "agent"); !errors.Is(err, errBusy) {
			t.Fatal("expected a busy binding operation", err)
		}
		return
	}
	state := t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	first := testIssuer(t, func() {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	var rejected atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rejected.Add(1)
		w.WriteHeader(http.StatusConflict)
	}))
	defer other.Close()
	second := hostwire.Link{Server: other.URL, FP: hostwire.Fingerprint(other.Certificate()), Token: hostwire.NewToken()}
	done := make(chan error, 1)
	go func() {
		_, err := Bind(ctx, state, first, "agent")
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first redemption did not start")
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConcurrentBindAcrossProcesses$")
	cmd.Env = append(os.Environ(), "XMESH_TEST_BIND_COMPETITOR="+state)
	raw, _ := json.Marshal(second)
	cmd.Stdin = bytes.NewReader(raw)
	output, err := cmd.CombinedOutput()
	close(release)
	if firstErr := <-done; firstErr != nil {
		t.Fatal("first redemption lost its receipt", firstErr)
	}
	if err != nil || rejected.Load() != 0 {
		t.Fatalf("concurrent bind reached redemption: %v %s", err, output)
	}
	if _, err := Bind(ctx, state, second, "agent"); err == nil || rejected.Load() != 1 {
		t.Fatal("operation lock was not released after publication")
	}
	if b, err := Resume(ctx, state); err != nil || b.Server != first.Server {
		t.Fatal("rejected bind displaced the first binding", err)
	}
}

func TestUnbindFencesInFlightRedemption(t *testing.T) {
	state := t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	link := testIssuer(t, func() {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := Bind(ctx, state, link, "agent")
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("redeem did not start")
	}
	if _, err := Unbind(ctx, state); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, errChanged) {
			t.Fatal("stale redemption completed after unbind", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unbind left the stalled redemption holding the operation lock")
	}
	close(release)
	for _, name := range []string{bindingFile, receiptFile} {
		if _, err := os.Stat(filepath.Join(hostedDir(state), name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("binding state reappeared")
		}
	}
}
