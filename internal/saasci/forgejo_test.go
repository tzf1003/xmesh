package saasci

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Sanitized logrus records from Forgejo Runner v13.3.0. A second fetch is
// the capacity-one boundary after reporting, not part of the next job.
const (
	fjTime    = `time="2026-12-20T14:29:08+08:00" `
	fjOnline  = fjTime + `level=info msg="[poller] launched"`
	fjFetch   = fjTime + `level=trace msg="[poller] fetching at most 1 tasks from client https://ci.example"`
	fjStart   = fjTime + `level=trace msg="[poller] successfully fetched 1 tasks from client https://ci.example"`
	fjID      = fjTime + `level=info msg="task 17 repo is team/fail-cancel https://ci.example https://ci.example"`
	fjJob     = ` dryrun=false job="Job failed / \"jobResult=failure\" cancel" jobID=fixed jobOutputs="map[message:task_id=99]" `
	fjSuccess = fjTime + `level=trace msg="🏁  Job succeeded"` + fjJob + `jobResult=success matrix="map[]" task_id=17`
	fjFailure = fjTime + `level=trace msg="🏁  Job failed"` + fjJob + `jobResult=failure matrix="map[]" task_id=17`
)

func forgejoFixture(t *testing.T) (*listener, *jobHistory) {
	t.Helper()
	in := sample("forgejo")
	h := new(jobHistory)
	p := &listener{provider: in.Source.Provider, status: "starting", forgejo: forgejoTask{base: in.Source.BaseURL}, emit: h.handler(in)}
	p.Write([]byte(fjOnline + "\r\n" + fjFetch + "\n"))
	if p.state() != "online" || len(h.list()) != 0 {
		t.Fatal("idle poll published a job")
	}
	return p, h
}

func TestForgejoTaskLifecycle(t *testing.T) {
	for _, tc := range []struct{ name, banner, want string }{
		{"success", fjSuccess, "succeeded"},
		{"failure", fjFailure, "failed"},
		{"cancelled", strings.Replace(fjFailure, "jobResult=failure matrix=", "jobResult=cancelled matrix=", 1), "cancelled"},
		{"server cancellation", fjTime + `level=info msg="UpdateTask returned task result RESULT_CANCELLED for a task that was in local state RESULT_UNSPECIFIED - beginning local task termination" task_id=17` + "\n" + fjFailure, "cancelled"},
		{"server failure overrides local success", fjSuccess + "\n" + fjTime + `level=info msg="UpdateTask returned task result RESULT_FAILURE for a task that was in local state RESULT_SUCCESS - beginning local task termination" task_id=17`, "failed"},
		{"server cancellation overrides local success", fjSuccess + "\n" + fjTime + `level=info msg="UpdateTask returned task result RESULT_CANCELLED for a task that was in local state RESULT_SUCCESS - beginning local task termination" task_id=17`, "cancelled"},
		{"unconfirmed success", fjSuccess + "\n" + fjTime + `level=error msg="unable to send final job logs and status: deadline exceeded"`, "completed"},
		{"other task failure", fjSuccess + "\n" + fjTime + `level=info msg="UpdateTask returned task result RESULT_FAILURE for a task that was in local state RESULT_SUCCESS - beginning local task termination" task_id=18`, "succeeded"},
		{"retry succeeded", fjSuccess + "\n" + fjTime + `level=warning msg="uploading final status failed, but will be retried: timeout" task_id=17`, "succeeded"},
		{"step text", fjSuccess + "\n" + fjTime + `level=trace msg="unable to send final job logs and status: deadline exceeded" raw_output=true task_id=17`, "succeeded"},
		{"skipped", fjTime + `level=trace msg="Skipping job 'x' due to 'false'" dryrun=false job=x jobID=x jobResult=skipped matrix="map[]" task_id=17`, "skipped"},
		{"unreported", "", "completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, h := forgejoFixture(t)
			cancels := 0
			p.cancel = func() { cancels++ }
			for _, b := range []byte(fjStart + "\r\n" + fjStart + "\n" + fjID + "\n") {
				p.Write([]byte{b})
			}
			jobs := h.list()
			if p.state() != "busy" || len(jobs) != 1 || jobs[0].Status != "running" || jobs[0].FinishedAt != "" {
				t.Fatal("expected one open job")
			}
			p.drain()
			p.Write([]byte(tc.banner + "\n" + tc.banner + "\n"))
			if p.state() != "busy" || cancels != 0 || h.list()[0].Status != "running" {
				t.Fatal("drained before final report")
			}
			p.Write([]byte(fjFetch + "\n" + fjFetch + "\n" + fjStart + "\n"))
			end := h.list()
			if p.state() != "online" || cancels != 1 || len(end) != 1 || end[0].ID != jobs[0].ID || end[0].Status != tc.want || end[0].FinishedAt == "" {
				t.Fatalf("finish state=%s cancels=%d history rows=%d, want %s", p.state(), cancels, len(end), tc.want)
			}
			data, _ := json.Marshal(end)
			for _, field := range []string{"jobResult", "task_id", "Job failed", "fail-cancel", "matrix", "map[message"} {
				if strings.Contains(string(data), field) {
					t.Fatal("runner output in history")
				}
			}
		})
	}
}

