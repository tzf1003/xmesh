package saasdaemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Classic records the original login and runtime state, not command lines or
// credentials. Every change rechecks the live registration against its digest.
type Classic struct {
	Name         string `json:"name"`
	Source       string `json:"source"`
	Digest       string `json:"digest"`
	DropInDigest string `json:"drop_in_digest,omitempty"`
	Enabled      bool   `json:"enabled"`
	Loaded       bool   `json:"loaded"`
	Running      bool   `json:"running"`
	DefaultState bool   `json:"default_state"`
	Executable   string `json:"executable,omitempty"`
}

var (
	classicName       = regexp.MustCompile(`^xmesh-[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}$`)
	errNotNode        = errors.New("未找到经典版用户节点服务，请核对当前登录用户和安装方式")
	errClassicChanged = errors.New("旧节点的服务登记已变化，请核对服务名、程序和状态目录")
	errTransition     = errors.New("旧节点正在切换运行状态，请稍后重试")
	errClassicState   = errors.New("无法确认旧节点服务的运行状态和登录启动设置")
)

// IsAbsent distinguishes a clean installation from a failed or ambiguous lookup.
func IsAbsent(err error) bool { return errors.Is(err, errNotNode) }

// FindClassic uses the service manager's registrations, not a guess based on
// leftover configurations. Ambiguity is resolved only by an explicit source.
func FindClassic(ctx context.Context, source string) (Classic, error) {
	s, err := currentUser()
	if err != nil {
		return Classic{}, err
	}
	s.platform, s.run = runtime.GOOS, execute
	ctx, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	names, err := s.classicNames(ctx)
	if err != nil {
		return Classic{}, err
	}
	return selectClassic(ctx, names, source, func(ctx context.Context, name string) (Classic, error) {
		s.name = name
		return s.classicInfo(ctx)
	})
}

func selectClassic(ctx context.Context, names []string, source string, inspect func(context.Context, string) (Classic, error)) (Classic, error) {
	var matches []Classic
	var paths []string
	for _, name := range names {
		if !classicName.MatchString(name) {
			continue
		}
		c, err := inspect(ctx, name)
		if errors.Is(err, errNotNode) {
			continue
		}
		if err != nil {
			return Classic{}, fmt.Errorf("%s %w", name, err)
		}
		if source != "" && c.Source != source {
			continue
		}
		matches = append(matches, c)
		paths = append(paths, fmt.Sprintf("%q", c.Source))
	}
	switch len(matches) {
	case 0:
		return Classic{}, errNotNode
	case 1:
		return matches[0], nil
	default:
		return Classic{}, fmt.Errorf("匹配到多个节点服务，请用 --source 指定唯一的状态目录 %s", strings.Join(paths, "、"))
	}
}

// Only XMesh's own user-service shape is supported. In particular the
// computer helper, desktop application and CI workers are independent.
func (c *Classic) matchArgs(args []string, platform string) error {
	dir, err := classicSource(args, platform)
	if err != nil {
		return err
	}
	c.Source = dir
	c.Executable = args[0]
	c.DefaultState = !slices.Contains(args, "--state-dir")
	return nil
}

func classicSource(args []string, platform string) (string, error) {
	if len(args) < 2 || args[1] != "serve" {
		return "", errNotNode
	}
	exe := filepath.Base(args[0])
	if !validPath(args[0]) || (platform == "windows" && !strings.EqualFold(exe, "xmesh-background.exe") && !strings.EqualFold(exe, "xmesh.exe")) || (platform != "windows" && exe != "xmesh") {
		return "", errClassicChanged
	}
	var config, state string
	var service bool
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--local-only":
		case "--service":
			service = true
		case "--state-dir", "--config", "--oauth-password-file":
			key := args[i]
			i++
			if i >= len(args) || !validPath(args[i]) || filepath.Clean(args[i]) != args[i] {
				return "", errClassicChanged
			}
			if key == "--config" {
				if config != "" {
					return "", errClassicChanged
				}
				config = args[i]
			} else if key == "--state-dir" {
				if state != "" {
					return "", errClassicChanged
				}
				state = args[i]
			}
		default:
			return "", errClassicChanged
		}
	}
	if service != (platform != "windows") || filepath.Base(config) != "xmesh.yaml" {
		return "", errClassicChanged
	}
	dir := filepath.Dir(config)
	if state != "" {
		if state != dir {
			return "", errClassicChanged
		}
	} else {
		root, err := os.UserConfigDir()
		if err != nil || filepath.Dir(dir) != filepath.Join(root, "xmesh") {
			return "", errClassicChanged
		}
	}
	return dir, nil
}

