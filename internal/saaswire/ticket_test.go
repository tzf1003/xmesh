package saaswire

import (
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
)

func TestTicketBindings(t *testing.T) {
	issuer, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	other, _ := device.NewIdentity()
	now := time.Now()
	c := Claims{Caller: "desktop", Target: "workstation", Tenant: "team", Alias: "workstation", Purpose: "call", Client: "approved", Scopes: []string{"devices:read", "fs:read:*"}}
	ticket, err := Issue(issuer, c, now)
	if err != nil {
		t.Fatal(err)
	}
	pub := issuer.Document("service")
	if ticket.Verify(pub, c.Tenant, c.Caller, c.Target, now) != nil {
		t.Fatal("valid ticket")
	}
	for name, fn := range map[string]func() error{
		"expired": func() error { return ticket.Verify(pub, c.Tenant, c.Caller, c.Target, now.Add(TicketLife)) },
		"tenant":  func() error { return ticket.Verify(pub, "other", c.Caller, c.Target, now) },
		"caller":  func() error { return ticket.Verify(pub, c.Tenant, "other", c.Target, now) },
		"target":  func() error { return ticket.Verify(pub, c.Tenant, c.Caller, "other", now) },
		"issuer":  func() error { return ticket.Verify(other.Document("service"), c.Tenant, c.Caller, c.Target, now) },
		"scope": func() error {
			bad := ticket
			bad.Claims.Scopes = []string{"devices:read", "fs:*"}
			return bad.Verify(pub, c.Tenant, c.Caller, c.Target, now)
		},
		"protocol": func() error {
			bad := ticket
			bad.Claims.Version = "2"
			return bad.Verify(pub, c.Tenant, c.Caller, c.Target, now)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if fn() == nil {
				t.Fatal("ticket must be rejected")
			}
		})
	}
}
