package hosted

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// A runner reports that it took a job, not which workflow the job belongs to.
// For repository runners on github.com the platform asks GitHub, with the
// source credential the owner already stored for that runner. Reads only. A
// credential without access to Actions simply leaves the names empty.
const (
	lookupBatch    = 8
	lookupAttempts = 3
	lookupWindow   = 24 * time.Hour
	lookupSkew     = 2 * time.Minute
	// Another run this close in start time could be the one that ran here.
	lookupDoubt = 15 * time.Second
)

type pendingRun struct {
	device, id, runner, source, repo string
	started                          time.Time
}

type githubRun struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Number  int64     `json:"run_number"`
	Branch  string    `json:"head_branch"`
	Event   string    `json:"event"`
	Status  string    `json:"status"`
	Created time.Time `json:"created_at"`
	Updated time.Time `json:"updated_at"`
}

// lookupRuns names recent jobs in the background. One pass per account at a time.
func (c *controlStore) lookupRuns(t *tenant) {
	if !t.looking.CompareAndSwap(false, true) {
		return
	}
	pending, err := c.unnamedRuns(t.id)
	if err != nil || len(pending) == 0 {
		t.looking.Store(false)
		return
	}
	c.wg.Go(func() {
		defer t.looking.Store(false)
		ctx, cancel := context.WithTimeout(t.ctx, 45*time.Second)
		defer cancel()
		c.nameRuns(ctx, t.id, pending)
	})
}

func (c *controlStore) unnamedRuns(tenant string) ([]pendingRun, error) {
	rows, err := c.db.Query(`SELECT device,id,runner_name,source,target,started FROM ci_runs
		WHERE tenant=? AND started>=? AND provider='github' AND workflow='' AND source!='' AND runner_name!='' AND looked<?
		ORDER BY started DESC LIMIT ?`, tenant, time.Now().Add(-lookupWindow).UnixMilli(), lookupAttempts, lookupBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pendingRun
	for rows.Next() {
		var p pendingRun
		var started int64
		if err = rows.Scan(&p.device, &p.id, &p.runner, &p.source, &p.repo, &started); err != nil {
			return nil, err
		}
		p.started = time.UnixMilli(started)
		out = append(out, p)
	}
	return out, rows.Err()
}

// sourceToken returns the stored credential of a github.com source.
func (c *controlStore) sourceToken(tenant, id string) string {
	var rev uint64
	var blob []byte
	if c.db.QueryRow(`SELECT rev,data FROM catalog WHERE tenant=? AND kind='ci' AND id=? ORDER BY rev DESC LIMIT 1`, tenant, id).Scan(&rev, &blob) != nil {
		return ""
	}
	data, err := c.openItem(tenant, "ci", id, rev, blob)
	if err != nil || !usableSource(data) || data["provider"] != saaswire.CIProviderGitHub ||
		data["auth_type"] != "pat" && data["auth_type"] != "app_token" {
		return ""
	}
	base, _ := data["base_url"].(string)
	if strings.TrimRight(base, "/") != "https://github.com" {
		return ""
	}
	secret, _ := data["secret"].(string)
	return secret
}

func (c *controlStore) githubGet(ctx context.Context, token, path string, out any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.githubAPI+path, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "xmesh")
	resp, err := c.githubClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out) == nil
}

func repoPath(repo string) (string, bool) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") || owner == "." || owner == ".." || name == "." || name == ".." {
		return "", false
	}
	return url.PathEscape(owner) + "/" + url.PathEscape(name), true
}

func (c *controlStore) nameRuns(ctx context.Context, tenant string, pending []pendingRun) {
	type jobsOf struct {
		read bool
		Jobs []struct {
			Runner  string    `json:"runner_name"`
			Started time.Time `json:"started_at"`
		} `json:"jobs"`
	}
	lists := map[string][]githubRun{}
	jobs := map[int64]jobsOf{}
	tokens := map[string]string{}
	calls := 0
	for _, p := range pending {
		if _, err := c.db.Exec(`UPDATE ci_runs SET looked=looked+1 WHERE tenant=? AND device=? AND id=?`, tenant, p.device, p.id); err != nil {
			return
		}
		token, known := tokens[p.source]
		if !known {
			token = c.sourceToken(tenant, p.source)
			tokens[p.source] = token
		}
		repo, ok := repoPath(p.repo)
		if token == "" || !ok {
			continue
		}
		key := p.source + "\x00" + repo
		runs, listed := lists[key]
		if !listed {
			var body struct {
				Runs []githubRun `json:"workflow_runs"`
			}
			if c.githubGet(ctx, token, "/repos/"+repo+"/actions/runs?per_page=30", &body) {
				runs = body.Runs
			}
			lists[key] = runs
		}
		var best githubRun
		closest, second, complete := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64), true
		for _, run := range runs {
			// The job must have started while its workflow run was alive. Only a
			// finished run has a final updated_at: queued and dependent jobs start
			// long after the last change GitHub noted.
			if p.started.Before(run.Created.Add(-lookupSkew)) || run.Status == "completed" && p.started.After(run.Updated.Add(lookupSkew)) {
				continue
			}
			list, fetched := jobs[run.ID]
			if !fetched {
				if calls == lookupBatch*2 {
					return
				}
				calls++
				list.read = c.githubGet(ctx, token, "/repos/"+repo+"/actions/runs/"+strconv.FormatInt(run.ID, 10)+"/jobs?per_page=100", &list)
				jobs[run.ID] = list
			}
			complete = complete && list.read
			off := time.Duration(math.MaxInt64)
			for _, job := range list.Jobs {
				if job.Runner == p.runner {
					off = min(off, job.Started.Sub(p.started).Abs())
				}
			}
			switch {
			case off < closest:
				best, closest, second = run, off, closest
			case off < second:
				second = off
			}
		}
		// A doubtful match stays unnamed: a wrong name would never be corrected.
		if !complete || closest > lookupSkew || (second <= lookupSkew && second-closest < lookupDoubt) {
			continue
		}
		if _, err := c.db.Exec(`UPDATE ci_runs SET workflow=?,number=?,branch=?,event=? WHERE tenant=? AND device=? AND id=?`,
			printable(best.Name, 120), best.Number, printable(best.Branch, 160), printable(best.Event, 40), tenant, p.device, p.id); err != nil {
			return
		}
	}
}
