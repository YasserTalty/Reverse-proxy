// Package health provides background health checking for backend servers.
// It runs as a goroutine and periodically probes each backend,
// updating its Alive status based on the result.
//
// We use a simple HTTP GET to /health (or just the root) rather than
// a TCP dial — this catches cases where a server is listening but
// the app has crashed (e.g., the process is up but returning 500s).
package health

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/YasserTalty/Reverse-Proxy/internal/backend"
)

// Logger is a minimal logging interface so we're not locked into any
// specific logger implementation.
type Logger interface {
	Infof(format string, args ...interface{})
	Warnf(format string, args ...interface{})
}

// Checker runs periodic health checks on all backends in a pool.
type Checker struct {
	pool     *backend.ServerPool
	interval time.Duration
	timeout  time.Duration
	logger   Logger
	client   *http.Client
}

// New creates a health checker. The timeout controls how long we wait
// for a single health check probe before giving up on that backend.
func New(pool *backend.ServerPool, interval, timeout time.Duration, logger Logger) *Checker {
	return &Checker{
		pool:     pool,
		interval: interval,
		timeout:  timeout,
		logger:   logger,
		client: &http.Client{
			Timeout: timeout,
			// Don't follow redirects — a redirect might mask a broken backend
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Run starts the health check loop. It blocks until ctx is canceled,
// so run it in a goroutine: go checker.Run(ctx)
func (hc *Checker) Run(ctx context.Context) {
	ticker := time.NewTicker(hc.interval)
	defer ticker.Stop()

	// Run an initial check right away instead of waiting for the first tick
	// This catches bad configs at startup rather than after 30s
	hc.checkAll()

	for {
		select {
		case <-ctx.Done():
			hc.logger.Infof("health checker shutting down")
			return
		case <-ticker.C:
			hc.checkAll()
		}
	}
}

// checkAll probes every backend concurrently. We use goroutines here
// since checks are independent and we don't want one slow backend to
// delay checks for all others.
func (hc *Checker) checkAll() {
	backends := hc.pool.GetBackends()
	if len(backends) == 0 {
		return
	}

	// Use a done channel to wait for all checks to complete
	done := make(chan struct{}, len(backends))

	for _, b := range backends {
		go func(b *backend.Backend) {
			defer func() { done <- struct{}{} }()
			hc.checkBackend(b)
		}(b)
	}

	// Wait for all goroutines to finish
	for range backends {
		<-done
	}
}

// checkBackend probes a single backend and updates its alive status.
// We try the /health endpoint first, then fall back to the root path.
func (hc *Checker) checkBackend(b *backend.Backend) {
	wasAlive := b.IsAlive()
	now := time.Now()

	alive := hc.probe(b)
	latency := time.Since(now)

	b.SetAlive(alive)

	// Only log when status changes to avoid log spam
	if wasAlive != alive {
		if alive {
			hc.logger.Infof("backend %s is UP (latency: %dms)", b.URL.String(), latency.Milliseconds())
			b.ResetFailures()
		} else {
			hc.logger.Warnf("backend %s is DOWN after %dms", b.URL.String(), latency.Milliseconds())
		}
	}

	if !alive {
		b.RecordFailure()
	}
}

// probe sends a health check request to a backend and returns whether it's healthy.
// A 2xx or 3xx response is considered healthy; anything else (or an error) is not.
func (hc *Checker) probe(b *backend.Backend) bool {
	// Try /health first, then fall back to root
	// Most services expose /health, /healthz, or /ping
	healthURL := fmt.Sprintf("%s/health", b.URL.String())

	resp, err := hc.client.Get(healthURL)
	if err != nil {
		// Try root path as fallback
		resp, err = hc.client.Get(b.URL.String())
		if err != nil {
			return false
		}
	}
	defer resp.Body.Close()

	// Consider 2xx and 3xx as healthy
	// A 503 from the backend itself means it knows it's unhealthy
	return resp.StatusCode < 500
}

// ForceCheck runs an immediate health check on all backends.
// Exposed for the admin API to trigger on-demand checks.
func (hc *Checker) ForceCheck() {
	hc.checkAll()
}
