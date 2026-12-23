package saaswire

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	CIProviderGitHub  = "github"
	CIProviderGitLab  = "gitlab"
	CIProviderGitea   = "gitea"
	CIProviderForgejo = "forgejo"
	CIModeIsolated    = "isolated"
	CIModeHost        = "host"
)

// CISource is forwarded by the owner control plane. Secret is write-only.
type CISource struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Revision  uint64 `json:"revision"`
	Provider  string `json:"provider"`
	BaseURL   string `json:"base_url"`
	AuthType  string `json:"auth_type"`
	Secret    string `json:"secret,omitempty"`
	Disabled  bool   `json:"disabled,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	UUID      string `json:"uuid,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Scope     string `json:"scope,omitempty"`
	Target    string `json:"target,omitempty"`
}

// ID identifies one deployment task, or the original discovered instance.
type CIRequest struct {
	Source               CISource `json:"source,omitzero"`
	ID                   string   `json:"id,omitempty"`
	Name                 string   `json:"name,omitempty"`
	Scope                string   `json:"scope,omitempty"`
	Target               string   `json:"target,omitempty"`
	Mode                 string   `json:"mode,omitempty"`
	Labels               []string `json:"labels,omitempty"`
	Concurrency          int      `json:"concurrency,omitempty"`
	Autostart            *bool    `json:"autostart,omitempty"`
	KeepAwake            bool     `json:"keep_awake,omitempty"`
	PreserveRegistration *bool    `json:"preserve_registration,omitempty"`
}

// CIBinding contains only public metadata. Source.Secret must always be empty.
type CIBinding struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	SourceID string `json:"source_id,omitempty"`
	Revision uint64 `json:"revision"`
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
	Repo     string `json:"repo,omitempty"`
	Scope    string `json:"scope"`
	Target   string `json:"target"`
	Mode     string `json:"mode"`
	Status   string `json:"status"`
	Managed  bool   `json:"managed"`
	Adopted  bool   `json:"adopted,omitempty"`
	// Inventory hint only. The device must repeat local and provider checks under its lease.
	TakeoverState string   `json:"takeover_state,omitempty"`
	Labels        []string `json:"labels,omitempty"`
	Concurrency   int      `json:"concurrency"`
	Autostart     bool     `json:"autostart"`
	KeepAwake     bool     `json:"keep_awake"`
	Account       string   `json:"account,omitempty"`
	Source        CISource `json:"source"`
}

type CIJob struct {
	ID         string `json:"id"`
	RunnerID   string `json:"runner_id"`
	SourceID   string `json:"source_id"`
	SourceName string `json:"source_name,omitempty"`
	RunnerName string `json:"runner_name,omitempty"`
	Provider   string `json:"provider"`
	Target     string `json:"target"`
	Status     string `json:"status"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	LogURL     string `json:"log_url,omitempty"`
}
type CIResult struct {
	Runners  []CIBinding `json:"runners"`
	External []CIBinding `json:"external"`
	Jobs     []CIJob     `json:"jobs"`
}

var (
	ciUUID   = regexp.MustCompile(`(?i)^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$`)
	ciID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	ciWord   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	ciRepo   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9_.-]{1,100}$`)
	ciNumber = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
)

func validCITarget(provider, scope, target string) bool {
	switch scope {
	case "repo":
		_, name, _ := strings.Cut(target, "/")
		return provider != "gitlab" && ciRepo.MatchString(target) && name != "." && name != ".." && !strings.HasSuffix(strings.ToLower(name), ".git")
	case "org":
		return provider != "gitlab" && ciWord.MatchString(target)
	case "enterprise":
		return provider == "github" && ciWord.MatchString(target)
	case "user":
		return provider == "forgejo" && ciWord.MatchString(target)
	case "instance":
		return provider != "github" && target == ""
	case "project", "group":
		return provider == "gitlab" && ciNumber.MatchString(target)
	}
	return false
}

// Valid also accepts redacted catalog entries. Deployment requires a credential.
func (s CISource) Valid() bool {
	if !ciID.MatchString(s.ID) || !PiTitleValid(s.Name) || len(s.Name) > 128 || s.Revision == 0 || s.Revision >= 1<<53 || len(s.BaseURL) > 512 || !strings.HasPrefix(s.BaseURL, "https://") || !PiBaseURL(s.BaseURL) || len(s.Secret) > 8192 || strings.IndexFunc(s.Secret, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return false
	}
	if s.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, s.ExpiresAt); err != nil {
			return false
		}
	}
	u, _ := url.Parse(s.BaseURL)
	if s.Provider == "github" && strings.Trim(u.Path, "/") != "" {
		return false
	}
	if s.Repo != "" && (!validCITarget(s.Provider, "repo", s.Repo) || s.Target != "" && s.Target != s.Repo || s.Scope != "" && s.Scope != "repo") {
		return false
	}
	if (s.Scope != "" || s.Target != "") && !validCITarget(s.Provider, s.Scope, s.Target) && !(s.Scope == "repo" && s.Repo != "" && s.Target == "") {
		return false
	}
	if s.AuthType == "runner_secret" {
		return s.Provider == "forgejo" && ciUUID.MatchString(s.UUID)
	}
	if s.UUID != "" {
		return false
	}
	switch s.Provider {
	case "github":
		return s.AuthType == "pat" || s.AuthType == "app_token" || s.AuthType == "registration_token"
	case "gitlab":
		return s.AuthType == "api_token" || s.AuthType == "runner_token"
	case "gitea":
		return s.AuthType == "api_token" || s.AuthType == "registration_token"
	case "forgejo":
		return s.AuthType == "registration_token"
	}
	return false
}

