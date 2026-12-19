package device

import "time"

// PeerView describes the current paths and identity of a peer.
type PeerView struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Address         string   `json:"address"`
	Tags            []string `json:"tags"`
	Online          bool     `json:"online"`
	OS              string   `json:"os"`
	Relay           string   `json:"relay,omitempty"`
	Direct          bool     `json:"direct"`
	Fingerprint     string   `json:"fingerprint,omitempty"`
	Paths           []Path   `json:"paths,omitempty"`
	ActivePath      PathKind `json:"active_path,omitempty"`
	ConnectionState string   `json:"connection_state,omitempty"`
	// ActiveDirection says which end dialed the active connection: "outgoing" or "incoming".
	ActiveDirection string `json:"active_direction,omitempty"`
	// PeerQuality is the device's own report of the paths it dials to this end, for display.
	PeerQuality []PeerQuality `json:"peer_quality,omitempty"`
	// Links lists the carriers to the device, the one this end dialed first.
	Links       []LinkView `json:"links,omitempty"`
	DisplayName string     `json:"display_name,omitempty"`
}

// LinkView is one carrier to a device and the path it runs on.
type LinkView struct {
	Kind    PathKind `json:"kind"`
	Address string   `json:"address"`
	// Direction says which end dialed it: "outgoing" (this end is the client) or "incoming" (the server).
	Direction string `json:"direction"`
	// Draining marks a carrier about to close because a newer one took its slot.
	Draining bool `json:"draining,omitempty"`
	// Suspect marks a carrier that has gone quiet; its sessions prefer another carrier.
	Suspect  bool      `json:"suspect,omitempty"`
	Sessions int       `json:"sessions"`
	Since    time.Time `json:"since"`
}
