package saasci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/ci"
)

const (
	allowEnv = "XMESH_SAAS_CI_ALLOWED_REPOS"
	tokenEnv = "XMESH_SAAS_CI_GITHUB_TOKEN"
	host     = "github.com"
)

var (
	// ErrNotAllowed covers invalid targets, local policy and repository identity checks.
	ErrNotAllowed = errors.New("本机 CI 策略拒绝该仓库")
	// ErrUnavailable identifies missing local prerequisites for an allowed repository.
	ErrUnavailable = errors.New("本机 CI 不可用")

	repository = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,37}[A-Za-z0-9])?/[A-Za-z0-9_.-]{1,100}$`)
	errGitHub  = errors.New("无法核验 GitHub 仓库或签发运行器令牌，请检查网络和本机凭据权限")
)

func canonical(s string) (string, error) {
	owner, name, _ := strings.Cut(s, "/")
	if !repository.MatchString(s) || strings.Contains(owner, "--") || name == "." || name == ".." || strings.HasSuffix(strings.ToLower(name), ".git") {
		return "", fmt.Errorf("%w，仓库应为完整的 owner/repo", ErrNotAllowed)
	}
	return strings.ToLower(s), nil
}

func allowlist(raw string) (map[string]bool, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%w，请在设备上配置 %s", ErrNotAllowed, allowEnv)
	}
	allowed := make(map[string]bool)
	for item := range strings.SplitSeq(raw, ",") {
		repo, err := canonical(strings.TrimSpace(item))
		if err != nil {
			return nil, fmt.Errorf("%w，%s 应为逗号分隔的完整仓库名", ErrNotAllowed, allowEnv)
		}
		allowed[repo] = true
	}
	return allowed, nil
}

// Keep credentials on the fixed GitHub API origin. Release downloads use a
// separate, anonymous client because GitHub redirects them to its asset CDN.
type github struct {
	ctx    context.Context
	source ci.GitHubSource
	api    ci.API
	pat    string
}

func newGitHub(ctx context.Context, transport http.RoundTripper, pat string) *github {
	client := &http.Client{
		Transport: transport, Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	source := ci.GitHubSource{Client: &http.Client{Transport: transport, Timeout: 30 * time.Minute}}
	return &github{ctx: ctx, source: source, api: ci.API{Client: client}, pat: pat}
}

// internal/ci cancels its own context after the workers exit. Tie package
// requests to the Agent's lifetime so shutdown can interrupt a stalled install.
func (g *github) Latest(_ context.Context, platform string) (ci.Release, error) {
	return g.source.Latest(g.ctx, platform)
}

func (g *github) Fetch(_ context.Context, r ci.Release, w io.Writer) error {
	return g.source.Fetch(g.ctx, r, w)
}

// A name can be reassigned after a transfer. Pin the numerical repository ID
// on first bind and check it again before resuming an existing registration.
func (g *github) registration(ctx context.Context, repo string, expected int64) (int64, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ci.APIBaseOf(host)+"/repos/"+repo, nil)
	if err != nil {
		return 0, "", errGitHub
	}
	req.Header.Set("Authorization", "Bearer "+g.pat)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := g.api.Client.Do(req)
	if err != nil {
		return 0, "", errGitHub
	}
	defer resp.Body.Close()
	var meta struct {
		ID       int64  `json:"id"`
		Name     string `json:"full_name"`
		Private  bool   `json:"private"`
		Archived bool   `json:"archived"`
		Disabled bool   `json:"disabled"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&meta) != nil || meta.ID <= 0 {
		return 0, "", errGitHub
	}
	name, err := canonical(meta.Name)
	if err != nil || name != repo || expected != 0 && expected != meta.ID || !meta.Private || meta.Archived || meta.Disabled {
		return 0, "", fmt.Errorf("%w，请核对仓库身份和私有状态", ErrNotAllowed)
	}
	token, err := g.api.RegistrationToken(ctx, host, g.pat, repo)
	if err != nil {
		return 0, "", errGitHub
	}
	return meta.ID, token, nil
}

// The job and setup processes share this small runtime environment. internal/ci
// adds the temporary runner token only to the setup or removal process.
func runnerEnv() []string {
	env := make([]string, 0, 20)
	for _, key := range [...]string{
		"PATH", "HOME", "USER", "LANG", "LC_ALL", "TMPDIR", "TEMP", "TMP",
		"USERPROFILE", "SystemRoot", "WINDIR", "SYSTEMDRIVE", "COMSPEC", "PATHEXT",
		"APPDATA", "LOCALAPPDATA", "ProgramFiles", "PSModulePath",
	} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
