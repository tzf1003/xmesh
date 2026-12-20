package saasci

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Forgejo Runner 13 publishes poller boundaries and reporter fields only at
// trace level. Leave the workflow's own log level and credentials unchanged.
func forgejoEvents(in request, dir string, run *invocation) error {
	const name = "runner.yaml"
	cfg := make(map[string]any)
	if in.Source.AuthType == "runner_secret" {
		// configure writes JSON (a YAML subset) in our private slot.
		path := filepath.Join(dir, name)
		if !regular(path, 1<<20) {
			return errState
		}
		b, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(b, &cfg) != nil || cfg == nil {
			return errState
		}
	} else {
		// The native daemon loads its registration from .runner.
		run.args = append(run.args, "--config", name)
	}
	log, _ := cfg["log"].(map[string]any)
	if log == nil {
		log = make(map[string]any)
		cfg["log"] = log
	}
	if log["level"] == "trace" {
		return nil
	}
	log["level"] = "trace"
	return saveJSON(dir, name, cfg)
}

type forgejoTask struct {
	base   string
	id     int64
	result string
}

// Read one logrus text field. Quoted names, outputs and messages can contain
// spaces, escaped quotes and text identical to the following field names.
func forgejoField(line string, key string) (string, string, bool) {
	line, ok := strings.CutPrefix(line, key+"=")
	if !ok || line == "" {
		return "", "", false
	}
	if line[0] != '"' {
		value, rest, _ := strings.Cut(line, " ")
		return value, rest, value != "" && !strings.ContainsAny(value, "\"\\\r\n")
	}
	quoted, err := strconv.QuotedPrefix(line)
	if err != nil {
		return "", "", false
	}
	rest := line[len(quoted):]
	if rest != "" && rest[0] != ' ' {
		return "", "", false
	}
	return quoted[1 : len(quoted)-1], strings.TrimPrefix(rest, " "), true
}

func (p *listener) forgejoLine(line string) {
	stamp, line, ok := forgejoField(strings.TrimSuffix(line, "\r"), "time")
	if !ok {
		return
	}
	if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
		return
	}
	level, line, ok := forgejoField(line, "level")
	if !ok {
		return
	}
	msg, fields, ok := forgejoField(line, "msg")
	if !ok {
		return
	}

	f := &p.forgejo
	if level == "info" && fields == "" && msg == "[poller] launched" && p.status == "starting" {
		p.status = "online"
		return
	}
	// A managed slot has one connection and capacity one. Fetch is attempted
	// again only after Runner.Run returns, including the final UpdateTask RPC.
	if level == "trace" && fields == "" && f.base != "" {
		switch strings.TrimSuffix(msg, "/") {
		case "[poller] successfully fetched 1 tasks from client " + f.base:
			if p.status == "online" && !p.draining {
				p.status = "busy"
				p.emit("busy")
			}
		case "[poller] fetching at most 1 tasks from client " + f.base:
			if p.status == "busy" {
				outcome := f.result
				if outcome == "" {
					outcome = "completed"
				}
				f.id, f.result = 0, ""
				p.finishJob(outcome)
			}
		}
		return
	}
	if p.status != "busy" {
		return
	}
	if level == "info" && fields == "" && f.id == 0 {
		task, ok := strings.CutPrefix(msg, "task ")
		id, repo, found := strings.Cut(task, " repo is ")
		if ok && found && strings.HasSuffix(strings.TrimSuffix(repo, "/"), " "+f.base) {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
				f.id = n
			}
		}
		return
	}
	if f.id == 0 {
		return
	}
	// A final UpdateTask response can supersede the local job banner.
	if level == "info" && fields == "task_id="+strconv.FormatInt(f.id, 10) {
		if !strings.HasSuffix(msg, " - beginning local task termination") {
			return
		}
		switch {
		case strings.HasPrefix(msg, "UpdateTask returned task result RESULT_CANCELLED for a task that was in local state "):
			f.result = "cancelled"
		case strings.HasPrefix(msg, "UpdateTask returned task result RESULT_FAILURE for a task that was in local state "):
			f.result = "failed"
		}
		return
	}
	// Runner.Run reports this only after the final upload exhausts its retries.
	if level == "error" && fields == "" && f.result == "succeeded" && strings.HasPrefix(msg, "unable to send final job logs and status: ") {
		f.result = "completed"
		return
	}
	if level != "trace" || f.result != "" {
		return
	}
	if msg != "🏁  Job succeeded" && msg != "🏁  Job failed" && !strings.HasPrefix(msg, "Skipping job '") {
		return
	}
	dry, fields, ok := forgejoField(fields, "dryrun")
	if !ok || dry != "false" {
		return
	}
	for _, name := range []string{"job", "jobID"} {
		_, fields, ok = forgejoField(fields, name)
		if !ok {
			return
		}
	}
	if strings.HasPrefix(fields, "jobOutputs=") {
		_, fields, ok = forgejoField(fields, "jobOutputs")
		if !ok {
			return
		}
	}
	result, fields, ok := forgejoField(fields, "jobResult")
	if !ok {
		return
	}
	_, fields, ok = forgejoField(fields, "matrix")
	if !ok || fields != "task_id="+strconv.FormatInt(f.id, 10) {
		return
	}
	switch {
	case result == "success" && msg == "🏁  Job succeeded":
		f.result = "succeeded"
	case result == "failure" && msg == "🏁  Job failed":
		f.result = "failed"
	case result == "cancelled" && msg == "🏁  Job failed":
		f.result = "cancelled"
	case result == "skipped" && strings.HasPrefix(msg, "Skipping job '"):
		f.result = "skipped"
	}
}
