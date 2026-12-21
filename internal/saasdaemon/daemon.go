// Package saasdaemon manages the current user's XMesh SaaS connector at login.
// The connector resolves its own local authorization from the platform origin.
package saasdaemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tzf1003/xmesh/internal/hostwire"
)

// Enable installs and starts the current executable for this platform and user.
func Enable(ctx context.Context, origin, stateDir string) error {
	_, err := control(ctx, origin, stateDir, enable, execute)
	return err
}

// Disable stops the connector and removes its login registration.
func Disable(ctx context.Context, origin, stateDir string) error {
	_, err := control(ctx, origin, stateDir, disable, execute)
	return err
}

// Running queries the user service manager, including when the process stopped
// after a successful registration. An absent service returns false, nil.
func Running(ctx context.Context, origin, stateDir string) (bool, error) {
	return control(ctx, origin, stateDir, status, execute)
}

type operation string

const (
	enable  operation = "enable"
	disable operation = "disable"
	status  operation = "status"
)

var (
	errConfig  = errors.New("请检查连接器的 HTTPS 平台地址和本机状态目录")
	errService = errors.New("无法操作连接器后台服务，请检查当前用户的登录会话和服务管理权限")
	errFile    = errors.New("无法读写连接器服务配置，请检查本机文件和权限")
	errOther   = errors.New("已有同名配置，请先检查该用户服务的归属")
)

type executor func(ctx context.Context, program, input string, args ...string) (string, error)

type service struct {
	platform, user, directory, tool string
	name, origin, executable        string
	agentLock                       string
	run                             executor
	matchesUser                     func(string) bool
	scheduler                       func(context.Context, service, operation) (taskInfo, error)
}

func control(ctx context.Context, origin, stateDir string, op operation, run executor) (bool, error) {
	return controlPath(ctx, origin, stateDir, op, run, "")
}

// EnableInstalled registers the verified, durable executable when the installer is still running from staging.
func EnableInstalled(ctx context.Context, origin, stateDir, exe string) error {
	if !validPath(exe) {
		return errFile
	}
	_, err := controlPath(ctx, origin, stateDir, enable, execute, exe)
	return err
}

func controlPath(ctx context.Context, origin, stateDir string, op operation, run executor, exe string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	dir, err := filepath.Abs(stateDir)
	if err != nil || strings.TrimSpace(stateDir) == "" || strings.ContainsRune(stateDir, 0) || !hostwire.ValidOrigin(origin) {
		return false, errConfig
	}
	s, err := currentUser()
	if err != nil {
		return false, errService
	}
	if op == enable {
		s.executable = exe
		if exe == "" {
			s.executable, err = os.Executable()
		}
		if err != nil || !validPath(s.executable) {
			return false, errFile
		}
	}
	s.platform, s.run = runtime.GOOS, run
	s.identify(origin, dir)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ok, err := s.manage(ctx, op)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return ok, err
}

func validPath(path string) bool {
	return filepath.IsAbs(path) && utf8.ValidString(path) && strings.IndexFunc(path, unicode.IsControl) < 0 &&
		(runtime.GOOS != "windows" || !strings.ContainsAny(path, `%"`))
}

func (s *service) identify(origin, dir string) {
	s.origin = origin
	if s.platform == "windows" {
		s.agentLock = dir + ".lock"
		dir = strings.ToLower(dir)
	}
	id := sha256.Sum256([]byte(s.user + "\x00" + origin + "\x00" + dir))
	s.name = fmt.Sprintf("com.xmesh.saas.connector.%x", id[:16])
}

func (s service) manage(ctx context.Context, op operation) (bool, error) {
	switch s.platform {
	case "windows":
		info, err := s.task(ctx, op)
		return info.present && info.state == taskRunning, err
	case "linux", "darwin":
		return s.userService(ctx, op)
	default:
		return false, errors.New("当前系统暂不支持连接器后台服务")
	}
}

func execute(ctx context.Context, program, input string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = []string{"LC_ALL=C"}
	for _, key := range []string{"HOME", "USER", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "SystemRoot", "USERPROFILE", "LOCALAPPDATA", "TEMP", "TMP"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	configureCommand(cmd)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
