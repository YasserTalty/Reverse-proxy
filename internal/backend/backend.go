// Package backend provides the core data models and server pool management
// for the reverse proxy. Think of this as the "source of truth" for what
// backends exist and whether they're healthy.
package backend

import (
	"encoding/json"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

// Backend represents a single upstream server. The mux protects Alive and
// CurrentConns since multiple goroutines (health checker + request handlers)
// touch these fields concurrently.
//
// We store the ReverseProxy here to avoid recreating it on every request —
// that was a painful lesson from an early benchmark run.
type Backend struct {
	URL          *url.URL `json:"url"`
	Alive        bool     `json:"alive"`
	CurrentConns int64    `json:"current_connections"`

	// Circuit breaker state
	FailureCount    int64     `json:"failure_count"`
	LastFailureTime time.Time `json:"last_failure_time,omitempty"`

	// Weight for future weighted load balancing
	// TODO: implement weighted round-robin when we have heterogeneous hardware
	Weight int `json:"weight"`

	mux sync.RWMutex
}

// NewBackend creates a backend from a raw URL string. Returns an error if
// the URL is unparseable — better to fail at config load than at request time.
func NewBackend(rawURL string) (*Backend, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	return &Backend{
		URL:    u,
		Alive:  true, // assume alive until proven otherwise
		Weight: 1,
	}, nil
}

// IsAlive returns the current alive status in a thread-safe way.
func (b *Backend) IsAlive() bool {
	b.mux.RLock()
	defer b.mux.RUnlock()
	return b.Alive
}

// SetAlive updates the alive status. Exported so the health checker can call it.
func (b *Backend) SetAlive(alive bool) {
	b.mux.Lock()
	defer b.mux.Unlock()
	b.Alive = alive
}

// IncrementConnections atomically increments the active connection count.
// Called before forwarding a request to this backend.
func (b *Backend) IncrementConnections() {
	atomic.AddInt64(&b.CurrentConns, 1)
}

// DecrementConnections atomically decrements the active connection count.
// Always called in a defer after IncrementConnections.
func (b *Backend) DecrementConnections() {
	atomic.AddInt64(&b.CurrentConns, -1)
}

// GetConnections returns the current connection count. Using atomic load
// so we don't need to hold the mutex just for a read.
func (b *Backend) GetConnections() int64 {
	return atomic.LoadInt64(&b.CurrentConns)
}

// RecordFailure increments the failure counter and timestamps it.
// Used by the circuit breaker logic to track repeated failures.
func (b *Backend) RecordFailure() {
	b.mux.Lock()
	defer b.mux.Unlock()
	b.FailureCount++
	b.LastFailureTime = time.Now()
}

// ResetFailures clears the circuit breaker state when a backend recovers.
func (b *Backend) ResetFailures() {
	b.mux.Lock()
	defer b.mux.Unlock()
	b.FailureCount = 0
	b.LastFailureTime = time.Time{}
}

// GetFailureCount returns the number of consecutive failures.
func (b *Backend) GetFailureCount() int64 {
	b.mux.RLock()
	defer b.mux.RUnlock()
	return b.FailureCount
}

// MarshalJSON provides a custom JSON representation that includes the URL string
// instead of the url.URL struct (which serializes weirdly by default).
func (b *Backend) MarshalJSON() ([]byte, error) {
	b.mux.RLock()
	defer b.mux.RUnlock()

	type Alias struct {
		URL          string    `json:"url"`
		Alive        bool      `json:"alive"`
		CurrentConns int64     `json:"current_connections"`
		FailureCount int64     `json:"failure_count"`
		LastFailure  time.Time `json:"last_failure_time,omitempty"`
		Weight       int       `json:"weight"`
	}

	return json.Marshal(Alias{
		URL:          b.URL.String(),
		Alive:        b.Alive,
		CurrentConns: atomic.LoadInt64(&b.CurrentConns),
		FailureCount: b.FailureCount,
		LastFailure:  b.LastFailureTime,
		Weight:       b.Weight,
	})
}

// ServerPool holds all registered backends and the atomic counter used
// for round-robin selection. It's the main shared state of the system.
type ServerPool struct {
	backends []*Backend
	current  uint64 // atomic counter for round-robin

	mu sync.RWMutex // protects backends slice mutations (add/remove)
}

// NewServerPool creates an empty server pool ready to accept backends.
func NewServerPool() *ServerPool {
	return &ServerPool{}
}

// AddBackend appends a backend to the pool. Thread-safe — used by both
// startup config loading and the admin API's POST /backends endpoint.
func (sp *ServerPool) AddBackend(b *Backend) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.backends = append(sp.backends, b)
}

