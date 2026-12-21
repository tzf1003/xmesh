package saasdaemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/privdir"
)

// Removal is recorded before unregistering the suspended service. The
// definition and executable bytes live in a private, content-addressed
// directory beside the migration state, never in the public workspace.
type Removal struct {
	Definition string           `json:"definition"`
	Mode       os.FileMode      `json:"mode"`
	Programs   []ClassicProgram `json:"programs,omitempty"`
	Link       string           `json:"link,omitempty"`
}

type ClassicProgram struct {
	Path   string      `json:"path"`
	Digest string      `json:"digest"`
	Mode   os.FileMode `json:"mode"`
}

var errBackup = errors.New("请核对经典版回退备份、程序路径及服务登记")

const maxProgram = 512 << 20
const maxDefinition = 128 << 10

func matchesPath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// A standalone user install is eligible. The GUI owns its packaged kernel,
// and programs in system, package-manager or custom shared locations stay put.
func (c Classic) standalone(path string) bool {
	home, err := os.UserHomeDir()
	if err != nil || !validPath(home) || !validPath(path) || filepath.Clean(path) != path {
		return false
	}
	dir, base := filepath.Dir(path), filepath.Base(path)
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(base, "xmesh.exe") && !strings.EqualFold(base, "xmesh-background.exe") {
			return false
		}
	} else if base != "xmesh" {
		return false
	}
	rel, err := filepath.Rel(home, dir)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return false
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || !matchesPath(real, dir) {
		return false
	}
	lower := "/" + strings.ToLower(filepath.ToSlash(rel)) + "/"
	if strings.Contains(lower, ".app/") || strings.Contains(lower, "/resources/") || strings.Contains(lower, "/applications/") {
		return false
	}
	dirs := []string{
		c.Source, filepath.Join(c.Source, "bin"),
		filepath.Join(home, "bin"), filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".local", "share", "xmesh", "bin"),
		filepath.Join(home, ".xmesh", "bin"), filepath.Join(home, "xmesh", "bin"),
	}
	if data := os.Getenv("XDG_DATA_HOME"); runtime.GOOS == "linux" && validPath(data) {
		dirs = append(dirs, filepath.Join(data, "xmesh", "bin"))
	}
	if data := os.Getenv("LOCALAPPDATA"); runtime.GOOS == "windows" && validPath(data) {
		dirs = append(dirs, filepath.Join(data, "xmesh", "bin"))
	}
	return slices.ContainsFunc(dirs, func(d string) bool { return matchesPath(d, dir) })
}

func classicBuild(path string) bool {
	info, err := buildinfo.ReadFile(path)
	if err != nil || info.Path != "github.com/tzf1003/xmesh/cmd/xmesh" {
		return false
	}
	for _, v := range info.Settings {
		if v.Key == "GOOS" {
			return v.Value == runtime.GOOS
		}
	}
	return false
}

// Keep memory bounded even for large standalone clients. The same open
// handle feeds both the copy and its digest.
func streamFile(path string, limit int64, dst io.Writer) (os.FileMode, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > limit {
		return 0, errBackup
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, errBackup
	}
	defer f.Close()
	live, err := f.Stat()
	if err != nil || !os.SameFile(st, live) {
		return 0, errBackup
	}
	n, err := io.Copy(dst, io.LimitReader(f, limit+1))
	if err != nil || n != st.Size() {
		return 0, errBackup
	}
	return st.Mode().Perm(), nil
}

func readDefinition(path string) ([]byte, os.FileMode, error) {
	var data bytes.Buffer
	mode, err := streamFile(path, maxDefinition, &data)
	return data.Bytes(), mode, err
}

func programDigest(path string, dst io.Writer) (string, os.FileMode, error) {
	h := sha256.New()
	mode, err := streamFile(path, maxProgram, io.MultiWriter(dst, h))
	return hex.EncodeToString(h.Sum(nil)), mode, err
}

