package hosted

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Two real independent account cookies, an HTTPS proxy, a pinned inner device
// certificate and a live management WebSocket. Never use a real account here.
func TestAgentOwnerManagement(t *testing.T) {
	srv, endpoint := deviceTransportServer(t, true)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	post := func(c *http.Client, path, origin string, data any, want int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(data)
		req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body map[string]any
		if json.NewDecoder(resp.Body).Decode(&body) != nil || resp.StatusCode != want {
			t.Fatalf("%s got %d, want %d (%v)", path, resp.StatusCode, want, body["error"])
		}
		return body
	}
	account := func(name string) *http.Client {
		c := *srv.Client()
		c.Jar, _ = cookiejar.New(nil)
		post(&c, "/v1/signup", srv.URL, map[string]string{"email": name + "@example.test", "password": rand.Text()}, 200)
		return &c
	}
	owner, other := account("owner"), account("other")
	invite := post(owner, "/v1/bootstrap", srv.URL, struct{}{}, 201)
	link, err := hostwire.ParseLink(invite["url"].(string))
	if err != nil || link.FP != endpoint.FP {
		t.Fatal("expected a pinned link")
	}
	id := registryKey(t)
	proof, err := hostwire.NewRequest(link, id, "test-agent")
	if err != nil {
		t.Fatal(err)
	}
	dev := deviceTransportClient(t, srv, link.TLSConfig(id))
	binding := post(dev, "/v1/bootstrap/redeem", "", proof, 200)
	url := "wss://" + srv.Listener.Addr().String() + "/v1/relay/" + binding["tenant_id"].(string) + "/agent"
	command := map[string]any{"device_id": id.ID, "action": "status", "input": struct{}{}}
	const path = "/v1/agent"
	post(srv.Client(), path, srv.URL, command, 401)
	post(owner, path, "https://other.example.test", command, 403)
	post(owner, path, srv.URL, command, 409)
	bad := deviceTransportClient(t, srv, link.TLSConfig(registryKey(t)))
	if ws, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: bad, Subprotocols: []string{saaswire.Protocol}}); err == nil || ws != nil || resp == nil || resp.StatusCode != 401 {
		t.Fatal("unknown certificate")
	}
	ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: dev, Subprotocols: []string{saaswire.Protocol}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ten, err := srv.Config.Handler.(*Platform).getTenant(binding["tenant_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	waitAgentRegistration(t, ten, id.ID, nil)
	post(other, path, srv.URL, command, 404)
	post(owner, path, srv.URL, map[string]any{"device_id": id.ID, "action": "service.restart", "input": map[string]string{"unit": "other"}}, 400)
	post(owner, path, srv.URL, map[string]any{"tenant_id": binding["tenant_id"], "device_id": id.ID, "action": "status", "input": struct{}{}}, 400)
	// No denied call may be forwarded. Match one in-flight request by its ID.
	ch := make(chan error, 1)
	go func() {
		_, raw, err := ws.Read(ctx)
		var cmd saaswire.Command
		if err == nil && saaswire.Decode(raw, &cmd) && cmd.Action == "status" && len(cmd.ID) == 32 {
			err = saaswire.Send(ctx, ws, saaswire.Reply{ID: cmd.ID, Result: json.RawMessage(`{"role":"agent"}`)})
		} else if err == nil {
			err = errInvalid
		}
		ch <- err
	}()
	result := post(owner, path, srv.URL, command, 200)
	if result["result"].(map[string]any)["role"] != "agent" || <-ch != nil {
		t.Fatal("invalid result")
	}
	// A device-supplied diagnostic never becomes a browser error code.
	go func() {
		_, raw, err := ws.Read(ctx)
		var cmd saaswire.Command
		if err == nil && saaswire.Decode(raw, &cmd) {
			err = saaswire.Send(ctx, ws, saaswire.Reply{ID: cmd.ID, Error: strings.Repeat("private", 100)})
		}
		ch <- err
	}()
	if post(owner, path, srv.URL, command, 409)["error"] != "agent_failed" || <-ch != nil {
		t.Fatal("unsafe diagnostic")
	}
	post(owner, "/v1/revoke", srv.URL, map[string]string{"device_id": id.ID}, 200)
	post(owner, path, srv.URL, command, 404)
	if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("agent control socket did not close on revoke")
	}
}
