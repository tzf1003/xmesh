package saasci

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/ci"
)

// Images are selected locally, by immutable digest. Only a per-slot directory
// crosses the container boundary. No host fallback is attempted.
var imageDigest = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9./:_-]*@)?sha256:[a-f0-9]{64}$`)

func image(in request) string {
	return os.Getenv("XMESH_SAAS_CI_" + strings.ToUpper(in.Source.Provider) + "_IMAGE")
}
func containerUser() string {
	if os.Getuid() <= 0 {
		return "1000:1000"
	}
	return fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
}
func program(in request, dir string) string {
	switch in.Source.Provider {
	case "github":
		if in.Mode == "isolated" {
			return "/work/bin/Runner.Listener"
		}
		name := "Runner.Listener"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		return filepath.Join(dir, "bin", name)
	case "gitlab":
		return "gitlab-runner"
	case "gitea":
		if in.Mode == "host" {
			if _, err := exec.LookPath("gitea-runner"); err == nil {
				return "gitea-runner"
			}
		}
		return "act_runner"
	case "forgejo":
		return "forgejo-runner"
	}
	return ""
}
func preflight(in request) error {
	if in.Source.Provider == "gitea" {
		if _, err := giteaCA(); err != nil {
			return err
		}
	}
	bin := program(in, "")
	if in.Mode == "isolated" {
		if !imageDigest.MatchString(image(in)) {
			return ErrUnavailable
		}
		bin = "docker"
	} else if in.Source.Provider == "github" {
		if _, ok := ci.Platform(); !ok {
			return ErrUnavailable
		}
		return nil
	}
	if _, err := exec.LookPath(bin); err != nil {
		return ErrUnavailable
	}
	return nil
}

type invocation struct {
	args  []string
	env   []string
	input string
}

func runnerLabels(in request) []string {
	labels := in.Labels
	if len(labels) == 0 {
		labels = []string{"xmesh"}
	}
	return labels
}
func registration(in request, token, work string) invocation {
	base := strings.TrimRight(in.Source.BaseURL, "/")
	labels := runnerLabels(in)
	switch in.Source.Provider {
	case "github":
		if in.Scope == "enterprise" {
			base += "/enterprises"
		}
		return invocation{args: []string{"configure", "--unattended", "--url", base + "/" + in.Target, "--name", in.Name, "--work", work, "--labels", strings.Join(labels, ",")}, env: []string{"ACTIONS_RUNNER_INPUT_TOKEN=" + token}}
	case "gitlab":
		return invocation{args: []string{"register", "--non-interactive", "--config", "config.toml", "--executor", "shell", "--url", base, "--name", in.Name}, env: []string{"CI_SERVER_TOKEN=" + token}}
	default:
		var list []string
		for _, label := range labels {
			list = append(list, label+":host")
		}
		tags := strings.Join(list, ",")
		if in.Source.Provider == "gitea" {
			return invocation{args: []string{"register", "--config", giteaConfigName, "--no-interactive", "--instance", base, "--name", in.Name, "--labels", tags}, env: []string{"GITEA_RUNNER_REGISTRATION_TOKEN=" + token}}
		}
		return invocation{args: []string{"register"}, input: strings.Join([]string{base, token, in.Name, tags, ""}, "\n")}
	}
}
func daemon(in request) invocation {
	switch in.Source.Provider {
	case "gitea":
		return invocation{args: []string{"daemon", "--config", giteaConfigName}}
	case "github":
		return invocation{args: []string{"run"}}
	case "forgejo":
		if in.Source.AuthType == "runner_secret" {
			return invocation{args: []string{"daemon", "--config", "runner.yaml"}}
		}
	case "gitlab":
		return invocation{args: []string{"run", "--config", "config.toml"}}
	}
	return invocation{args: []string{"daemon"}}
}

func command(ctx context.Context, in request, dir string, v invocation) (*exec.Cmd, func(), error) {
	if in.Source.Provider == "gitea" {
		if err := giteaConfig(in, dir); err != nil {
			return nil, nil, err
		}
	}
	bin := program(in, dir)
	args := v.args
	cleanup := func() {}
	if in.Mode == "isolated" {
		img := image(in)
		if !imageDigest.MatchString(img) || strings.ContainsAny(dir, ",\r\n\"") {
			return nil, nil, ErrUnavailable
		}
		// One name per slot: Docker refuses a second container while an earlier
		// one which could not be removed still shares the directory.
		sum := sha256.Sum256([]byte(dir))
		name := fmt.Sprintf("xmesh-ci-%x", sum[:16])
		flags := []string{"run", "--rm", "--pull=never", "--name", name, "--init", "--user", containerUser(), "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=1024", "--mount", "type=bind,source=" + dir + ",target=/work", "--workdir", "/work", "--env", "HOME=/work", "--entrypoint", bin}
		if v.input != "" {
			flags = append(flags, "--interactive")
		}
		for _, pair := range v.env {
			k, _, _ := strings.Cut(pair, "=")
			flags = append(flags, "--env", k)
		}
		args = append(append(flags, img), args...)
		bin = "docker"
		cleanup = func() {
			c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			rm := exec.CommandContext(c, "docker", "rm", "-f", name)
			rm.Env = runnerEnv()
			_ = rm.Run()
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(runnerEnv(), v.env...)
	cmd.WaitDelay = 2 * time.Second
	if in.Source.Provider == "github" && in.Mode == "host" && len(v.args) == 1 && v.args[0] == "run" && runtime.GOOS != "windows" {
		// A normal Ctrl+C lets the GitHub listener remove its session.
		// Do not change registration, container or Windows commands.
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 15 * time.Second
	}
	if in.Source.Provider == "gitea" && len(v.args) != 0 && v.args[0] == "daemon" && runtime.GOOS != "windows" {
		// The final acknowledgement follows the post-task hook. Allow a
		// drained runner to finish it before falling back to a hard stop.
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 12 * time.Second
	}
	if v.input != "" {
		cmd.Stdin = strings.NewReader(v.input)
	}
	return cmd, cleanup, nil
}
func (f *fleet) configure(ctx context.Context, in request, dir string, refresh bool) error {
	if !realDir(dir) {
		return errState
	}
	if err := preflight(in); err != nil {
		return err
	}
	if in.Source.Provider == "github" {
		platform, _ := ci.Platform()
		if in.Mode == "isolated" {
			platform = "linux-x64"
			if runtime.GOARCH == "arm64" {
				platform = "linux-arm64"
			}
		}
		cache := ci.Cache{Dir: filepath.Join(f.dir, "cache"), Platform: platform, Source: ci.GitHubSource{Client: &http.Client{Transport: f.client.Transport}}}
		pkg, err := cache.Ensure(ctx, refresh)
		if err != nil {
			return ErrUnavailable
		}
		if err := ci.Extract(pkg.Path, dir); err != nil {
			return errState
		}
	}
	if refresh {
		return nil
	}
	if in.Source.AuthType == "runner_secret" {
		labels := append([]string{}, runnerLabels(in)...)
		for n := range labels {
			labels[n] += ":host"
		}
		// JSON is a YAML subset. Quote even numeric-looking tokens and UUIDs.
		conn := map[string]string{"url": in.Source.BaseURL, "uuid": in.Source.UUID, "token": in.Source.Secret}
		return saveJSON(dir, "runner.yaml", map[string]any{"server": map[string]any{"connections": map[string]any{"forgejo": conn}}, "runner": map[string]any{"labels": labels}})
	}
	work, err := registrationWork(in, dir)
	if err != nil {
		return err
	}
	token, err := f.ticket(ctx, in)
	if err != nil {
		return err
	}
	cmd, cleanup, err := command(ctx, in, dir, registration(in, token, work))
	if err != nil {
		return err
	}
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			cleanup()
		}
		return err
	}
	name := ".runner"
	if in.Source.Provider == "gitlab" {
		name = "config.toml"
	}
	if !regular(filepath.Join(dir, name), 1<<20) {
		return errState
	}
	return nil
}
