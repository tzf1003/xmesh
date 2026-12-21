package saasupdate

import (
	"context"
	"crypto/sha256"
	json "encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/privdir"
)

type downloadCounter struct {
	io.Writer
	total, n int64
	last     int
	progress func(string, int)
}

func (w *downloadCounter) Write(b []byte) (int, error) {
	n, err := w.Writer.Write(b)
	w.n += int64(n)
	// Cap the event count even on very slow networks.
	if pct := int(min(w.n, w.total) * 100 / w.total); pct >= w.last+2 || pct == 100 && w.last != 100 {
		w.last = pct
		w.progress("downloading", pct)
	}
	return n, err
}

var attemptRE = regexp.MustCompile("^[0-9a-f]{32}$")

// Outcome correlates a completed local activation with one controller attempt.
type Outcome struct {
	Attempt string `json:"attempt"`
	State   string `json:"state"`
}
type trial struct {
	journal
	target string
}

func stateDir(exe string) string { return filepath.Join(filepath.Dir(exe), ".xmesh-saas-update") }
func trialBackup(exe, attempt string) string {
	return filepath.Join(stateDir(exe), "previous-"+attempt+"-"+executableName())
}
func (t trial) backup() string { return trialBackup(t.target, t.Attempt) }

func ownerID(server string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(server))) }

func publisherFingerprint() string {
	key, err := parseKey(publisherKey)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(key.Marshal()))
}

func readReceipt(exe, key string) (journal, error) {
	var j journal
	state := stateDir(exe)
	if _, err := os.Lstat(state); os.IsNotExist(err) {
		return j, nil
	}
	if filepath.Base(exe) != executableName() || !filepath.IsAbs(exe) || privdir.Verify(state) != nil {
		return j, errConflict
	}
	path := filepath.Join(state, "installed.json")
	exists, err := regularOrMissing(path)
	if err != nil || !exists {
		return j, err
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 16384 || json.Unmarshal(raw, &j, json.RejectUnknownMembers(true)) != nil || key == "" || j.Publisher != key {
		return journal{}, errConflict
	}
	return j, nil
}

// Activation is read back through status. Never infer success from a download
// or disconnection alone.
func Activation() *Outcome {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	j, err := readReceipt(exe, publisherFingerprint())
	if err != nil {
		return nil
	}
	if j.Attempt != "" {
		return &Outcome{Attempt: j.Attempt, State: "starting"}
	}
	return j.Last
}
func readTrial(exe, key string) (*trial, error) {
	j, err := readReceipt(exe, key)
	if err != nil || j.Attempt == "" {
		return nil, err
	}
	if !attemptRE.MatchString(j.Attempt) || j.Current == nil || j.Pending == nil || !Newer(j.Pending.Version, j.Current.Version) {
		return nil, errConflict
	}
	for _, r := range []*record{j.Current, j.Pending} {
		if !r.Asset.valid(clientName(r.Version, platform)) {
			return nil, errConflict
		}
	}
	return &trial{j, exe}, nil
}

// finish can only commit the exact candidate or restore the matching previous
// local image. It cannot be used to choose a version, URL, program or directory.
func (t trial) finish(ctx context.Context, ok bool) error {
	state := stateDir(t.target)
	path := filepath.Join(state, "update.lock")
	if _, err := regularOrMissing(path); err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	lock, err := filelock.Acquire(wait, path)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := readTrial(t.target, t.Publisher)
	if err != nil || current == nil || current.Attempt != t.Attempt || *current.Current != *t.Current || *current.Pending != *t.Pending {
		return errConflict
	}
	j := current.journal
	if ok {
		if !matches(t.target, j.Pending.Asset) {
			return errConflict
		}
		j.Current = j.Pending
		j.Last = &Outcome{t.Attempt, "healthy"}
	} else {
		if !matches(t.target, j.Current.Asset) {
			exists, e := regularOrMissing(t.target)
			if e != nil || exists && !matches(t.target, j.Pending.Asset) || !matches(t.backup(), j.Current.Asset) {
				return errConflict
			}
			if err = atomicfile.Replace(t.backup(), t.target); err != nil {
				return err
			}
		}
		j.Last = &Outcome{t.Attempt, "rolled_back"}
	}
	j.Pending = nil
	j.Attempt, j.Owner = "", ""
	if err = j.save(filepath.Join(state, "installed.json")); err != nil {
		return err
	}
	_ = os.Remove(t.backup())
	return nil
}