func normalizeInstall(in *CIRequest) bool {
	s := in.Source
	if !ciID.MatchString(in.ID) || !s.Valid() || s.Secret == "" || !ciWord.MatchString(in.Name) || len(in.Labels) > 32 || in.PreserveRegistration != nil {
		return false
	}
	if in.Mode == "" {
		in.Mode = "isolated"
	}
	if in.Mode != "isolated" && in.Mode != "host" {
		return false
	}
	if in.Concurrency == 0 {
		in.Concurrency = 1
	}
	if in.Concurrency < 1 || in.Concurrency > 8 || (in.Concurrency > 1 && (s.AuthType == "registration_token" || s.AuthType == "runner_secret")) {
		return false
	}
	if len(in.Labels) == 0 {
		in.Labels = nil
	}
	seen := map[string]bool{}
	for _, label := range in.Labels {
		if !ciWord.MatchString(label) || seen[label] {
			return false
		}
		seen[label] = true
	}
	if in.Scope == "" {
		in.Scope = s.Scope
	}
	if in.Target == "" {
		in.Target = s.Target
	}
	if s.Repo != "" {
		if in.Target == "" {
			in.Target = s.Repo
		}
		if in.Scope == "" {
			in.Scope = "repo"
		}
		if in.Scope != "repo" || in.Target != s.Repo {
			return false
		}
	}
	if s.Scope != "" && (in.Scope != s.Scope || s.Target != "" && in.Target != s.Target) {
		return false
	}
	return validCITarget(s.Provider, in.Scope, in.Target)
}

// ParseCI accepts structured arguments only. Each action has its own field set.
func ParseCI(cmd Command) any {
	if len(cmd.Input) > MaxMessage {
		return nil
	}
	switch cmd.Action {
	case "ci.list", "ci.status", "ci.discover", "ci.jobs":
		var empty struct{}
		if Decode(cmd.Input, &empty) {
			return CIRequest{}
		}
	case "ci.test", "ci.targets":
		var p struct {
			Source CISource `json:"source"`
		}
		if Decode(cmd.Input, &p) && p.Source.Valid() && p.Source.Secret != "" {
			return CIRequest{Source: p.Source}
		}
	case "ci.takeover_check":
		var p struct {
			ID     string   `json:"id"`
			Source CISource `json:"source"`
		}
		if Decode(cmd.Input, &p) && ciID.MatchString(p.ID) && takeoverSource(p.Source) {
			return CIRequest{ID: p.ID, Source: p.Source, Mode: "host"}
		}
	case "ci.takeover":
		var p struct {
			ID       string   `json:"id"`
			Source   CISource `json:"source"`
			Mode     string   `json:"mode"`
			Preserve *bool    `json:"preserve_registration"`
		}
		if Decode(cmd.Input, &p) && ciID.MatchString(p.ID) && p.Mode == "host" && takeoverSource(p.Source) && (p.Preserve == nil || *p.Preserve) {
			return CIRequest{ID: p.ID, Source: p.Source, Mode: p.Mode, PreserveRegistration: p.Preserve}
		}
	case "ci.install", "ci.bind", "ci.validate":
		var in CIRequest
		if Decode(cmd.Input, &in) && normalizeInstall(&in) {
			return in
		}
	case "ci.pause", "ci.resume", "ci.restart", "ci.drain", "ci.repair", "ci.upgrade", "ci.remove", "ci.unbind":
		var p struct {
			ID string `json:"id"`
		}
		if Decode(cmd.Input, &p) && ciID.MatchString(p.ID) {
			return CIRequest{ID: p.ID}
		}
	}
	return nil
}

func takeoverSource(s CISource) bool {
	return s.Valid() && s.Provider == "github" && (s.AuthType == "pat" || s.AuthType == "app_token") && s.Secret != ""
}

// Older v2 servers reconcile unknown error codes as possibly committed
// mutations. Keep a recognized failure on the wire and carry only a
// whitelisted diagnostic in the existing result field.
func takeoverFallback(code string) string {
	switch code {
	case "ci_source_mismatch", "ci_source_unauthorized", "ci_source_forbidden":
		return "ci_not_allowed"
	case "ci_registration_missing", "ci_runner_mismatch":
		return "ci_runner_unverified"
	case "ci_provider_limited":
		return "ci_unavailable"
	}
	return ""
}

type takeoverDiagnostic struct {
	Reason string `json:"takeover_error"`
}

func (r Reply) WithTakeoverDiagnostic() Reply {
	if fallback := takeoverFallback(r.Error); fallback != "" {
		r.Result, _ = json.Marshal(takeoverDiagnostic{Reason: r.Error})
		r.Error = fallback
	}
	return r
}

func (r Reply) TakeoverError() string {
	var d takeoverDiagnostic
	if r.Error != "" && Decode(r.Result, &d) && takeoverFallback(d.Reason) == r.Error {
		return d.Reason
	}
	return ErrorCode(r.Error)
}