func (p ClassicProgram) matches(path string) bool {
	sum, mode, err := programDigest(path, io.Discard)
	return err == nil && mode == p.Mode && sum == p.Digest && ownedProgram(path)
}

func (p ClassicProgram) copyTo(src, dst string, mode os.FileMode) error {
	return publishExclusive(dst, mode, func(w io.Writer) error {
		sum, _, err := programDigest(src, w)
		if err != nil || sum != p.Digest {
			return errBackup
		}
		return nil
	})
}

func (p ClassicProgram) backupPath(dir string) (string, error) {
	if _, err := hex.DecodeString(p.Digest); err != nil || len(p.Digest) != sha256.Size*2 {
		return "", errBackup
	}
	return filepath.Join(dir, p.Digest), nil
}

func (p ClassicProgram) backup(dir string) error {
	dst, err := p.backupPath(dir)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dst); os.IsNotExist(err) {
		if err := p.copyTo(p.Path, dst, 0600); err != nil {
			return err
		}
	}
	return verifyProgram(dst, p.Digest)
}

func verifyProgram(path, sum string) error {
	got, _, err := programDigest(path, io.Discard)
	if err != nil || got != sum || !classicBuild(path) {
		return errBackup
	}
	return nil
}

func digestOf(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func (c Classic) standalonePaths() ([]string, string) {
	exe := c.Executable
	alias := ""
	if runtime.GOOS != "windows" {
		home, _ := os.UserHomeDir()
		link := filepath.Join(home, ".local", "bin", "xmesh")
		if target, e := os.Readlink(link); e == nil && c.standalone(link) && validPath(target) && filepath.Clean(target) == target && c.standalone(target) && (exe == link || exe == target) {
			alias, exe = target, target
		}
	}
	if !c.standalone(exe) {
		return nil, ""
	}
	paths := []string{exe}
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(exe), "xmesh-background.exe") {
		peer := filepath.Join(filepath.Dir(exe), "xmesh.exe")
		if _, err := os.Lstat(peer); err == nil {
			paths = append(paths, peer)
		}
	}
	return paths, alias
}

// PlanRemoval previews the maximum scope. If ownership or sharing cannot
// be established, the service can still be retired on its own.
func (c Classic) PlanRemoval(ctx context.Context) (Removal, error) {
	ctx, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	s, live, err := c.inspect(ctx)
	if err != nil {
		return Removal{}, err
	}
	return live.planPrograms(ctx, s, classicBuild), ctx.Err()
}

func (c Classic) planPrograms(ctx context.Context, s service, belongs func(string) bool) Removal {
	paths, alias := c.standalonePaths()
	var plan Removal
	for _, p := range paths {
		if !ownedProgram(p) || !belongs(p) {
			return Removal{}
		}
		sum, mode, err := programDigest(p, io.Discard)
		if err != nil {
			return Removal{}
		}
		plan.Programs = append(plan.Programs, ClassicProgram{p, sum, mode})
	}
	if len(paths) > 0 && s.sharedClassic(ctx, paths) {
		return Removal{}
	}
	plan.Link = alias
	return plan
}

func sameProgram(path string, paths []string) bool {
	for _, p := range paths {
		if matchesPath(filepath.Clean(path), p) {
			return true
		}
		a, err := os.Stat(p)
		if err != nil {
			return true
		}
		if b, err := os.Stat(path); err == nil && os.SameFile(a, b) {
			return true
		}
	}
	return false
}

func writeExclusive(path string, data []byte, mode os.FileMode) error {
	return publishExclusive(path, mode, func(w io.Writer) error { _, err := w.Write(data); return err })
}

