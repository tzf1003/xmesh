package saaswire

import (
	"regexp"
	"time"
)

// Connector actions take {}. The binding, resource, client and redirect are
// selected by the Agent. The owner cannot supply a token or widen local policy.
func ParseConnector(cmd Command) any {
	switch cmd.Action {
	case "connector.status", "connector.enable", "connector.disable", "connector.reauthorize", "connector.diagnose":
		var empty struct{}
		if Decode(cmd.Input, &empty) {
			return empty
		}
	}
	return nil
}

var connectorDevicePath = regexp.MustCompile(`^/v1/connector/(t-[a-f0-9]{12,64})/(start|poll)$`)

func IsConnectorDevicePath(path, tenant string) bool {
	m := connectorDevicePath.FindStringSubmatch(path)
	return m != nil && (tenant == "" || m[1] == tenant)
}

type ConnectorRequest struct {
	State string `json:"state"`
}
type ConnectorGrant struct {
	State     string     `json:"state"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Code      string     `json:"code,omitempty"`
}

// ConnectorStatus is embedded alongside flat network metrics in both the
// command result and status.connector. Only authorizing carries a consent URL.
type ConnectorStatus struct {
	Enabled          bool       `json:"enabled"`
	Running          bool       `json:"running"`
	Authorized       bool       `json:"authorized"`
	State            string     `json:"state"` // disabled, starting, authorizing, ready, expired, error
	AuthorizationURL string     `json:"authorization_url,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	Error            string     `json:"error,omitempty"`
}