// RemoveBackend removes a backend by URL string. Returns true if found and removed.
// Note: this is O(n) but our backend counts are small enough that it doesn't matter.
func (sp *ServerPool) RemoveBackend(rawURL string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()

	for i, b := range sp.backends {
		if b.URL.String() == rawURL {
			// Swap with last element to avoid shifting — order doesn't matter for RR
			// since we use modulo anyway
			sp.backends[i] = sp.backends[len(sp.backends)-1]
			sp.backends = sp.backends[:len(sp.backends)-1]
			return true
		}
	}
	return false
}

// GetBackends returns a snapshot of the current backend list.
// Callers get a copy of the slice header but the Backend pointers are shared —
// this is intentional since we want callers to see live connection counts.
func (sp *ServerPool) GetBackends() []*Backend {
	sp.mu.RLock()
	defer sp.mu.RUnlock()
	result := make([]*Backend, len(sp.backends))
	copy(result, sp.backends)
	return result
}

// SetBackendStatus finds a backend by URL and updates its alive status.
// Called by the health checker after a ping attempt.
func (sp *ServerPool) SetBackendStatus(u *url.URL, alive bool) {
	sp.mu.RLock()
	defer sp.mu.RUnlock()

	for _, b := range sp.backends {
		if b.URL.String() == u.String() {
			b.SetAlive(alive)
			return
		}
	}
}

// NextIndex atomically increments and returns the next index for round-robin.
// Using atomic here means we don't need a mutex just for counter updates.
func (sp *ServerPool) NextIndex() int {
	return int(atomic.AddUint64(&sp.current, 1))
}

// GetNextRoundRobin returns the next alive backend using round-robin.
// Returns nil if no backends are alive — callers should handle this gracefully.
func (sp *ServerPool) GetNextRoundRobin() *Backend {
	sp.mu.RLock()
	backends := sp.backends
	sp.mu.RUnlock()

	if len(backends) == 0 {
		return nil
	}

	// Try each backend at most once before giving up
	next := sp.NextIndex()
	l := len(backends)
	for i := 0; i < l; i++ {
		idx := (next + i) % l
		if backends[idx].IsAlive() {
			return backends[idx]
		}
	}

	return nil // all backends are down :(
}

// GetNextLeastConnections returns the alive backend with the fewest active connections.
// Falls back gracefully if all backends are down.
func (sp *ServerPool) GetNextLeastConnections() *Backend {
	sp.mu.RLock()
	backends := sp.backends
	sp.mu.RUnlock()

	if len(backends) == 0 {
		return nil
	}

	var best *Backend
	var bestConns int64 = -1

	for _, b := range backends {
		if !b.IsAlive() {
			continue
		}
		conns := b.GetConnections()
		if bestConns == -1 || conns < bestConns {
			best = b
			bestConns = conns
		}
	}

	return best // nil if all down
}

// Stats returns a summary of the pool's current state for the /status endpoint.
func (sp *ServerPool) Stats() PoolStats {
	sp.mu.RLock()
	defer sp.mu.RUnlock()

	stats := PoolStats{
		TotalBackends: len(sp.backends),
	}

	for _, b := range sp.backends {
		if b.IsAlive() {
			stats.ActiveBackends++
		}
	}

	return stats
}

// PoolStats is a snapshot of pool health for the admin API.
type PoolStats struct {
	TotalBackends  int `json:"total_backends"`
	ActiveBackends int `json:"active_backends"`
}
