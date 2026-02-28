// Package admin provides the management HTTP API for the proxy.
// It runs on a separate port so it can be firewalled off from public traffic.
//
// Endpoints:
//   GET  /status       - Pool status summary
//   GET  /backends     - List all backends
//   POST /backends     - Add a backend
//   DELETE /backends   - Remove a backend
//   POST /health-check - Trigger an immediate health check
//   POST /reset/:url   - Reset circuit breaker for a backend
//   GET  /metrics      - JSON metrics
//   GET  /metrics/prom - Prometheus metrics
//   GET  /dashboard    - HTML status dashboard
package admin

import (
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/YasserTalty/Reverse-Proxy/internal/backend"
	"github.com/YasserTalty/Reverse-Proxy/internal/health"
	"github.com/YasserTalty/Reverse-Proxy/internal/metrics"
)

// Server is the admin API HTTP server.
type Server struct {
	pool    *backend.ServerPool
	checker *health.Checker
	metrics *metrics.Collector
	mux     *http.ServeMux
}

// New creates a new admin server and registers all routes.
func New(pool *backend.ServerPool, checker *health.Checker, m *metrics.Collector) *Server {
	s := &Server{
		pool:    pool,
		checker: checker,
		metrics: m,
		mux:     http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/status", s.handleStatus)
	s.mux.HandleFunc("/backends", s.handleBackends)
	s.mux.HandleFunc("/health-check", s.handleForceHealthCheck)
	s.mux.HandleFunc("/metrics", s.metrics.JSONHandler())
	s.mux.HandleFunc("/metrics/prom", metrics.PrometheusHandler().ServeHTTP)
	s.mux.HandleFunc("/dashboard", s.handleDashboard)

	// Catch-all 404
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/dashboard", http.StatusFound)
	})
}

// ServeHTTP implements http.Handler so Server can be used directly.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Simple request logging for the admin API
	log.Printf("[ADMIN] %s %s", r.Method, r.URL.Path)
	s.mux.ServeHTTP(w, r)
}

// handleStatus returns a high-level summary of the pool.
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	stats := s.pool.Stats()
	backends := s.pool.GetBackends()

	type response struct {
		TotalBackends  int              `json:"total_backends"`
		ActiveBackends int              `json:"active_backends"`
		Backends       []*backend.Backend `json:"backends"`
	}

	writeJSON(w, http.StatusOK, response{
		TotalBackends:  stats.TotalBackends,
		ActiveBackends: stats.ActiveBackends,
		Backends:       backends,
	})
}

// handleBackends handles GET (list), POST (add), and DELETE (remove).
func (s *Server) handleBackends(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.pool.GetBackends())

	case http.MethodPost:
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf("invalid JSON: %v", err), http.StatusBadRequest)
			return
		}
		if req.URL == "" {
			http.Error(w, "url is required", http.StatusBadRequest)
			return
		}

		b, err := backend.NewBackend(req.URL)
		if err != nil {
			http.Error(w, fmt.Sprintf("invalid URL %q: %v", req.URL, err), http.StatusBadRequest)
			return
		}

		s.pool.AddBackend(b)
		log.Printf("[ADMIN] added backend: %s", req.URL)

		// Run a health check on the new backend right away
		// (the health checker will pick it up on the next tick, but why wait)
		go s.checker.ForceCheck()

		writeJSON(w, http.StatusCreated, b)

	case http.MethodDelete:
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, fmt.Sprintf("invalid JSON: %v", err), http.StatusBadRequest)
			return
		}

		if !s.pool.RemoveBackend(req.URL) {
			http.Error(w, fmt.Sprintf("backend %q not found", req.URL), http.StatusNotFound)
			return
		}

		log.Printf("[ADMIN] removed backend: %s", req.URL)
		writeJSON(w, http.StatusOK, map[string]string{"status": "removed", "url": req.URL})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleForceHealthCheck triggers an immediate health check of all backends.
func (s *Server) handleForceHealthCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST to trigger a health check", http.StatusMethodNotAllowed)
		return
	}

	go s.checker.ForceCheck()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "health check triggered"})
}

// handleDashboard serves a simple HTML dashboard showing backend status.
// Nothing fancy — just a table with auto-refresh. Real dashboards use Grafana.
func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	type templateData struct {
		Backends       []*backend.Backend
		Stats          backend.PoolStats
		MetricsData    []metrics.BackendMetrics
		RefreshSeconds int
		GeneratedAt    string
	}

	data := templateData{
		Backends:       s.pool.GetBackends(),
		Stats:          s.pool.Stats(),
		MetricsData:    s.metrics.GetAll(),
		RefreshSeconds: 5,
		GeneratedAt:    time.Now().Format(time.RFC1123),
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := dashboardTemplate.Execute(w, data); err != nil {
		log.Printf("[ADMIN] dashboard template error: %v", err)
	}
}

// writeJSON is a tiny helper to send JSON responses consistently.
func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("[ADMIN] failed to encode response: %v", err)
	}
}

