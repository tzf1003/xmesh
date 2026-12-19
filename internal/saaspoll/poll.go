// Package saaspoll carries one XMesh device TLS stream over same-origin HTTPS
// requests. The outer capability identifies a stream only. The inner device
// listener authenticates both endpoints and enforces the bound device routes.
package saaspoll

import (
	"net/http"
	"strconv"
	"time"
)

// Path is the only endpoint used for creation, pull, push and teardown.
const Path = "/v1/device-poll"

// There is one unacknowledged block in each direction. A push carries its
// sequence and receives an ACK. A pull acknowledges the last delivered block
// and receives the next sequence, or the same sequence on a 204 heartbeat.
const (
	opHeader   = "X-Xmesh-Poll"
	seqHeader  = "X-Xmesh-Seq"
	ackHeader  = "X-Xmesh-Ack"
	mediaType  = "application/octet-stream"
	blockSize  = 32 << 10
	keySize    = 32
	maxStreams = 256
	pollWait   = 20 * time.Second
	firstByte  = 12 * time.Second
	idleLimit  = 90 * time.Second
	writeLimit = 8 * time.Second
)

func single(h http.Header, key string) string {
	if vs := h.Values(key); len(vs) == 1 {
		return vs[0]
	}
	return ""
}

func number(h http.Header, key string) (uint64, bool) {
	s := single(h, key)
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil && strconv.FormatUint(n, 10) == s
}
