package saaspoll

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func request(op, auth string, n int, data []byte) *http.Request {
	r := httptest.NewRequest(http.MethodPost, Path, bytes.NewReader(data))
	r.TLS = &tls.ConnectionState{Version: tls.VersionTLS13}
	r.Header.Set("Content-Type", mediaType)
	r.Header.Set(opHeader, op)
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	switch op {
	case "pull":
		r.Header.Set(ackHeader, strconv.Itoa(n))
	case "push":
		r.Header.Set(seqHeader, strconv.Itoa(n))
	}
	return r
}

func send(t *testing.T, h http.Handler, r *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") || (want >= 400 && w.Body.Len() != 0) {
		t.Fatalf("%s: status %d, expected %d, body %d bytes", r.Header.Get(opHeader), w.Code, want, w.Body.Len())
	}
	return w
}

func openSession(t *testing.T, h http.Handler) string {
	t.Helper()
	w := send(t, h, request("open", "", 0, nil), 201)
	if w.Body.Len() != keySize {
		t.Fatal("unexpected open response")
	}
	return "Bearer " + base64.RawURLEncoding.EncodeToString(w.Body.Bytes())
}

func TestFixedEndpoint(t *testing.T) {
	h := Handler(t.Context(), func(c net.Conn, _ string) { io.Copy(io.Discard, c) })
	for _, modify := range []func(*http.Request){
		func(r *http.Request) { r.Method = "GET" },
		func(r *http.Request) { r.TLS = nil },
		func(r *http.Request) { r.URL.Path = Path + "/other" },
		func(r *http.Request) { r.URL.RawQuery = "target=other" },
		func(r *http.Request) { r.URL.ForceQuery = true },
		func(r *http.Request) { r.URL.RawPath = "/v1/device%2dpoll" },
		func(r *http.Request) { r.Header.Add(opHeader, "open") },
		func(r *http.Request) { r.Header.Set("Upgrade", "websocket") },
		func(r *http.Request) { r.Header.Set("Origin", "https://example.com") },
		func(r *http.Request) { r.Header.Set("Cookie", "sid=test") },
		func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
	} {
		r := request("open", "", 0, nil)
		modify(r)
		send(t, h, r, 400)
	}
	send(t, h, request("open", "", 0, []byte{1}), 400)
	send(t, h, request("pull", "", 0, nil), 403)
	send(t, h, request("pull", "Bearer "+strings.Repeat("x", 43), 0, nil), 410)
	key := openSession(t, h)
	r := request("close", key, 0, nil)
	r.Header.Add("Authorization", key)
	send(t, h, r, 403)
	send(t, h, request("push", key, 1, make([]byte, blockSize+1)), 400)
	send(t, h, request("push", key, 0, []byte{0}), 400)
	r = request("pull", key, 0, nil)
	r.Header.Add(ackHeader, "0")
	send(t, h, r, 400)
	send(t, h, request("close", key, 0, nil), 204)
	send(t, h, request("push", key, 1, []byte{1}), 410)
}

func TestSequenceAndReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := Handler(t.Context(), func(c net.Conn, _ string) { io.Copy(c, c) })
		key := openSession(t, h)
		for range 2 {
			w := send(t, h, request("push", key, 1, []byte{1}), 204)
			if w.Header().Get(ackHeader) != "1" {
				t.Fatal("push ACK")
			}
		}
		for range 2 {
			w := send(t, h, request("pull", key, 0, nil), 200)
			if w.Header().Get(seqHeader) != "1" || !bytes.Equal(w.Body.Bytes(), []byte{1}) {
				t.Fatal("retransmitted bytes")
			}
		}
		send(t, h, request("push", key, 1, []byte{2}), 409)
		send(t, h, request("pull", key, 0, nil), 410)
		key = openSession(t, h)
		send(t, h, request("push", key, 2, []byte{2}), 409)
		key = openSession(t, h)
		send(t, h, request("pull", key, 1, nil), 409)
	})
}

func TestLongPollAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := Handler(t.Context(), func(c net.Conn, _ string) { io.Copy(io.Discard, c) })
		key := openSession(t, h)
		started := time.Now()
		send(t, h, request("push", key, 1, []byte{1}), 204)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.ServeHTTP(httptest.NewRecorder(), request("pull", key, 0, nil).WithContext(ctx))
		}()
		synctest.Wait()
		send(t, h, request("pull", key, 0, nil), 429)
		cancel()
		<-done
		if time.Since(started) != 0 {
			t.Fatal("cancelled poll held the stream")
		}
		for range 4 {
			before := time.Now()
			w := send(t, h, request("pull", key, 0, nil), 204)
			if time.Since(before) != 20*time.Second || w.Header().Get(seqHeader) != "0" {
				t.Fatal("heartbeat interval or sequence")
			}
		}
		send(t, h, request("pull", key, 0, nil), 410)
		if time.Since(started) != idleLimit {
			t.Fatal("heartbeats extended idle lifetime")
		}
	})
}

func TestCapacityAndBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := Handler(t.Context(), func(c net.Conn, _ string) { io.Copy(io.Discard, c) })
		for range maxStreams {
			openSession(t, h)
		}
		send(t, h, request("open", "", 0, nil), 503)
		time.Sleep(firstByte)
		synctest.Wait()
		openSession(t, h)
		// The inner reader is blocked writing to a peer that never polls.
		blocked := Handler(t.Context(), func(c net.Conn, _ string) { c.Write([]byte{1}) })
		key := openSession(t, blocked)
		start := time.Now()
		send(t, blocked, request("push", key, 1, []byte{1}), 410)
		if time.Since(start) != writeLimit {
			t.Fatal("missing bounded write wait")
		}
	})
}
