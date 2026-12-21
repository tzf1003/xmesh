package saasupdate

import (
	"context"
	"crypto/sha256"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/privdir"
)

var (
	errRollback = errors.New("目标版本早于已安装版本，请选择当前或更高的 SaaS 版本")
	errConflict = errors.New("安装目标与 SaaS 安装记录不符，请核对路径、发布公钥和已有文件")
)

type publication struct {
	owner                               string
	target, version, publisher, running string
	attempt                             string
	progress                            func(string, int)
	asset                               Asset
	probe                               func(context.Context, string, string) error
}

type record struct {
	Version string `json:"version"`
	Asset   Asset  `json:"asset"`
}

// The private journal describes both sides of one rename. After interruption
// match the actual bytes before committing a pending version or retrying.
type journal struct {
	Owner     string   `json:"owner,omitempty"`
	Attempt   string   `json:"attempt,omitempty"`
	Last      *Outcome `json:"last,omitempty"`
	Publisher string   `json:"publisher"`
	Current   *record  `json:"current,omitempty"`
	Pending   *record  `json:"pending,omitempty"`
}

func (j journal) save(path string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "receipt-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = json.MarshalWrite(tmp, j)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return atomicfile.Replace(tmp.Name(), path)
}

func regularOrMissing(path string) (bool, error) {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return false, errConflict
	}
	return true, nil
}

func (p publication) readJournal(ctx context.Context, path, backup string, exists bool) (journal, error) {
	j := journal{Publisher: p.publisher}
	has, err := regularOrMissing(path)
	if err != nil {
		return j, err
	}
	if has {
		raw, err := os.ReadFile(path)
		j = journal{}
		if err != nil || json.Unmarshal(raw, &j, json.RejectUnknownMembers(true)) != nil || j.Publisher != p.publisher || (j.Current == nil && j.Pending == nil) {
			return j, errConflict
		}
		for _, r := range []*record{j.Current, j.Pending} {
			if r != nil && (!validVersion(r.Version) || !r.Asset.valid(clientName(r.Version, platform))) {
				return j, errConflict
			}
		}
		if j.Current != nil && j.Pending != nil && (compare(j.Current.Version, j.Pending.Version) > 0 ||
			(j.Current.Version == j.Pending.Version && j.Current.Asset != j.Pending.Asset)) {
			return j, errConflict
		}
		if j.Attempt != "" {
			// An outstanding trial belongs to the local supervisor. A failed
			// replacement can be retried once the original file is back.
			if !exists || j.Current == nil || !matches(p.target, j.Current.Asset) {
				return j, errConflict
			}
			j.Attempt, j.Pending, j.Owner = "", nil, ""
		}
		if j.Pending != nil && exists && matches(p.target, j.Pending.Asset) {
			if err := p.probe(ctx, p.target, j.Pending.Version); err != nil {
				if j.Current != nil && matches(backup, j.Current.Asset) {
					return j, errors.Join(err, atomicfile.Replace(backup, p.target))
				}
				return j, err
			}
			j.Current, j.Pending = j.Pending, nil
			if err := j.save(path); err != nil {
				return j, err
			}
		}
		if exists && (j.Current == nil || !matches(p.target, j.Current.Asset)) {
			return j, errConflict
		}
	} else if exists {
		// Only a directly invoked, standalone Agent may adopt its own file.
		// The installer must never start, trust or overwrite a foreign program.
		if !validVersion(p.running) || !isClient(p.target) {
			return j, errConflict
		}
		f, err := os.Open(p.target)
		if err != nil {
			return j, err
		}
		defer f.Close()
		h := sha256.New()
		n, err := io.Copy(h, f)
		if err != nil {
			return j, err
		}
		j.Current = &record{p.running, Asset{clientName(p.running, platform), n, fmt.Sprintf("%x", h.Sum(nil))}}
	}
	if r := j.Current; r != nil {
		if compare(p.version, r.Version) < 0 {
			return j, errRollback
		}
		if p.version == r.Version && p.asset != r.Asset {
			return j, errConflict
		}
	}
	return j, nil
}