// dashboardTemplate is the HTML template for the status dashboard.
// Keeping it in-process avoids needing static file serving.
var dashboardTemplate = template.Must(template.New("dashboard").Funcs(template.FuncMap{
	"statusClass": func(alive bool) string {
		if alive {
			return "alive"
		}
		return "dead"
	},
	"statusText": func(alive bool) string {
		if alive {
			return "● HEALTHY"
		}
		return "● UNHEALTHY"
	},
	"join": strings.Join,
	"proxyName": func() string {
		return "go-proxy"
	},
}).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta http-equiv="refresh" content="{{ .RefreshSeconds }}">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>go-proxy | Dashboard</title>
    <style>
        * { box-sizing: border-box; margin: 0; padding: 0; }
        body {
            font-family: 'SF Mono', 'Fira Code', monospace;
            background: #0d1117;
            color: #c9d1d9;
            padding: 2rem;
            min-height: 100vh;
        }
        h1 { color: #58a6ff; font-size: 1.5rem; margin-bottom: 0.25rem; }
        .subtitle { color: #8b949e; font-size: 0.875rem; margin-bottom: 2rem; }
        .stats-bar {
            display: flex;
            gap: 1.5rem;
            margin-bottom: 2rem;
        }
        .stat {
            background: #161b22;
            border: 1px solid #30363d;
            border-radius: 6px;
            padding: 1rem 1.5rem;
        }
        .stat-value { font-size: 2rem; font-weight: bold; color: #58a6ff; }
        .stat-label { font-size: 0.75rem; color: #8b949e; text-transform: uppercase; }
        table {
            width: 100%;
            border-collapse: collapse;
            margin-bottom: 2rem;
        }
        th {
            background: #161b22;
            color: #8b949e;
            font-size: 0.75rem;
            text-transform: uppercase;
            letter-spacing: 0.05em;
            padding: 0.75rem 1rem;
            text-align: left;
            border-bottom: 1px solid #30363d;
        }
        td {
            padding: 0.75rem 1rem;
            border-bottom: 1px solid #21262d;
            font-size: 0.875rem;
        }
        tr:hover td { background: #161b22; }
        .alive { color: #3fb950; }
        .dead { color: #f85149; }
        .section-title {
            color: #8b949e;
            font-size: 0.75rem;
            text-transform: uppercase;
            letter-spacing: 0.05em;
            margin-bottom: 0.75rem;
        }
        .footer { color: #8b949e; font-size: 0.75rem; margin-top: 2rem; }
        .badge {
            display: inline-block;
            padding: 0.2rem 0.5rem;
            border-radius: 3px;
            font-size: 0.75rem;
            font-weight: bold;
        }
        .badge-green { background: #0d4429; color: #3fb950; }
        .badge-red { background: #3d1a1a; color: #f85149; }
    </style>
</head>
<body>
    <h1>⚡ go-proxy</h1>
    <p class="subtitle">Reverse Proxy Dashboard &mdash; auto-refreshes every {{ .RefreshSeconds }}s</p>

    <div class="stats-bar">
        <div class="stat">
            <div class="stat-value">{{ .Stats.TotalBackends }}</div>
            <div class="stat-label">Total Backends</div>
        </div>
        <div class="stat">
            <div class="stat-value">{{ .Stats.ActiveBackends }}</div>
            <div class="stat-label">Healthy</div>
        </div>
        <div class="stat">
            <div class="stat-value">{{ len .Backends }}</div>
            <div class="stat-label">Registered</div>
        </div>
    </div>

    <p class="section-title">Backend Status</p>
    <table>
        <thead>
            <tr>
                <th>URL</th>
                <th>Status</th>
                <th>Active Conns</th>
                <th>Failures</th>
            </tr>
        </thead>
        <tbody>
        {{ range .Backends }}
            <tr>
                <td>{{ .URL }}</td>
                <td class="{{ statusClass .Alive }}">{{ statusText .Alive }}</td>
                <td>{{ .CurrentConns }}</td>
                <td>{{ .FailureCount }}</td>
            </tr>
        {{ else }}
            <tr><td colspan="4" style="text-align:center; color:#8b949e;">No backends registered</td></tr>
        {{ end }}
        </tbody>
    </table>

    {{ if .MetricsData }}
    <p class="section-title">Request Metrics</p>
    <table>
        <thead>
            <tr>
                <th>Backend</th>
                <th>Total Requests</th>
                <th>Successful</th>
                <th>Failed</th>
                <th>Avg Latency (ms)</th>
            </tr>
        </thead>
        <tbody>
        {{ range .MetricsData }}
            <tr>
                <td>{{ .URL }}</td>
                <td>{{ .TotalReqs }}</td>
                <td>{{ .SuccessReqs }}</td>
                <td>{{ .FailedReqs }}</td>
                <td>{{ printf "%.1f" .AvgLatencyMs }}</td>
            </tr>
        {{ end }}
        </tbody>
    </table>
    {{ end }}

    <p class="footer">Generated at {{ .GeneratedAt }}</p>
</body>
</html>
`))