func TestForgejoOnlyAcceptsDaemonEvents(t *testing.T) {
	p, h := forgejoFixture(t)
	noise := []string{
		"received task 17", "Running job: x", "Task completed", "Job failed", "Job succeeded",
		"[fixed] 🏁  Job succeeded", fjTime + `level=info msg="received task 17"`,
		"unexpected " + fjStart, fjStart + " raw_output=true", fjFetch + " raw_output=true",
		strings.Replace(fjStart, "ci.example", "other.example", 1),
		strings.Replace(fjFetch, "ci.example", "other.example", 1),
		fjTime + `level=trace msg="🏁  Job failed" dryrun=false job="jobResult=failure" jobID=fixed matrix="map[]" raw_output=true stage=Main stepID="[0]" task_id=17`,
		strings.Replace(fjFailure, "task_id=17", "task_id=18", 1),
		strings.Replace(fjFailure, "dryrun=false", "dryrun=true", 1),
		fjFailure + " task_id=17", fjFailure + " raw_output=true",
		strings.Replace(fjFailure, "jobResult=failure matrix", "jobResult=success matrix", 1),
		strings.Replace(fjFailure, "jobID=fixed", "jobID=\"unterminated", 1),
		fjTime + `level=trace msg="jobResult=success task_id=17" raw_output=true task_id=17`,
		fjTime + `level=trace msg="🏁  Job failed" dryrun=false job="a jobID=fixed jobResult=failure matrix=bad task_id=17" task_id=17`,
	}
	batch := []byte(strings.Join(noise, "\n") + "\n")
	p.Write(batch)
	if len(h.list()) != 0 || p.state() != "online" {
		t.Fatal("unrelated line started task")
	}
	p.Write([]byte(fjStart + "\n" + fjID + "\n"))
	p.Write(batch)
	p.Write([]byte(strings.Repeat("z", 8193)))
	p.Write([]byte(fjFetch + "\n"))
	if p.state() != "busy" || p.forgejo.result != "" || len(p.pending) != 0 {
		t.Fatal("unrelated line affected task")
	}
	p.Write([]byte(fjSuccess + "\n" + fjFetch + "\n"))
	if jobs := h.list(); len(jobs) != 1 || jobs[0].Status != "succeeded" {
		t.Fatal("bad outcome")
	}
	p.Write([]byte(fjStart + "\n" + strings.Replace(fjID, "17", "18", 1) + "\n" + fjSuccess + "\n" + strings.Replace(fjFailure, "task_id=17", "task_id=18", 1) + "\n" + fjFetch + "\n"))
	jobs := h.list()
	if len(jobs) != 2 || jobs[0].Status != "failed" || jobs[1].Status != "succeeded" || jobs[0].ID == jobs[1].ID {
		t.Fatal("cross-task contamination")
	}
}

func TestForgejoRunnerConfiguration(t *testing.T) {
	for _, auth := range []string{"registration_token", "runner_secret"} {
		t.Run(auth, func(t *testing.T) {
			in := sample("forgejo")
			in.Source.AuthType = auth
			dir := t.TempDir()
			if auth == "runner_secret" {
				if err := saveJSON(dir, "runner.yaml", map[string]any{"server": map[string]string{"test": "preserve"}, "log": map[string]string{"job_level": "info"}}); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				v := daemon(in)
				if err := forgejoEvents(in, dir, &v); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(v.args, []string{"daemon", "--config", "runner.yaml"}) {
					t.Fatal("config argument")
				}
				data, err := os.ReadFile(filepath.Join(dir, "runner.yaml"))
				var cfg struct{ Log, Server map[string]string }
				if err != nil || json.Unmarshal(data, &cfg) != nil || cfg.Log["level"] != "trace" || strings.Contains(string(data), in.Source.Secret) {
					t.Fatal("event configuration")
				}
				if auth == "runner_secret" && (cfg.Server["test"] != "preserve" || cfg.Log["job_level"] != "info") {
					t.Fatal("existing connection changed")
				}
			}
		})
	}
}
