package saasci

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestGiteaLifecycle(t *testing.T) {
	for _, tc := range []struct{ result, status string }{
		{"success", "succeeded"}, {"failure", "failed"}, {"cancelled", "cancelled"}, {"skipped", "completed"}, {"unknown", "completed"},
	} {
		t.Run(tc.result, func(t *testing.T) {
			var h jobHistory
			in := sample("gitea")
			cancelled := false
			p := listener{status: "online", emit: h.handler(in), cancel: func() { cancelled = true }}
			p.giteaLine("time=2026-12-20T00:00:00Z level=info msg=\"task started\" job=\"job failed\" task_id=42")
			p.giteaLine("level=info msg=\"task started\" task_id=42")
			rows := h.list()
			if p.status != "busy" || len(rows) != 1 || rows[0].Status != "running" {
				t.Fatal("start")
			}
			p.drain()
			if cancelled {
				t.Fatal("early drain")
			}
			p.giteaLine("level=info msg=\"post-task script stdout: xmesh-result 41 success\"")
			if p.status != "busy" || cancelled {
				t.Fatal("stale completion")
			}
			line := "time=2026-12-20T00:00:01Z level=info msg=\"post-task script stdout: xmesh-result 42 " + tc.result + "\""
			p.giteaLine(line)
			p.giteaLine(line)
			end := h.list()
			if len(end) != 1 || end[0].ID != rows[0].ID || end[0].Status != tc.status || end[0].FinishedAt == "" || p.status != "online" || !cancelled {
				t.Fatal("result", p.status)
			}
		})
	}
}

func TestGiteaIgnoresUnrelatedMessages(t *testing.T) {
	p := listener{status: "online", emit: func(string) { t.Fatal("unexpected job event") }}
	for _, s := range []string{
		"level=info msg=\"task started\" job=\"foo task_id=9\"",
		"level=info msg=\"task started\" task_id=0",
		"level=info msg=\"output: task started\" task_id=1",
		"level=info msg=\"task started\" task_id=xyz",
		"level=info msg=\"task started\" task_id=3 task_id=4",
		"level=info msg=\"task started\" task_id=1 raw_output=true",
		"time=invalid level=info msg=\"task started\" task_id=1",
		"level=info msg=\"post-task script stdout: xmesh-result 88 success\"",
		"level=info msg=\"running job with matrix\" job=\"job failed\"",
	} {
		if !p.giteaLine(s) {
			t.Fatal("unhandled structured line")
		}
	}
	if p.status != "online" {
		t.Fatal("unrelated messages changed listener")
	}
}

func TestGiteaConfigAndAPI(t *testing.T) {
	in := sample("gitea")
	in.Mode = "host"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/repos/team/build/actions/runners/registration-token" {
			t.Error("unexpected request")
		}
		w.Write([]byte("{\"token\":\"issued\"}"))
	}))
	defer srv.Close()
	in.Source.BaseURL = srv.URL
	dir := t.TempDir()
	file := filepath.Join(t.TempDir(), "local.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(file, ca, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(giteaCAEnv, file)
	f := fleet{client: &http.Client{}}
	token, err := f.ticket(t.Context(), in)
	if err != nil || token != "issued" || f.client.Transport != nil {
		t.Fatal("custom CA", err)
	}
	for _, v := range []invocation{registration(in, token, "_work"), daemon(in)} {
		cmd, _, err := command(t.Context(), in, dir, v)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(cmd.Args, "--config") || !slices.Contains(cmd.Args, giteaConfigName) || strings.Contains(strings.Join(cmd.Args, " "), file) || strings.Contains(strings.Join(cmd.Env, " "), file) {
			t.Fatal("config channel")
		}
		b, err := os.ReadFile(filepath.Join(dir, giteaConfigName))
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Runner struct {
				CA       string `json:"ca_file"`
				Insecure bool
				Script   string `json:"post_task_script"`
			}
		}
		if json.Unmarshal(b, &cfg) != nil || cfg.Runner.Insecure || cfg.Runner.CA == "" || cfg.Runner.Script == "" || strings.Contains(string(b), token) || strings.Contains(string(b), file) {
			t.Fatal("config")
		}
		if !regular(filepath.Join(dir, cfg.Runner.CA), 1<<20) || !regular(filepath.Join(dir, cfg.Runner.Script), 1<<16) {
			t.Fatal("files")
		}
	}
	t.Setenv(giteaCAEnv, "")
	if _, err = f.ticket(t.Context(), in); err == nil {
		t.Fatal("CA escaped local configuration")
	}
	if _, _, err = command(t.Context(), in, dir, daemon(in)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, giteaConfigName))
	if err != nil || strings.Contains(string(b), "ca_file") || strings.Contains(string(b), "\"insecure\":true") {
		t.Fatal("default trust")
	}
}

