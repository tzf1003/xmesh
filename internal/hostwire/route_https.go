package hostwire

import (
	"context"
	"sync"
	"time"
)

type httpsKey struct{}

// WithHTTPS forces HTTPS polling for this context, including IP and localhost
// origins. It leaves the enrolled device TLS policy unchanged.
func WithHTTPS(ctx context.Context) context.Context {
	return context.WithValue(ctx, httpsKey{}, true)
}

// The client creates a new transport on each reconnect. Keep only origin and
// path state across those attempts, independent of device credentials.
type pathState struct {
	retryAt time.Time
	polling bool
}

var paths = struct {
	sync.Mutex
	byServer map[string]pathState
}{byServer: make(map[string]pathState)}

// Compatibility reports whether the last successful device request used
// HTTPS polling at this exact binding origin.
func Compatibility(server string) bool {
	paths.Lock()
	defer paths.Unlock()
	return paths.byServer[server].polling
}

func skipUpgrade(server string) bool {
	paths.Lock()
	defer paths.Unlock()
	return time.Now().Before(paths.byServer[server].retryAt)
}

func deferUpgrade(server string) {
	paths.Lock()
	defer paths.Unlock()
	p := paths.byServer[server]
	p.retryAt = time.Now().Add(45 * time.Second)
	storePath(server, p)
}

func recordPath(server string, polling bool) {
	paths.Lock()
	defer paths.Unlock()
	p := paths.byServer[server]
	p.polling = polling
	if !polling && !time.Now().Before(p.retryAt) {
		delete(paths.byServer, server)
		return
	}
	storePath(server, p)
}

func storePath(server string, p pathState) {
	if _, exists := paths.byServer[server]; !exists && len(paths.byServer) >= 128 {
		for key := range paths.byServer {
			delete(paths.byServer, key)
			break
		}
	}
	paths.byServer[server] = p
}
