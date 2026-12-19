package saasmigrate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/tzf1003/xmesh/internal/cwd"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/privdir"
)

const (
	identityFile = "identity-v2/identity.json"
	bindingFile  = "hosted/binding.json"
	receiptFile  = "hosted/receipt.json"
	configFile   = "xmesh.yaml"
	denyFile     = "cwd-deny.yaml"
)

var (
	errPath        = errors.New("请使用独立、真实且安全的绝对目录，检查路径和访问权限")
	errFile        = errors.New("迁移文件必须是当前用户的私有普通文件，请检查权限、链接和大小")
	errMissing     = errors.New("找不到可迁移的节点，请指定原节点的状态目录")
	errMultiple    = errors.New("找到多个原节点，请明确指定一个状态目录")
	errServer      = errors.New("原绑定与指定平台不一致，请核对服务器地址和来源目录")
	errDestination = errors.New("请为 SaaS 选择尚不存在的独立状态目录")
)

func connectKey(origin string) string {
	key := sha256.Sum256([]byte(origin))
	return hex.EncodeToString(key[:16])
}

// Match connect's order of preference. Never scan or try the credentials of
// other origins. An invalid record at the selected path must fail in place.
func discover(root, origin string) (string, error) {
	connect := filepath.Join(root, "xmesh-connect", connectKey(origin))
	if ok, err := candidate(connect, false); err != nil || ok {
		return connect, err
	}
	classic := filepath.Join(root, "xmesh")
	if err := realDirs(classic); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(classic)
	if errors.Is(err, os.ErrNotExist) {
		return "", errMissing
	}
	if err != nil {
		return "", errPath
	}
	var found string
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		path := filepath.Join(classic, ent.Name())
		ok, err := candidate(path, true)
		if err != nil {
			return "", err
		}
		if ok {
			if found != "" {
				return "", errMultiple
			}
			found = path
		}
	}
	if found == "" {
		return "", errMissing
	}
	return found, nil
}

func candidate(path string, classic bool) (bool, error) {
	if err := realDirs(filepath.Join(path, "hosted")); err != nil {
		return false, err
	}
	for _, name := range []string{bindingFile, receiptFile, configFile} {
		if name == configFile && !classic {
			continue
		}
		if _, err := os.Lstat(filepath.Join(path, name)); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, errPath
		}
	}
	return false, nil
}

func safePath(path string) bool {
	if !filepath.IsAbs(path) || !utf8.ValidString(path) || !hostclient.Printable(path) || strings.Contains(path, "$HOME") || strings.Contains(path, "%USERPROFILE%") {
		return false
	}
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(path)
		if len(vol) != 2 || strings.Contains(path[len(vol):], ":") {
			return false
		}
	}
	// Do not clean away a link followed by a parent traversal.
	return !strings.Contains(filepath.ToSlash(path)+"/", "/../")
}

// Accept the system aliases used for temporary directories on macOS. User
// supplied links, including links above the state directory, are rejected.
func clean(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "darwin" && (cwd.Within(path, "/tmp") || cwd.Within(path, "/var")) {
		return filepath.Join("/private", path)
	}
	return path
}

// A missing suffix is allowed for discovery and a new destination.
func realDirs(path string) error {
	if !safePath(path) {
		return errPath
	}
	parent := filepath.Dir(path)
	if parent != path {
		if err := realDirs(parent); err != nil {
			return err
		}
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || !safeAncestor(info) {
		return errPath
	}
	return nil
}

func overlaps(a, b string) bool {
	if runtime.GOOS == "darwin" {
		a, b = strings.ToLower(a), strings.ToLower(b)
	}
	return cwd.Within(a, b) || cwd.Within(b, a)
}

func privateDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && owned(info) && privdir.Verify(path) == nil
}

// Open through a pinned root and compare with the inspected file before
// reading any bytes. The only subdirectories used here are one level deep.
func openPrivate(root *os.Root, name string) (*os.File, error) {
	if dir := filepath.Dir(name); dir != "." {
		if st, err := root.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			return nil, nil
		} else if err != nil || !st.IsDir() {
			return nil, errPath
		}
		if !privateDir(filepath.Join(root.Name(), dir)) {
			return nil, errPath
		}
	}
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, errFile
	}
	f, err := root.OpenFile(name, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, errFile
	}
	st, err := f.Stat()
	if err != nil || !os.SameFile(st, info) || !protected(f, st) {
		f.Close()
		return nil, errFile
	}
	return f, nil
}

func readPrivate(root *os.Root, name string) ([]byte, error) {
	f, err := openPrivate(root, name)
	if err != nil || f == nil {
		return nil, err
	}
	defer f.Close()
	limit := int64(16 << 10)
	if name == configFile || name == denyFile {
		limit = 2 << 20
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit || len(data) == 0 {
		return nil, errFile
	}
	return data, nil
}