func TestGiteaRejectsInvalidLocalCA(t *testing.T) {
	d := t.TempDir()
	bad := filepath.Join(d, "bad.pem")
	if err := os.WriteFile(bad, []byte("malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"relative.pem", d, bad, filepath.Join(d, "absent")} {
		t.Setenv(giteaCAEnv, v)
		in := sample("gitea")
		if _, _, err := command(t.Context(), in, d, daemon(in)); err == nil {
			t.Fatal("accepted bad CA")
		}
	}
}

func TestGiteaStream(t *testing.T) {
	var history jobHistory
	p := listener{provider: "gitea", status: "starting", emit: history.handler(sample("gitea"))}
	write := func(line string) { p.Write([]byte(line + "\r\n")) }
	write(`time="2026-10-02T10:11:12Z" level=info msg="runner: r, with version: v6, with labels: [example], declare successfully"`)
	if p.state() != "online" {
		t.Fatal("declaration")
	}
	write("Job failed")
	write("Received task")
	write(`level=info msg="task started" task_id=1 job=` + strings.Repeat("x", 8192))
	if len(history.list()) != 0 {
		t.Fatal("untrusted or oversized line")
	}
	p.Write([]byte(`level=info msg="task star`))
	write(`ted" job="private job failed task_id=7" task_id=17`)
	write(`level=info msg="post-task script stdout: xmesh-result 17 success" raw_output=true`)
	write(`level=info msg="post-task script stdout: xmesh-result 17 other"`)
	write(`level=warning msg="post-task script \"./gitea-result.sh\" for task 170: cannot execute"`)
	if p.state() != "busy" || len(history.list()) != 1 {
		t.Fatal("premature completion")
	}
	write(`level=warning msg="post-task script \"./gitea-result.sh\" for task 17: cannot execute"`)
	write(`level=info msg="task started" task_id=17`)
	if p.state() != "online" || history.list()[0].Status != "completed" {
		t.Fatal("hook failure")
	}
	write(`level=info msg="task started" task_id=18`)
	write(`level=info msg="task started" task_id=19`)
	write(`level=info msg="post-task script stdout: xmesh-result 18 failure"`)
	write(`level=info msg="post-task script stdout: xmesh-result 19 success"`)
	rows := history.list()
	if len(rows) != 3 || rows[1].Status != "completed" || rows[0].Status != "succeeded" || p.state() != "online" {
		t.Fatal("cross-task state")
	}
	raw, _ := json.Marshal(rows)
	if bytes.Contains(raw, []byte("private job")) || bytes.Contains(raw, []byte("task_id")) {
		t.Fatal("raw daemon data in job history")
	}
}

func TestGiteaTrustIsLocal(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "root.pem")
	root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(file, root, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(giteaCAEnv, file)
	roots := x509.NewCertPool()
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	f := fleet{client: &http.Client{Transport: transport}}
	defer f.client.CloseIdleConnections()
	for _, provider := range []string{"gitea", "gitlab", "github"} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := f.providerRequest(provider, req)
		if res != nil {
			res.Body.Close()
		}
		if (err == nil) != (provider == "gitea") {
			t.Fatal("wrong provider trust", provider)
		}
	}
	if !roots.Equal(x509.NewCertPool()) || transport.TLSClientConfig.RootCAs != roots {
		t.Fatal("mutated shared trust")
	}
	source := sample("gitea").Source
	s, _ := json.Marshal(source)
	var remote map[string]any
	if json.Unmarshal(s, &remote) != nil {
		t.Fatal("fixture")
	}
	for _, key := range []string{"ca_file", "ca_path", "config", "insecure", giteaCAEnv} {
		remote[key] = file
		raw, _ := json.Marshal(map[string]any{"source": remote})
		if saaswire.ParseCI(saaswire.Command{Action: "ci.test", Input: raw}) != nil {
			t.Fatal("accepted remote configuration", key)
		}
		delete(remote, key)
	}
	link := filepath.Join(t.TempDir(), "link")
	if os.Symlink(file, link) == nil {
		t.Setenv(giteaCAEnv, link)
		if _, err := giteaCA(); err == nil {
			t.Fatal("accepted CA symlink")
		}
		t.Setenv(giteaCAEnv, file)
	}
	for _, bad := range [][]byte{
		append(bytes.Clone(root), []byte("unexpected data")...),
		append([]byte("-----BEGIN CERTIFICATE-----\ninvalid\n"), root...),
		append(bytes.Clone(root), pem.EncodeToMemory(&pem.Block{Type: "UNRELATED", Bytes: []byte("text")})...),
		bytes.Repeat([]byte("x"), 1<<20+1),
	} {
		if err := os.WriteFile(file, bad, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := giteaCA(); err == nil {
			t.Fatal("invalid CA input")
		}
	}
}