func publishExclusive(path string, mode os.FileMode, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".xmesh-restore-*")
	if err != nil {
		return errBackup
	}
	defer os.Remove(f.Name())
	err = write(f)
	if err == nil {
		err = f.Chmod(mode.Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil || atomicfile.Create(f.Name(), path) != nil {
		return errBackup
	}
	return nil
}

func backupDir(state string, create bool) (string, error) {
	dir := state + ".classic-backup"
	st, err := os.Lstat(dir)
	if os.IsNotExist(err) && create {
		if privdir.Ensure(dir) != nil {
			return "", errBackup
		}
		st, err = os.Lstat(dir)
	}
	if err != nil || !st.IsDir() || privdir.Verify(dir) != nil {
		return "", errBackup
	}
	return dir, nil
}

func fromBackup(dir, sum string) ([]byte, error) {
	if _, err := hex.DecodeString(sum); err != nil || len(sum) != sha256.Size*2 {
		return nil, errBackup
	}
	b, _, err := readDefinition(filepath.Join(dir, sum))
	if err != nil || digestOf(b) != sum {
		return nil, errBackup
	}
	return b, nil
}

func storeBackup(dir, sum string, b []byte) error {
	if digestOf(b) != sum {
		return errClassicChanged
	}
	path := filepath.Join(dir, sum)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		if err := writeExclusive(path, b, 0600); err != nil {
			return err
		}
	}
	_, err := fromBackup(dir, sum)
	return err
}

func (c Classic) suspended() Classic {
	c.Enabled, c.Running, c.Loaded = false, false, false
	return c
}

// Backup is run after the new manager is online and before any deletion.
// The approved scope may shrink if another service has begun sharing a file.
func (r *Removal) Backup(ctx context.Context, c Classic, state string) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	s, live, err := c.inspect(ctx)
	if err != nil {
		return err
	}
	if live != c.suspended() {
		return errClassicChanged
	}
	raw, mode, err := s.classicDefinition(ctx, c)
	if err != nil {
		return err
	}
	r.Definition, r.Mode = digestOf(raw), mode
	dir, err := backupDir(state, true)
	if err != nil {
		return err
	}
	if err := storeBackup(dir, r.Definition, raw); err != nil {
		return err
	}
	if len(r.Programs) > 0 {
		now := live.planPrograms(ctx, s, classicBuild)
		if !slices.Equal(now.Programs, r.Programs) || now.Link != r.Link {
			r.Programs, r.Link = nil, ""
		}
	}
	for _, p := range r.Programs {
		if err := p.backup(dir); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (r Removal) linkPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "bin", "xmesh")
}

func (r Removal) checkFiles(c Classic, dir string, restore bool) error {
	if len(r.Programs) > 2 {
		return errBackup
	}
	if r.Link != "" {
		if runtime.GOOS == "windows" || !c.standalone(r.linkPath()) || len(r.Programs) != 1 || r.Link != r.Programs[0].Path || (c.Executable != r.Link && c.Executable != r.linkPath()) {
			return errBackup
		}
		if link, err := os.Readlink(r.linkPath()); !os.IsNotExist(err) && (err != nil || link != r.Link) {
			return errClassicChanged
		}
	}
	for i, p := range r.Programs {
		expected := c.Executable
		if r.Link != "" {
			expected = r.Link
		}
		if i == 1 {
			if runtime.GOOS != "windows" || !strings.EqualFold(filepath.Base(expected), "xmesh-background.exe") {
				return errBackup
			}
			expected = filepath.Join(filepath.Dir(expected), "xmesh.exe")
		}
		if !matchesPath(p.Path, expected) || !c.standalone(p.Path) || p.Mode.Perm() != p.Mode || runtime.GOOS != "windows" && p.Mode&0022 != 0 {
			return errBackup
		}
		backup, err := p.backupPath(dir)
		if err != nil || verifyProgram(backup, p.Digest) != nil {
			return errBackup
		}
		if _, err := os.Lstat(p.Path); os.IsNotExist(err) {
			if restore {
				if err := p.copyTo(backup, p.Path, p.Mode); err != nil {
					return err
				}
			}
		} else if !p.matches(p.Path) {
			return errClassicChanged
		}
	}
	if restore && r.Link != "" {
		if _, err := os.Lstat(r.linkPath()); os.IsNotExist(err) {
			if os.Symlink(r.Link, r.linkPath()) != nil {
				return errBackup
			}
		}
	}
	return nil
}

