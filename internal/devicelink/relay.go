package devicelink

import (
	"github.com/tzf1003/xmesh/internal/device"
)

// MaintainRelay starts one outbound, pinned carrier even before any tool is
// called. A server accepting this path never dials an address supplied by a peer.
// A new binding always gets a new manager with its own trust directory.
func (m *Manager) MaintainRelay(peerID, address string) error {
	generation, enabled := m.opts.Directory.Provider(device.ServerRelay)
	if !enabled || m.rank(device.ServerRelay) < 0 || address == "" {
		return device.ErrStalePath
	}
	p, err := m.peer(peerID)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.relay != nil && p.relay.Address != address {
		return device.ErrStalePath
	}
	p.relay = &device.Path{Kind: device.ServerRelay, Address: address, ProviderGeneration: generation}
	p.signalLocked()
	return nil
}

// RecheckTrust applies a persisted revocation before the management request
// returns, including for carriers that are currently resuming a session.
func (m *Manager) RecheckTrust() { m.reauthorize() }
