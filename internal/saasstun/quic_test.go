package saasstun_test

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/saasquic"
	"github.com/tzf1003/xmesh/internal/saasstun"
)

// A separate loopback port models a NAT mapping. A client that falls back to
// its local candidates cannot accidentally satisfy this assertion.
func TestQUICDiscovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(saasquic.WithLoopback(t.Context()), 4*time.Second)
	defer cancel()
	s, err := saasstun.Listen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	server := s.(interface{ Addr() net.Addr }).Addr().(*net.UDPAddr)
	gateway, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.Close()
	deadline, _ := ctx.Deadline()
	if err := gateway.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	id, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	mapping := gateway.LocalAddr().String()
	var endpoint *saasquic.Endpoint
	ready := make(chan error, 1)
	go func() {
		e, err := saasquic.New(ctx, id, mapping)
		endpoint = e
		ready <- err
	}()
	var buf [1024]byte
	n, client, err := gateway.ReadFromUDP(buf[:])
	if err != nil || !client.IP.IsLoopback() {
		t.Fatal("missing local discovery request", err)
	}
	if _, err := gateway.WriteToUDP(buf[:n], server); err != nil {
		t.Fatal(err)
	}
	n, peer, err := gateway.ReadFromUDP(buf[:])
	if err != nil || peer.String() != server.String() {
		t.Fatal("missing Binding response", err)
	}
	if _, err := gateway.WriteToUDP(buf[:n], client); err != nil {
		t.Fatal(err)
	}
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	defer endpoint.Close()
	for !slices.Contains(endpoint.Candidates(), mapping) {
		select {
		case <-ctx.Done():
			t.Fatal("QUIC endpoint did not advertise its mapped port")
		case <-time.After(time.Millisecond):
		}
	}
}
