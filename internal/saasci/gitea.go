package saasci

import (
	"strconv"
	"strings"
	"time"
)

// Consume the full structured record. Job names and other fields can contain
// fragments of log messages and must never reach the generic substring parser.
// A managed runner has capacity one. Its task number is the only correlation
// state retained between the daemon message and the post-task hook.
func (p *listener) giteaLine(line string) bool {
	line = strings.TrimSuffix(line, "\r")
	if strings.HasPrefix(line, "time=") {
		stamp, rest, ok := forgejoField(line, "time")
		if _, err := time.Parse(time.RFC3339Nano, stamp); !ok || err != nil {
			return true
		}
		line = rest
	}
	level, rest, ok := forgejoField(line, "level")
	if !ok {
		return true
	}
	msg, fields, ok := forgejoField(rest, "msg")
	if !ok {
		return true
	}
	if level != "info" {
		// A hook that cannot run (e.g. a noexec mount) is reported after
		// cleanup. Release the slot without guessing the job's outcome.
		if (level == "warning" || level == "warn") && fields == "" && p.status == "busy" &&
			p.giteaTaskID != "" && giteaHookFailed(msg, p.giteaTaskID) {
			p.finishJob("completed")
		}
		return true
	}
	switch {
	case strings.HasPrefix(msg, "runner: ") && strings.HasSuffix(msg, ", declare successfully") && fields == "":
		if p.status == "starting" {
			p.status = "online"
		}
	case msg == "task started":
		id := giteaTask(fields)
		if id == "" || id == p.giteaTaskID {
			return true
		}
		if p.status == "busy" {
			// A new start on the same slot proves the previous task ended even
			// when a failed hook could not report its result.
			p.emit("completed")
		}
		p.giteaTaskID = strings.Clone(id)
		p.status = "busy"
		p.emit("busy")
	case strings.HasPrefix(msg, giteaResultPrefix) && fields == "" && p.status == "busy":
		id, result, ok := strings.Cut(strings.TrimPrefix(msg, giteaResultPrefix), " ")
		if !ok || id == "" || id != p.giteaTaskID {
			return true
		}
		var status string
		switch result {
		case "success":
			status = "succeeded"
		case "failure", "timeout":
			status = "failed"
		case "cancelled":
			status = "cancelled"
		case "skipped", "unknown":
			status = "completed"
		default:
			return true
		}
		p.finishJob(status)
	}
	return true
}

const giteaResultPrefix = "post-task script stdout: xmesh-result "

func giteaHookFailed(msg, id string) bool {
	for _, script := range []string{"./gitea-result.sh", "./gitea-result.cmd"} {
		prefix := `post-task script \"` + script + `\" for task ` + id
		if strings.HasPrefix(msg, prefix+": ") || strings.HasPrefix(msg, prefix+" exited with code ") {
			return true
		}
	}
	return false
}

func giteaTask(fields string) string {
	var id string
	for fields != "" {
		key, _, ok := strings.Cut(fields, "=")
		if !ok || key == "" || key == "raw_output" || key == "msg" || strings.ContainsAny(key, " \t\"\r\n") {
			return ""
		}
		value, rest, ok := forgejoField(fields, key)
		if !ok {
			return ""
		}
		if key == "task_id" {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n <= 0 || strconv.FormatInt(n, 10) != value || id != "" {
				return ""
			}
			id = value
		}
		fields = rest
	}
	return id
}
