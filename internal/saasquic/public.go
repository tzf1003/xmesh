package saasquic

import (
	"net/netip"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func publicIP(ip netip.Addr) bool { return saaswire.PublicIP(ip) }
