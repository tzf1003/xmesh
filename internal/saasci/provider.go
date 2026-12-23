package saasci

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/ci"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func apiBase(s saaswire.CISource) string {
	u, _ := url.Parse(s.BaseURL)
	base := strings.TrimRight(s.BaseURL, "/")
	switch s.Provider {
	case "github":
		return ci.APIBaseOf(strings.ToLower(u.Host))
	case "gitlab":
		return base + "/api/v4"
	}
	return base + "/api/v1"
}

// Keep status information for admission checks. Never propagate provider
// headers, response bodies or URLs into jobs and audit records.
type providerRejection struct {
	status  int
	limited bool
}

func (e *providerRejection) Error() string { return ErrNotAllowed.Error() }
func (e *providerRejection) Unwrap() error { return ErrNotAllowed }

// Only API credentials enter this client. The origin is pinned for the entire
// request, including self-hosted installations. No provider response is echoed.
func (f *fleet) api(ctx context.Context, s saaswire.CISource, method, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, apiBase(s)+path, strings.NewReader(form.Encode()))
	if err != nil {
		return ErrNotAllowed
	}
	switch s.AuthType {
	case "pat", "app_token":
		req.Header.Set("Authorization", "Bearer "+s.Secret)
	case "api_token":
		if s.Provider == "gitlab" {
			req.Header.Set("PRIVATE-TOKEN", s.Secret)
		} else {
			req.Header.Set("Authorization", "token "+s.Secret)
		}
	default:
		return ErrNotAllowed
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := f.providerRequest(s.Provider, req)
	if err != nil {
		return ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &providerRejection{
			status: resp.StatusCode,
			limited: resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden &&
				(resp.Header.Get("Retry-After") != "" || resp.Header.Get("X-RateLimit-Remaining") == "0"),
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out) != nil {
		return ErrUnavailable
	}
	return nil
}
func (f *fleet) ticket(ctx context.Context, in request) (string, error) {
	s := in.Source
	if s.AuthType == "registration_token" || s.AuthType == "runner_token" {
		return s.Secret, nil
	}
	var form url.Values
	var path string
	if s.Provider == "gitlab" {
		path = "/user/runners"
		form = url.Values{"runner_type": {in.Scope + "_type"}, "description": {in.Name}}
		if in.Scope != "instance" {
			form.Set(in.Scope+"_id", in.Target)
		}
		if len(in.Labels) > 0 {
			form.Set("tag_list", strings.Join(in.Labels, ","))
		}
	} else {
		switch in.Scope {
		case "repo":
			path = "/repos/" + in.Target
		case "org":
			path = "/orgs/" + in.Target
		case "enterprise":
			path = "/enterprises/" + in.Target
		case "instance":
			path = "/admin"
		default:
			return "", ErrNotAllowed
		}
		path += "/actions/runners/registration-token"
	}
	var data struct {
		Token string `json:"token"`
	}
	if err := f.api(ctx, s, "POST", path, form, &data); err != nil {
		return "", err
	}
	if data.Token == "" || len(data.Token) > 8192 || strings.IndexFunc(data.Token, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return "", ErrNotAllowed
	}
	return data.Token, nil
}

type target struct {
	Scope  string `json:"scope"`
	Target string `json:"target"`
}

func (f *fleet) targets(ctx context.Context, s saaswire.CISource) (any, string) {
	var rows []struct {
		ID          int64  `json:"id"`
		Name        string `json:"full_name"`
		Archived    bool   `json:"archived"`
		Disabled    bool   `json:"disabled"`
		Permissions struct {
			Admin bool `json:"admin"`
		} `json:"permissions"`
	}
	path := "/user/repos?per_page=100"
	scope := "repo"
	if s.Provider == "gitea" {
		path = "/user/repos?limit=100"
	}
	if s.Provider == "gitlab" {
		path = "/projects?membership=true&min_access_level=40&per_page=100"
		scope = "project"
	}
	if s.AuthType == "app_token" {
		var data struct {
			Repositories json.RawMessage `json:"repositories"`
		}
		if err := f.api(ctx, s, "GET", "/installation/repositories?per_page=100", nil, &data); err != nil {
			return nil, ciCode(err)
		}
		if json.Unmarshal(data.Repositories, &rows) != nil {
			return nil, "ci_failed"
		}
	} else if err := f.api(ctx, s, "GET", path, nil, &rows); err != nil {
		return nil, ciCode(err)
	}
	out := []target{}
	add := func(scope, name string) {
		if len(out) >= 200 || s.Scope != "" && s.Scope != scope || s.Target != "" && s.Target != name || s.Repo != "" && (scope != "repo" || s.Repo != name) {
			return
		}
		check := s
		check.Scope = scope
		check.Target = name
		check.Secret = ""
		if check.Valid() {
			out = append(out, target{scope, name})
		}
	}
	for _, row := range rows {
		if row.Disabled || row.Archived {
			continue
		}
		if scope == "project" {
			add(scope, strconv.FormatInt(row.ID, 10))
		} else if row.Permissions.Admin || s.AuthType == "app_token" {
			add(scope, row.Name)
		}
	}
	// Membership enumeration may need additional scopes. Preserve successful
	// repository lookups if a provider denies this optional request.
	if s.Repo == "" && (s.Scope == "" || s.Scope == "org" || s.Scope == "group") && s.AuthType != "app_token" {
		var groups []struct {
			ID           int64  `json:"id"`
			Role         string `json:"role"`
			Login        string `json:"username"`
			Name         string `json:"name"`
			Organization struct {
				Login string `json:"login"`
			} `json:"organization"`
		}
		path := map[string]string{"github": "/user/memberships/orgs?state=active&per_page=100", "gitlab": "/groups?min_access_level=50&per_page=100", "gitea": "/user/orgs?limit=100"}[s.Provider]
		if err := f.api(ctx, s, "GET", path, nil, &groups); err == nil {
			for _, g := range groups {
				switch s.Provider {
				case "github":
					if g.Role == "admin" {
						add("org", g.Organization.Login)
					}
				case "gitlab":
					add("group", strconv.FormatInt(g.ID, 10))
				case "gitea":
					name := g.Login
					if name == "" {
						name = g.Name
					}
					add("org", name)
				}
			}
		} else if s.Scope != "" {
			return nil, ciCode(err)
		}
	}
	return map[string]any{"targets": out}, ""
}

// Wait only for a disconnect we initiated. An online registration with no
// matching local process may still belong to a different machine.
func (f *fleet) waitOffline(ctx context.Context, in request, ext external, stopped bool) error {
	return waitForOffline(ctx, stopped, func(c context.Context) (runnerActivity, error) { return f.externalActivity(c, in, ext) })
}

// Never launch a replacement while GitHub still reports an active session.
// Retry read-only transient failures only, with capped polling backoff.
func waitForOffline(ctx context.Context, stopped bool, probe func(context.Context) (runnerActivity, error)) error {
	wait, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	delay, failures := time.Second, 0
	for {
		r, err := probe(wait)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if wait.Err() != nil {
			return errHandoffTimeout
		}
		switch {
		case err != nil:
			if !stopped || !errors.Is(err, ErrUnavailable) || failures >= 3 {
				return err
			}
			failures++
		case r.Busy:
			return ErrBusy
		case r.Status == "offline":
			return nil
		case !stopped || r.Status != "online":
			return errRunnerUnverified
		default:
			failures = 0
		}
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errHandoffTimeout
		case <-time.After(delay):
			delay = min(8*time.Second, delay*2)
		}
	}
}
