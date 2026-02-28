package ratelimit

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// bucket is a token bucket for a single client IP
type bucket struct {
	tokens    float64
	lastRefil time.Time
}

// Limiter manages per-IP rate limiting using token buckets
type Limiter struct {
	mu       sync.Mutex
	buckets  map[string]*bucket
	rate     float64 // tokens per second
	capacity float64 // max tokens in bucket

	// cleanup runs periodically to evict stale entries
	cleanupInterval time.Duration
	lastCleanup     time.Time
}

// NewLimiter creates a rate limiter with the given rate and burst capacity.
// e.g., NewLimiter(100, 20) allows 100 req/sec with bursts up to 20.
func NewLimiter(ratePerSec float64, burst float64) *Limiter {
	return &Limiter{
		buckets:         make(map[string]*bucket),
		rate:            ratePerSec,
		capacity:        burst,
		cleanupInterval: 5 * time.Minute,
		lastCleanup:     time.Now(),
	}
}

// Allow returns true if the given IP should be allowed through.
// False means the client is over the rate limit and should receive a 429.
func (l *Limiter) Allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	// Periodic cleanup — not every request, just when it's been a while
	if time.Since(l.lastCleanup) > l.cleanupInterval {
		l.cleanup()
	}

	b, exists := l.buckets[ip]
	if !exists {
		// New client — start them with a full bucket
		l.buckets[ip] = &bucket{
			tokens:    l.capacity,
			lastRefil: time.Now(),
		}
		b = l.buckets[ip]
	}

	// Refill tokens based on elapsed time
	now := time.Now()
	elapsed := now.Sub(b.lastRefil).Seconds()
	b.tokens = min(l.capacity, b.tokens+(elapsed*l.rate))
	b.lastRefil = now

	if b.tokens < 1 {
		return false // rate limited
	}

	b.tokens--
	return true
}

// Middleware returns an HTTP middleware that rate limits by client IP.
func (l *Limiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := extractIP(r)
		if !l.Allow(ip) {
			http.Error(w, "rate limit exceeded — slow down!", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// cleanup removes bucket entries that haven't been used recently.
// Must be called with l.mu held.
func (l *Limiter) cleanup() {
	cutoff := time.Now().Add(-10 * time.Minute)
	for ip, b := range l.buckets {
		if b.lastRefil.Before(cutoff) {
			delete(l.buckets, ip)
		}
	}
	l.lastCleanup = time.Now()
}

// extractIP pulls the real client IP from the request, checking
// X-Forwarded-For and X-Real-IP first (common proxy headers).
func extractIP(r *http.Request) string {
	// Check X-Real-IP first (set by nginx et al)
	if ip := r.Header.Get("X-Real-IP"); ip != "" {
		return ip
	}
	// Fall back to X-Forwarded-For (take the first one, which is the client)
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		// X-Forwarded-For can be "client, proxy1, proxy2"
		// We want the leftmost (original client) IP
		for i := 0; i < len(forwarded); i++ {
			if forwarded[i] == ',' {
				return forwarded[:i]
			}
		}
		return forwarded
	}
	// Fall back to RemoteAddr — strip the port
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr // just return as-is if parse fails
	}
	return host
}

func min(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
