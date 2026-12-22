package saasmigrate

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

// SwitchPlan previews the grant and input digests while the original node
// can still be serving. Import repeats validation under the original locks
// after the registered service has been suspended.
type SwitchPlan struct {
	Registration hostwire.Binding
	Result
	Reuse               bool
	Node                string
	Gateway             bool
	Ingress             bool
	RootToShare         bool
	destination, origin string
	inputs              map[string]string
}

func PlanSwitch(source, destination, origin string) (SwitchPlan, error) {
	var p SwitchPlan
	root, err := os.UserConfigDir()
	if err != nil || !hostwire.ValidOrigin(origin) || !safePath(root) || !safePath(source) || !safePath(destination) || clean(source) != source || realDirs(source) != nil || !privateDir(source) || realDirs(destination) != nil || overlaps(source, destination) {
		return p, errPath
	}
	root = clean(root)
	if clean(destination) != filepath.Join(root, "xmesh-saas", connectKey(origin)) {
		return p, errDestination
	}
	dir, err := os.OpenRoot(source)
	if err != nil {
		return p, errPath
	}
	defer dir.Close()
	data, err := snapshot(dir)
	if err != nil {
		return p, err
	}
	if data[configFile] == nil {
		return p, errMissing
	}
	cfg, err := config.Parse(data[configFile])
	if err != nil || !cfg.HasRole("agent") {
		return p, errors.New("请核对旧节点的 Agent 角色和 xmesh.yaml")
	}
	p.Node, p.Gateway, p.Ingress = cfg.Node.Name, cfg.HasRole("gateway"), cfg.HasRole("ingress")
	if data[identityFile] != nil {
		f, err := openPrivate(dir, "identity-v2/identity.lock")
		if err != nil || f == nil {
			return p, errIdentityLock
		}
		f.Close()
	}
	if raw := data[bindingFile]; raw != nil {
		p.Registration, err = hostclient.PreviewBinding(raw)
		if err != nil {
			return p, errBinding
		}
		if !strings.EqualFold(p.Registration.Server, origin) {
			return p, errServer
		}
		p.Bound = true
	}
	p.RootToShare = rootOnly(cfg.Agent)
	p.Workspace, err = data.workspace(dir, destination, root, true)
	if err != nil {
		return p, err
	}
	p.Source, p.destination, p.origin = source, destination, origin
	p.inputs = data.digests()
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		if err != nil {
			return p, errDestination
		}
		p.Reuse = true
		if err := p.verify(); err != nil {
			return p, err
		}
		dst, err := os.OpenRoot(destination)
		if err != nil {
			return p, errPath
		}
		defer dst.Close()
		raw, err := readPrivate(dst, receiptFile)
		if err != nil {
			return p, err
		}
		if raw == nil {
			raw, err = readPrivate(dst, bindingFile)
			if err != nil {
				return p, err
			}
		}
		if raw == nil {
			p.Registration = hostwire.Binding{}
		} else {
			p.Registration, err = hostclient.PreviewBinding(raw)
			if err != nil || p.Registration.Server != origin {
				return p, errBinding
			}
		}
	}
	return p, nil
}

// Recheck catches changes during pairing while the classic node is still live.
// Activate also checks the snapshot under the source locks after shutdown.
func (p SwitchPlan) Recheck() error {
	now, err := PlanSwitch(p.Source, p.destination, p.origin)
	if err != nil {
		return err
	}
	if p.Reuse != now.Reuse || p.Result != now.Result || !maps.Equal(p.inputs, now.inputs) ||
		p.Registration.DeviceID != now.Registration.DeviceID || p.Registration.TenantID != now.Registration.TenantID || p.Registration.FP != now.Registration.FP {
		return errChanged
	}
	return nil
}

func (p SwitchPlan) verify() error {
	m, err := verifyBackup(p.destination)
	if err != nil {
		return err
	}
	if m.Source == "" || m.Source != p.Source || m.Origin != p.origin {
		return errDestination
	}
	if m.Result != p.Result || !maps.Equal(m.Inputs, p.inputs) {
		return errChanged
	}
	return nil
}

// Activate tolerates asynchronous service shutdown. Return the source guard
// so the caller can hold it until the handoff to the background process.
func (p SwitchPlan) Activate(ctx context.Context) (func(), error) {
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	imported := p.Reuse
	for {
		var err error
		if !imported {
			_, err = importNode(wait, p.Source, p.destination, p.origin, p.inputs)
			imported = err == nil
		}
		if imported {
			release, lockErr := LockSource(wait, p.destination)
			err = lockErr
			if err == nil {
				if err = p.verify(); err == nil {
					next, e := PlanSwitch(p.Source, p.destination, p.origin)
					if e == nil && maps.Equal(p.inputs, next.inputs) {
						return release, nil
					}
					err = errChanged
				}
				release()
			}
		}
		if !errors.Is(err, errBusy) {
			return nil, err
		}
		select {
		case <-wait.Done():
			return nil, errBusy
		case <-time.After(150 * time.Millisecond):
		}
	}
}