// Remove only the file just verified. Recheck the moved object before
// discarding it, and never overwrite a concurrent replacement on failure.
func withdraw(path string, check func(string) bool) error {
	if !check(path) {
		return errClassicChanged
	}
	stage, err := os.MkdirTemp(filepath.Dir(path), ".xmesh-retire-*")
	if err != nil {
		return errBackup
	}
	defer os.Remove(stage)
	moved := filepath.Join(stage, "original")
	if err := os.Rename(path, moved); err != nil {
		return errBackup
	}
	if !check(moved) || os.Remove(moved) != nil {
		if err := atomicfile.Create(moved, path); err != nil {
			return fmt.Errorf("%w，请核对保留文件 %q", errBackup, moved)
		}
		return errClassicChanged
	}
	return nil
}

func (r Removal) Uninstall(ctx context.Context, c Classic, state string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, live, err := c.inspect(ctx)
	if err != nil {
		return err
	}
	if live != c.suspended() {
		return errClassicChanged
	}
	if err := r.Validate(ctx, c, state); err != nil {
		return err
	}
	if len(r.Programs) > 0 {
		current := live.planPrograms(ctx, s, classicBuild)
		if !slices.Equal(current.Programs, r.Programs) || current.Link != r.Link {
			return errClassicChanged
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.unregisterClassic(ctx, c, r.Definition); err != nil {
		return err
	}
	if len(r.Programs) > 0 {
		paths, _ := c.standalonePaths()
		if len(paths) != len(r.Programs) || s.sharedClassic(ctx, paths) {
			return errClassicChanged
		}
	}
	if r.Link != "" {
		if err := withdraw(r.linkPath(), func(path string) bool { target, err := os.Readlink(path); return err == nil && target == r.Link }); err != nil {
			return err
		}
	}
	for _, p := range r.Programs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := withdraw(p.Path, p.matches); err != nil {
			return err
		}
	}
	return r.validate(ctx, c, state, true)
}

func (r Removal) Validate(ctx context.Context, c Classic, state string) error {
	return r.validate(ctx, c, state, false)
}

func (r Removal) validate(ctx context.Context, c Classic, state string, absent bool) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, err := c.manager()
	if err != nil {
		return err
	}
	dir, err := backupDir(state, false)
	if err != nil {
		return err
	}
	data, err := fromBackup(dir, r.Definition)
	if err != nil {
		return err
	}
	if err := s.checkDefinition(c, data); err != nil {
		return err
	}
	present, err := s.registeredClassic(ctx, c)
	if err != nil {
		return err
	}
	if absent && present {
		return errClassicChanged
	}
	if err := r.checkFiles(c, dir, false); err != nil {
		return err
	}
	if len(r.Programs) == 0 {
		info, err := os.Stat(c.Executable)
		if err != nil || !info.Mode().IsRegular() {
			return errBackup
		}
	}
	if absent {
		for _, p := range r.Programs {
			if _, err := os.Lstat(p.Path); !os.IsNotExist(err) {
				return errClassicChanged
			}
		}
		if r.Link != "" {
			if _, err := os.Lstat(r.linkPath()); !os.IsNotExist(err) {
				return errClassicChanged
			}
		}
	}
	return nil
}

// Reinstall recreates missing files exclusively. A repeated rollback after
// an interruption may find any prefix of this operation already completed.
func (r Removal) Reinstall(ctx context.Context, c Classic, state string) error {
	if err := r.Validate(ctx, c, state); err != nil {
		return err
	}
	s, err := c.manager()
	if err != nil {
		return err
	}
	dir, err := backupDir(state, false)
	if err != nil {
		return err
	}
	if err := r.checkFiles(c, dir, true); err != nil {
		return err
	}
	raw, err := fromBackup(dir, r.Definition)
	if err != nil {
		return err
	}
	if err := s.restoreDefinition(ctx, c, raw, r.Mode); err != nil {
		return err
	}
	return c.Validate(ctx)
}
