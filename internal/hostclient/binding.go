// Package hostclient owns the local hosted binding and its outbound device link.
package hostclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
)

const (
	bindingFile = "binding.json"
	receiptFile = "receipt.json"
	bindLock    = "bind-operation.lock"
	runtimeLock = "relay.lock"
)

var (
	errState        = errors.New("无法读写设备绑定状态，请检查状态目录和文件权限")
	errChanged      = errors.New("本机绑定已变更，本次操作已取消")
	errResume       = errors.New("缺少有效的绑定收据，请使用绑定链接重试")
	errBusy         = errors.New("设备正在绑定，请稍后重试")
	errPending      = errors.New("已有待恢复的绑定收据，请运行 xmesh bind --resume 或先解绑")
	errPublish      = errors.New("绑定收据已保存，请检查状态目录后运行 xmesh bind --resume")
	errRelayTimeout = errors.New("本地绑定已移除，等待中继断开超时")
	errRelayState   = errors.New("本地绑定已移除，无法确认中继是否断开，请检查状态目录和文件权限")
)

// BindingFailure returns a stable code and a local diagnostic for the CLI.
// Match through wrappers, but never display the wrapper or an unknown cause.
func BindingFailure(err error) (code string, safe error) {
	if err == nil {
		return "", nil
	}
	for _, known := range [...]struct {
		cause error
		code  string
	}{
		{hostwire.ErrTimeout, "bind_timeout"},
		{hostwire.ErrNetwork, "bind_network"},
		{hostwire.ErrCertificate, "bind_certificate"},
		{hostwire.ErrLink, "bind_link"},
		{hostwire.ErrRejected, "bind_rejected"},
		{hostwire.ErrProof, "bind_rejected"},
		{errBusy, "bind_busy"},
		{errState, "bind_state"},
		{errResume, "bind_state"},
		{errPending, "bind_pending"},
		{errPublish, "bind_pending"},
		{errChanged, "bind_changed"},
		{errRelayTimeout, "bind_timeout"},
		{errRelayState, "bind_state"},
	} {
		if errors.Is(err, known.cause) {
			return known.code, known.cause
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "bind_timeout", errors.New("本机绑定操作超时，请稍后重试")
	}
	return "bind_failed", errors.New("绑定操作失败")
}

// Generation distinguishes even a rapid unbind/rebind to the same tenant.
type record struct {
	hostwire.Binding
	Generation string `json:"generation"`
	Enabled    bool   `json:"enabled"`
}

func hostedDir(stateDir string) string { return filepath.Join(stateDir, "hosted") }

func (r record) valid() bool {
	fp, err := hex.DecodeString(r.FP)
	id, idErr := hex.DecodeString(strings.TrimPrefix(r.DeviceID, "dev-"))
	return err == nil && len(fp) == 32 && r.FP == strings.ToLower(r.FP) && r.Generation != "" &&
		strings.HasPrefix(r.DeviceID, "dev-") && idErr == nil && len(id) == 32 && r.DeviceID != r.Peer.DeviceID &&
		hostwire.ValidTenant(r.TenantID) && hostwire.ValidOrigin(r.Server) && r.Peer.Validate() == nil
}

// PreviewBinding validates a local snapshot for display before switching
// services. Resume must still verify it against the actual device identity.
func PreviewBinding(data []byte) (hostwire.Binding, error) {
	var r record
	if jsonv2.Unmarshal(data, &r, jsonv2.RejectUnknownMembers(true)) != nil || !r.Enabled || !r.valid() {
		return hostwire.Binding{}, errResume
	}
	return r.Binding, nil
}

func readRecord(dir, name string) (record, error) {
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return record{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 16<<10 || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return record{}, errState
	}
	data, err := atomicfile.ReadFile(path)
	var r record
	if err != nil || json.Unmarshal(data, &r) != nil {
		return record{}, errState
	}
	return r, nil
}

func writeRecord(dir, name string, r record) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return errState
	}
	f, err := os.CreateTemp(dir, ".binding-")
	if err != nil {
		return errState
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err != nil || cerr != nil {
		return errState
	}
	if err := atomicfile.Replace(f.Name(), filepath.Join(dir, name)); err != nil {
		return errState
	}
	return nil
}

func ensureHostedDir(dir string) error {
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return errState
	}
	if err := privdir.Ensure(dir); err != nil {
		return errState
	}
	return nil
}

func stateFailure(err, fallback error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return fallback
}

func lockState(ctx context.Context, dir string) (*os.File, error) {
	if err := ensureHostedDir(dir); err != nil {
		return nil, errState
	}
	lock, err := filelock.Acquire(ctx, filepath.Join(dir, "binding.lock"))
	if err != nil {
		return nil, stateFailure(err, errState)
	}
	return lock, nil
}