func (p publication) apply(ctx context.Context, s source) error {
	if !filepath.IsAbs(p.target) || filepath.Base(p.target) != executableName() || !validVersion(p.version) || !p.asset.valid(clientName(p.version, platform)) {
		return errConflict
	}
	state := filepath.Join(filepath.Dir(p.target), ".xmesh-saas-update")
	if st, err := os.Lstat(state); os.IsNotExist(err) {
		if err = privdir.Ensure(state); err != nil {
			return err
		}
	} else if err != nil || !st.IsDir() || privdir.Verify(state) != nil {
		return errConflict
	}
	lockPath := filepath.Join(state, "update.lock")
	if _, err := regularOrMissing(lockPath); err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	lock, err := filelock.Acquire(wait, lockPath)
	cancel()
	if err != nil {
		return fmt.Errorf("请检查更新锁或等待上一次更新结束: %w", err)
	}
	defer lock.Close()
	exists, err := regularOrMissing(p.target)
	if err != nil {
		return err
	}
	backup := filepath.Join(state, "previous-"+executableName())
	if _, err := regularOrMissing(backup); err != nil {
		return err
	}
	receipt := filepath.Join(state, "installed.json")
	j, err := p.readJournal(ctx, receipt, backup, exists)
	if err != nil {
		return err
	}
	// A Windows rename can be interrupted between moving the old image and
	// publishing the new one. Recover only a known, intact local backup.
	if !exists && j.Current != nil && matches(backup, j.Current.Asset) {
		if err := atomicfile.Create(backup, p.target); err != nil {
			return err
		}
		exists = true
	}
	if exists && j.Current.Version == p.version {
		return p.probe(ctx, p.target, p.version)
	}
	if p.attempt != "" {
		if !attemptRE.MatchString(p.attempt) || !exists || j.Current.Version != p.running {
			return errConflict
		}
		backup = trialBackup(p.target, p.attempt)
		if _, err = regularOrMissing(backup); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp(state, "stage-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	stage := filepath.Join(dir, executableName())
	if err = p.download(ctx, s, stage); err != nil {
		return err
	}
	if p.progress != nil {
		p.progress("verifying", 0)
	}
	if err = p.probe(ctx, stage, p.version); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if p.progress != nil {
		p.progress("installing", 0)
	}
	j.Owner = p.owner
	j.Attempt = p.attempt
	j.Pending = &record{p.version, p.asset}
	if err = j.save(receipt); err != nil {
		return err
	}
	if exists {
		if !matches(p.target, j.Current.Asset) {
			return errConflict
		}
		if err = os.Remove(backup); err != nil && !os.IsNotExist(err) {
			return err
		}
		if runtime.GOOS == "windows" {
			// A running Windows image can be renamed even when replacing it
			// directly would fail with a sharing violation.
			err = os.Rename(p.target, backup)
		} else {
			err = os.Link(p.target, backup)
		}
		if err != nil {
			return err
		}
	}
	if exists && runtime.GOOS != "windows" {
		err = atomicfile.Replace(stage, p.target)
	} else {
		err = atomicfile.Create(stage, p.target)
	}
	if err != nil {
		if exists && runtime.GOOS == "windows" {
			return errors.Join(err, atomicfile.Create(backup, p.target))
		}
		return err
	}
	if err = p.probe(ctx, p.target, p.version); err != nil {
		if exists {
			return errors.Join(err, atomicfile.Replace(backup, p.target))
		}
		return errors.Join(err, os.Remove(p.target))
	}
	// Managed updates retain the verified running image until its replacement
	// can establish an authenticated management connection.
	if j.Attempt != "" {
		return nil
	}
	j.Current, j.Pending = j.Pending, nil
	if err = j.save(receipt); err != nil {
		return fmt.Errorf("程序已替换，请重试相同版本以完成安装记录: %w", err)
	}
	if exists {
		// Windows may keep the running image until exit.
		_ = os.Remove(backup)
	}
	return nil
}

func (p publication) download(ctx context.Context, s source, path string) error {
	body, err := s.open(ctx, s.path(p.version, p.asset.Name))
	if err != nil {
		return err
	}
	defer body.Close()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	var output io.Writer = io.MultiWriter(f, h)
	if p.progress != nil {
		p.progress("downloading", 0)
		output = &downloadCounter{Writer: output, total: p.asset.Size, progress: p.progress}
	}
	n, err := io.Copy(output, io.LimitReader(body, p.asset.Size+1))
	if err == nil && (n != p.asset.Size || fmt.Sprintf("%x", h.Sum(nil)) != p.asset.SHA256) {
		err = errors.New("SaaS 客户端大小或 SHA-256 校验失败")
	}
	if err == nil {
		err = f.Chmod(0700)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
