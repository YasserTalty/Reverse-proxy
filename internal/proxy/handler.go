// Package proxy implements the core HTTP reverse proxy handler.
// It receives incoming requests, picks a backend via the load balancer,
// forwards the request, and handles errors gracefully.
package proxy

import (
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/YasserTalty/Reverse-Proxy/internal/backend"
	"github.com/YasserTalty/Reverse-Proxy/internal/metrics"
)

// Strategy defines the load balancing algorithm to use.
type Strategy string

const (
	StrategyRoundRobin      Strategy = "round-robin"
	StrategyLeastConnections Strategy = "least-conn"
)

// Handler is the main proxy HTTP handler. It implements http.Handler.
type Handler struct {
	pool     *backend.ServerPool
	strategy Strategy
	metrics  *metrics.Collector
	debug    bool
}

// New creates a proxy handler with the given server pool and strategy.
func New(pool *backend.ServerPool, strategy Strategy, m *metrics.Collector, debug bool) *Handler {
	return &Handler{
		pool:     pool,
		strategy: strategy,
		metrics:  m,
		debug:    debug,
	}
}

// ServeHTTP handles an incoming request by selecting a backend and proxying to it.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Add request ID for tracing — makes it much easier to correlate logs
	requestID := r.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = generateRequestID()
		r.Header.Set("X-Request-ID", requestID)
	}

	// Always echo the request ID back to the client
	w.Header().Set("X-Request-ID", requestID)

	// Pick a backend based on strategy
	peer := h.selectBackend()
	if peer == nil {
		// All backends are dead — not much we can do
		http.Error(w, "service unavailable: no healthy backends", http.StatusServiceUnavailable)
		log.Printf("[%s] 503 - no healthy backends available", requestID)
		return
	}

	if h.debug {
		log.Printf("[%s] routing to %s", requestID, peer.URL.String())
	}

	// Track connection count for this backend
	peer.IncrementConnections()
	defer peer.DecrementConnections()

	// Record metrics after request completes
	start := time.Now()
	rw := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}

	defer func() {
		latency := time.Since(start)
		success := rw.statusCode < 500
		h.metrics.RecordRequest(peer.URL.String(), success, latency)
		h.metrics.SetActiveConnections(peer.URL.String(), peer.GetConnections())
	}()

	// Create the reverse proxy for this backend
	proxy := h.buildProxy(peer, requestID)
	proxy.ServeHTTP(rw, r)
}

// selectBackend picks the next backend based on the configured strategy.
func (h *Handler) selectBackend() *backend.Backend {
	switch h.strategy {
	case StrategyLeastConnections:
		return h.pool.GetNextLeastConnections()
	default:
		// Default to round-robin — it's simple and works well enough
		return h.pool.GetNextRoundRobin()
	}
}

// buildProxy creates an httputil.ReverseProxy configured for the given backend.
// We create a new one per request rather than caching them because the
// director closure captures the target URL cleanly this way.
//
// NOTE: For very high traffic, consider caching proxies per backend URL.
// This is fine for our current load but might be worth optimizing later.
// TODO: benchmark this and potentially cache proxy instances in the backend struct
func (h *Handler) buildProxy(b *backend.Backend, requestID string) *httputil.ReverseProxy {
	proxy := httputil.NewSingleHostReverseProxy(b.URL)

	// Customize the director to set proper headers
	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)

		// Add/preserve X-Forwarded-For so backends know the original client IP
		if clientIP := req.Header.Get("X-Forwarded-For"); clientIP != "" {
			req.Header.Set("X-Forwarded-For", clientIP+", "+req.RemoteAddr)
		} else {
			req.Header.Set("X-Forwarded-For", req.RemoteAddr)
		}

		req.Header.Set("X-Forwarded-Host", req.Host)
		req.Header.Set("X-Proxy-Request-ID", requestID)

		// Make sure we're using the context from the original request
		// so client disconnects propagate to the backend
		*req = *req.WithContext(req.Context())
	}

	// Custom error handler to mark backends as dead on connection errors
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		// Context canceled means the client disconnected — not the backend's fault
		if r.Context().Err() != nil {
			if h.debug {
				log.Printf("[%s] client disconnected: %v", requestID, r.Context().Err())
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		}

		log.Printf("[ERROR] backend %s failed for request %s: %v",
			b.URL.String(), requestID, err)

		// Mark backend as potentially dead — health checker will confirm
		b.SetAlive(false)
		b.RecordFailure()

		// Return a useful error to the client
		http.Error(w,
			fmt.Sprintf("backend error: %v", err),
			http.StatusBadGateway)
	}

	// Set a reasonable response timeout
	// TODO: make this configurable per-backend rather than global
	proxy.ModifyResponse = func(resp *http.Response) error {
		// Add a header so clients can see which backend handled the request
		// Useful for debugging, remove in production if you care about info leakage
		resp.Header.Set("X-Served-By", b.URL.Host)
		return nil
	}

	return proxy
}

// responseWriter wraps http.ResponseWriter to capture the status code
// so we can record it in metrics.
type responseWriter struct {
	http.ResponseWriter
	statusCode int
	written    bool
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.statusCode = code
	rw.written = true
	rw.ResponseWriter.WriteHeader(code)
}

// generateRequestID creates a simple request ID based on timestamp.
// Not globally unique but good enough for single-node debugging.
// TODO: use a proper UUID library if we need cross-node correlation
func generateRequestID() string {
	return fmt.Sprintf("%x", time.Now().UnixNano())
}

// ParseURL is a helper that panics on invalid URLs — useful for tests
// and config loading where bad URLs are programmer errors, not runtime errors.
func ParseURL(rawURL string) *url.URL {
	u, err := url.Parse(rawURL)
	if err != nil {
		panic(fmt.Sprintf("invalid URL %q: %v", rawURL, err))
	}
	return u
}
