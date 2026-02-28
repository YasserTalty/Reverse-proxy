# go-proxy

A concurrent, load-balancing reverse proxy with health monitoring built in Go. Final project for *Introduction to Go*.

```
                          ┌─────────────────────────────┐
  client ──► :8080       │      go-proxy                │
                          │                              │
  admin  ──► :8081        │  ┌──────────────────────┐   │      ┌─────────────┐
                          │  │  Load Balancer        │──────►  │ backend :82 │
                          │  │  (round-robin /       │   │      └─────────────┘
                          │  │   least-connections)  │──────►  │ backend :83 │
                          │  └──────────────────────┘   │      └─────────────┘
                          │                              │      ┌─────────────┐
                          │  ┌──────────────────────┐   │  ──► │ backend :84 │
                          │  │  Health Checker       │   │      └─────────────┘
                          │  │  (background goroutine│   │
                          │  └──────────────────────┘   │
                          └─────────────────────────────┘
```

## Features

- **Round-robin** and **least-connections** load balancing
- **Background health checking** with configurable intervals
- **Per-IP rate limiting** (token bucket)
- **Admin API** for dynamic backend management
- **Prometheus metrics** + JSON metrics endpoint
- **Request tracing** via `X-Request-ID` header
- **HTML dashboard** at `/dashboard`
- **Hot config reload** (watches config file for changes)
- **Graceful shutdown** with connection draining

---

## Quick Start

### 1. Start mock backends (for testing)

A convenient `make` target is provided below; it starts three lightweight Go servers
on `:8082`, `:8083` and `:8084` that respond to `/health` and echo back their port.

```bash
make backend-mock   # requires GNU make
```

(If you prefer not to build the Go helper you can run the one‑liner Python servers
from the earlier version of this README – the behaviour is identical.)


### 2. Start the proxy

The repository includes a `Makefile` with convenient targets for running and
testing.  See the file for additional commands such as `make run-debug`.


In another terminal:

```bash
make run
```

Or with debug logging:

```bash
make run-debug
```

### 3. Send some requests


```bash
# These should round-robin across your three backends
curl http://localhost:8080/
curl http://localhost:8080/anything
curl http://localhost:8080/some/path

# Check the admin dashboard
open http://localhost:8081/dashboard

# Or check JSON status
curl http://localhost:8081/status | jq .
```

---

## Configuration

Edit `config.json`:

```json
{
  "port": 8080,
  "admin_port": 8081,
  "strategy": "round-robin",
  "health_check_frequency": "30s",
  "health_check_timeout": "5s",
  "backend_timeout": "30s",
  "debug": false,
  "backends": [
    { "url": "http://localhost:8082", "weight": 1 },
    { "url": "http://localhost:8083", "weight": 1 }
  ],
  "rate_limit": {
    "enabled": true,
    "requests_per_second": 100,
    "burst": 20
  }
}
```

| Field | Type | Description |
|---|---|---|
| `port` | int | Proxy listen port |
| `admin_port` | int | Admin API listen port |
| `strategy` | string | `"round-robin"` or `"least-conn"` |
| `health_check_frequency` | duration | How often to probe backends |
| `backend_timeout` | duration | Timeout for upstream requests |
| `debug` | bool | Enable verbose logging |
| `rate_limit` | object | See documentation above |

---

## Admin API

All admin endpoints run on `:8081`.

### GET /status

Returns a summary of the pool.

```bash
curl http://localhost:8081/status
```

```json
{
  "total_backends": 3,
  "active_backends": 2,
  "backends": [
    {
      "url": "http://localhost:8082",
      "alive": true,
      "current_connections": 0,
      "failure_count": 0,
      "weight": 1
    }
  ]
}
```

### GET /backends

List all registered backends.

```bash
curl http://localhost:8081/backends
```

### POST /backends

Dynamically add a backend.

```bash
curl -X POST http://localhost:8081/backends \
  -H "Content-Type: application/json" \
  -d '{"url": "http://localhost:8085"}'
```

### DELETE /backends

Remove a backend.

```bash
curl -X DELETE http://localhost:8081/backends \
  -H "Content-Type: application/json" \
  -d '{"url": "http://localhost:8085"}'
```

### POST /health-check

Trigger an immediate health check of all backends.

```bash
curl -X POST http://localhost:8081/health-check
```

### GET /metrics

JSON metrics per backend.

```bash
curl http://localhost:8081/metrics | jq .
```

### GET /metrics/prom

Prometheus scrape endpoint. Point your Prometheus at this.

```bash
curl http://localhost:8081/metrics/prom
```

### GET /dashboard

HTML status dashboard with auto-refresh.

```
http://localhost:8081/dashboard
```

---

## Running Tests

```bash
# run the unit tests
make test
```

---

## Project Structure

```
go-proxy/
├── cmd/proxy/
│   └── main.go               # entry point, wires everything together
├── config/
│   └── config.go             # config loader and hot-reload
├── internal/
│   ├── admin/
│   │   └── server.go         # admin HTTP API + dashboard
│   ├── backend/
│   │   ├── backend.go        # Backend struct and ServerPool
│   │   └── backend_test.go   # tests for ServerPool
│   ├── health/
│   │   └── checker.go        # periodic health checker goroutine
│   ├── metrics/
│   │   └── metrics.go        # per-backend counters + Prometheus
│   ├── proxy/
│   │   └── handler.go        # core reverse-proxy logic
│   └── ratelimit/
│       └── limiter.go        # token-bucket rate limiter
├── config.json               # default configuration
├── Makefile
└── README.md
```

---

## Project History

Initial implementation of a concurrent load-balancing reverse proxy with
health checks, admin API, rate limiting, and metrics.
---

## curl Examples / Postman Collection

Save these as a shell script or import them into Postman:

```bash
#!/bin/bash
BASE="http://localhost:8080"
ADMIN="http://localhost:8081"

# Send requests through the proxy
curl -v $BASE/
curl -v -H "X-Request-ID: my-trace-123" $BASE/

# Admin operations
curl -s $ADMIN/status | jq .
curl -s $ADMIN/backends | jq .

# Add a backend
curl -X POST $ADMIN/backends \
  -H "Content-Type: application/json" \
  -d '{"url": "http://localhost:9999"}' | jq .

# Remove it
curl -X DELETE $ADMIN/backends \
  -H "Content-Type: application/json" \
  -d '{"url": "http://localhost:9999"}' | jq .

# Trigger health check
curl -X POST $ADMIN/health-check | jq .

# View metrics
curl -s $ADMIN/metrics | jq .

# Prometheus metrics
curl -s $ADMIN/metrics/prom
```

---

## Known Limitations / TODO

- Config hot-reload currently just detects changes and logs them; it doesn't yet diff and update the backend list (left as an exercise)
- No TLS/HTTPS support yet — straightforward to add with `server.ListenAndServeTLS()`
- Sticky sessions not implemented — would need consistent hashing by IP or cookie
- Single-node rate limiting — for multi-instance, use Redis-backed rate limiter

---

## License

MIT