func (c Classic) sameRegistration(live Classic) bool {
	return c.Name == live.Name && c.Source == live.Source && c.DefaultState == live.DefaultState &&
		c.Digest != "" && c.Digest == live.Digest && c.DropInDigest == live.DropInDigest &&
		(c.Executable == "" || c.Executable == live.Executable)
}

func (c Classic) Validate(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, _, err := c.inspect(ctx)
	return err
}

func (c Classic) manager() (service, error) {
	if !classicName.MatchString(c.Name) || !validPath(c.Source) || len(c.Digest) != sha256.Size*2 ||
		c.DropInDigest != "" && (runtime.GOOS != "linux" || len(c.DropInDigest) != sha256.Size*2) {
		return service{}, errClassicChanged
	}
	s, err := currentUser()
	if err != nil {
		return s, err
	}
	s.platform, s.run, s.name = runtime.GOOS, execute, c.Name
	return s, nil
}

func (c Classic) inspect(ctx context.Context) (service, Classic, error) {
	s, err := c.manager()
	if err != nil {
		return s, Classic{}, err
	}
	now, err := s.classicInfo(ctx)
	if err != nil {
		return s, Classic{}, err
	}
	if !c.sameRegistration(now) {
		return s, Classic{}, errClassicChanged
	}
	return s, now, nil
}

// Suspend records recovery only after checking the original state. If another
// operator has stopped the node, leave that decision intact.
func (c Classic) Suspend(ctx context.Context, record func() error) error {
	if record == nil {
		return errClassicState
	}
	return c.apply(ctx, record)
}

// Restore returns both startup and runtime to the captured values.
func (c Classic) Restore(ctx context.Context) error { return c.apply(ctx, nil) }

func (c Classic) apply(ctx context.Context, record func() error) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, live, err := c.inspect(ctx)
	if err != nil {
		return err
	}
	want := c
	// Records from the original switch command only stored the registration digest.
	want.Executable = live.Executable
	if record != nil {
		if live != want {
			return errClassicChanged
		}
		if err := record(); err != nil {
			return err
		}
		want.Enabled, want.Loaded, want.Running = false, false, false
	}
	if want == live {
		return nil
	}
	if err := s.changeClassic(ctx, live, want); err != nil {
		return err
	}
	for {
		now, err := s.classicInfo(ctx)
		if err != nil && !errors.Is(err, errTransition) {
			return err
		}
		if err == nil && !want.sameRegistration(now) {
			return errClassicChanged
		}
		if err == nil && now == want {
			return nil
		}
		select {
		case <-ctx.Done():
			return errClassicState
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// RequireVacant prevents a fresh switch from taking over a previously
// installed SaaS service, even if its process is currently stopped.
func RequireVacant(ctx context.Context, origin, state string) error {
	s, err := currentUser()
	if err != nil {
		return err
	}
	s.platform, s.run = runtime.GOOS, execute
	s.identify(origin, state)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if s.platform == "windows" {
		info, err := s.task(ctx, startupQuery)
		if err != nil {
			return err
		}
		if info.present {
			return errOther
		}
		return nil
	}
	if _, err := os.Lstat(s.path()); !os.IsNotExist(err) {
		return errOther
	}
	return s.waitVacant(ctx)
}

// launchd can still list a terminating job after bootout has succeeded.
// Require both the on-disk registration and the live job to be absent.
func (s service) waitVacant(ctx context.Context) error {
	for {
		loaded, _, err := s.query(ctx)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(s.path()); !os.IsNotExist(err) {
			return errOther
		}
		if !loaded {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("后台服务仍在退出，请稍后重试")
		case <-time.After(150 * time.Millisecond):
		}
	}
}