// Always take the operation lock before the state lock. A second CLI should
// report contention promptly while the first is waiting for the server.
func lockBind(ctx context.Context, dir string) (*os.File, error) {
	if err := ensureHostedDir(dir); err != nil {
		return nil, err
	}
	try, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	op, err := filelock.Acquire(try, filepath.Join(dir, bindLock))
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, errBusy
	}
	if err != nil {
		return nil, stateFailure(err, errState)
	}
	return op, nil
}

func prepareReceipt(ctx context.Context, dir string, pending record) error {
	state, err := lockState(ctx, dir)
	if err != nil {
		return err
	}
	defer state.Close()
	previous, err := readRecord(dir, receiptFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errState
	}
	if previous.valid() {
		return errPending
	}
	return writeRecord(dir, receiptFile, pending)
}

// Unbind may run in another process. The operation lock keeps the receipt path
// reserved, so deletion during the request can cancel a stalled HTTP exchange.
// The generation check under binding.lock still decides publication.
func redeem(ctx context.Context, dir string, link hostwire.Link, id *device.Identity, name string) (hostwire.Binding, error) {
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-request.Done():
				return
			case <-tick.C:
				if _, err := os.Lstat(filepath.Join(dir, receiptFile)); errors.Is(err, os.ErrNotExist) {
					cancel()
					return
				}
			}
		}
	}()
	return hostwire.Redeem(request, link, id, name)
}

// Bind holds only the operation lock during redemption. Unbind can invalidate
// the pending generation under the state lock while the network is stalled.
func Bind(ctx context.Context, stateDir string, link hostwire.Link, name string) (hostwire.Binding, error) {
	var empty hostwire.Binding
	dir := hostedDir(stateDir)
	op, err := lockBind(ctx, dir)
	if err != nil {
		return empty, err
	}
	defer op.Close()
	id, err := device.LoadIdentity(ctx, stateDir)
	if err != nil {
		return empty, stateFailure(err, errState)
	}
	pending := record{Generation: rand.Text(), Binding: hostwire.Binding{Server: link.Server, FP: link.FP, DeviceID: id.ID}}
	if err := prepareReceipt(ctx, dir, pending); err != nil {
		return empty, err
	}
	b, redeemErr := redeem(ctx, dir, link, id, name)
	lock, err := lockState(ctx, dir)
	if err != nil {
		return empty, err
	}
	defer lock.Close()
	current, err := readRecord(dir, receiptFile)
	if err != nil || current.Generation != pending.Generation {
		return empty, errChanged
	}
	if redeemErr != nil {
		// Leave an existing binding available to both the watcher and --resume.
		if err := os.Remove(filepath.Join(dir, receiptFile)); err != nil {
			return empty, errState
		}
		return empty, redeemErr
	}
	pending.Binding, pending.Enabled = b, true
	if err := writeRecord(dir, receiptFile, pending); err != nil {
		return empty, err
	}
	return publish(dir, pending)
}

func publish(dir string, r record) (hostwire.Binding, error) {
	if err := atomicfile.Replace(filepath.Join(dir, receiptFile), filepath.Join(dir, bindingFile)); err != nil {
		return hostwire.Binding{}, errPublish
	}
	return r.Binding, nil
}

// Resume finishes an interrupted publication with the original device identity.
func Resume(ctx context.Context, stateDir string) (hostwire.Binding, error) {
	dir := hostedDir(stateDir)
	lock, err := lockState(ctx, dir)
	if err != nil {
		return hostwire.Binding{}, err
	}
	defer lock.Close()
	r, err := readRecord(dir, receiptFile)
	active := errors.Is(err, os.ErrNotExist)
	if active {
		r, err = readRecord(dir, bindingFile)
	}
	if err != nil || !r.Enabled || !r.valid() {
		return hostwire.Binding{}, errResume
	}
	id, err := device.LoadIdentity(ctx, stateDir)
	if err != nil || r.DeviceID != id.ID {
		return hostwire.Binding{}, stateFailure(err, errResume)
	}
	if active {
		return r.Binding, nil
	}
	return publish(dir, r)
}

// Unbind removes local authorization even if the stored binding is damaged.
// Wait for the running relay to release its lock before acknowledging success.
func Unbind(ctx context.Context, stateDir string) (hostwire.Binding, error) {
	dir := hostedDir(stateDir)
	lock, err := lockState(ctx, dir)
	if err != nil {
		return hostwire.Binding{}, err
	}
	defer lock.Close()
	r, _ := readRecord(dir, bindingFile)
	for _, name := range []string{bindingFile, receiptFile} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return hostwire.Binding{}, errState
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	relay, err := filelock.Acquire(ctx, filepath.Join(dir, runtimeLock))
	if errors.Is(err, context.DeadlineExceeded) {
		return hostwire.Binding{}, errRelayTimeout
	}
	if err != nil {
		return hostwire.Binding{}, errRelayState
	}
	relay.Close()
	if !r.valid() {
		return hostwire.Binding{}, nil
	}
	return r.Binding, nil
}
