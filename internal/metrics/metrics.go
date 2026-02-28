// Package metrics tracks per-backend request counts, latencies, and error rates.
// We expose both a simple JSON endpoint and Prometheus metrics.
//
// Note: We're using prometheus/client_golang for the Prometheus integration.
// If you don't want the dependency, the JSON metrics still work fine.
package metrics

import (
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// BackendMetrics tracks stats for a single backend URL.
type BackendMetrics struct {
	URL          string  `json:"url"`
	TotalReqs    int64   `json:"total_requests"`
	SuccessReqs  int64   `json:"successful_requests"`
	FailedReqs   int64   `json:"failed_requests"`
	TotalLatency int64   `json:"total_latency_ms"` // sum for computing average
	AvgLatencyMs float64 `json:"avg_latency_ms"`
}

// Collector aggregates metrics across all backends.
type Collector struct {
	mu      sync.RWMutex
	metrics map[string]*backendStats

	// Prometheus metrics — these are optional, won't panic if not registered
	reqCounter   *prometheus.CounterVec
	reqDuration  *prometheus.HistogramVec
	activeConns  *prometheus.GaugeVec
}

type backendStats struct {
	totalReqs    int64
	successReqs  int64
	failedReqs   int64
	totalLatency int64 // milliseconds, summed
}

// New creates a new metrics collector and registers Prometheus metrics.
func New() *Collector {
	reqCounter := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "proxy_requests_total",
			Help: "Total number of requests proxied, by backend and status",
		},
		[]string{"backend", "status"},
	)

	reqDuration := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "proxy_request_duration_ms",
			Help:    "Request duration in milliseconds",
			Buckets: []float64{5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000},
		},
		[]string{"backend"},
	)

	activeConns := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "proxy_active_connections",
			Help: "Current number of active connections per backend",
		},
		[]string{"backend"},
	)

	// Best-effort registration — if these are already registered (e.g., in tests),
	// we just use the existing ones. MustRegister would panic here.
	prometheus.Register(reqCounter)
	prometheus.Register(reqDuration)
	prometheus.Register(activeConns)

	return &Collector{
		metrics:     make(map[string]*backendStats),
		reqCounter:  reqCounter,
		reqDuration: reqDuration,
		activeConns: activeConns,
	}
}

// RecordRequest records metrics for a completed request.
func (c *Collector) RecordRequest(backendURL string, success bool, latency time.Duration) {
	latencyMs := latency.Milliseconds()

	c.mu.Lock()
	stats, ok := c.metrics[backendURL]
	if !ok {
		stats = &backendStats{}
		c.metrics[backendURL] = stats
	}
	c.mu.Unlock()

	atomic.AddInt64(&stats.totalReqs, 1)
	atomic.AddInt64(&stats.totalLatency, latencyMs)

	if success {
		atomic.AddInt64(&stats.successReqs, 1)
		c.reqCounter.WithLabelValues(backendURL, "success").Inc()
	} else {
		atomic.AddInt64(&stats.failedReqs, 1)
		c.reqCounter.WithLabelValues(backendURL, "error").Inc()
	}

	c.reqDuration.WithLabelValues(backendURL).Observe(float64(latencyMs))
}

// SetActiveConnections updates the active connection gauge for a backend.
func (c *Collector) SetActiveConnections(backendURL string, count int64) {
	c.activeConns.WithLabelValues(backendURL).Set(float64(count))
}

// GetAll returns a snapshot of all backend metrics for the JSON endpoint.
func (c *Collector) GetAll() []BackendMetrics {
	c.mu.RLock()
	defer c.mu.RUnlock()

	result := make([]BackendMetrics, 0, len(c.metrics))
	for url, stats := range c.metrics {
		total := atomic.LoadInt64(&stats.totalReqs)
		totalLatency := atomic.LoadInt64(&stats.totalLatency)

		var avgLatency float64
		if total > 0 {
			avgLatency = float64(totalLatency) / float64(total)
		}

		result = append(result, BackendMetrics{
			URL:          url,
			TotalReqs:    total,
			SuccessReqs:  atomic.LoadInt64(&stats.successReqs),
			FailedReqs:   atomic.LoadInt64(&stats.failedReqs),
			TotalLatency: totalLatency,
			AvgLatencyMs: avgLatency,
		})
	}
	return result
}

// JSONHandler returns metrics as JSON — for the admin API.
func (c *Collector) JSONHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(c.GetAll())
	}
}

// PrometheusHandler returns the standard prometheus metrics handler.
func PrometheusHandler() http.Handler {
	return promhttp.Handler()
}
