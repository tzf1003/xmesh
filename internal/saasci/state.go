package saasci

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/privdir"
)

var (
	errState  = errors.New("无法读写本机 CI 私有状态，请检查状态目录和权限")
	bindingID = regexp.MustCompile(`^[a-z2-7]{26}$`)
)

// Only the repository and its identities survive a restart. Local policy,
// credentials, runner paths and activation are resolved anew by the device.
type binding struct {
	ID     string `json:"id"`
	RepoID int64  `json:"repo_id"`
	active bool
}

type bindings map[string]binding

func openState(ctx context.Context, stateDir string) (string, *os.File, error) {
	abs, err := filepath.Abs(stateDir)
	if err != nil || strings.TrimSpace(stateDir) == "" || filepath.Dir(abs) == abs {
		return "", nil, errState
	}
	dir := filepath.Join(abs, "saasci")
	for _, path := range []string{dir, filepath.Join(dir, "ci"), filepath.Join(dir, "cache")} {
		if st, err := os.Lstat(path); err == nil && !st.IsDir() {
			return "", nil, errState
		}
		if privdir.Ensure(path) != nil {
			return "", nil, errState
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	lock, err := filelock.Acquire(ctx, filepath.Join(dir, "manager.lock"))
	if err != nil {
		return "", nil, errors.New("无法锁定本机 CI 状态，请检查是否已有运行器管理器")
	}
	return dir, lock, nil
}

func loadBindings(dir string) (bindings, error) {
	path := filepath.Join(dir, "bindings.json")
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return bindings{}, nil
	}
	if err != nil || !st.Mode().IsRegular() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return nil, errState
	}
	data, err := atomicfile.ReadFile(path)
	var saved bindings
	if err != nil || json.Unmarshal(data, &saved, json.RejectUnknownMembers(true)) != nil || saved == nil {
		return nil, errState
	}
	used := make(map[string]bool)
	for repo, b := range saved {
		name, err := canonical(repo)
		if err != nil || name != repo || !bindingID.MatchString(b.ID) || used[b.ID] || b.RepoID <= 0 {
			return nil, errState
		}
		used[b.ID] = true
	}
	return saved, nil
}

func saveBindings(dir string, next bindings) error {
	return saveJSON(dir, "bindings.json", next)
}

func saveJSON(dir, name string, next any) error {
	return saveJSONIf(dir, name, next, nil)
}

// Perform the final liveness check after the potentially slow write and sync.
func saveJSONIf(dir, name string, next any, ready func() bool) error {
	data, err := json.Marshal(next)
	if err != nil {
		return errState
	}
	f, err := os.CreateTemp(dir, ".bindings-*")
	if err != nil {
		return errState
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil || ready != nil && !ready() {
		return errState
	}
	if atomicfile.Replace(f.Name(), filepath.Join(dir, name)) != nil {
		return errState
	}
	return nil
}
