// go-proxy: A concurrent load-balancing reverse proxy with health monitoring.
//
// Usage:
//
//	go run ./cmd/proxy --config=config.json
//	go run ./cmd/proxy --config=config.json --debug
//	go run ./cmd/proxy --help
//
// See README.md for full documentation.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/YasserTalty/Reverse-Proxy/config"
	"github.com/YasserTalty/Reverse-Proxy/internal/admin"
	"github.com/YasserTalty/Reverse-Proxy/internal/backend"
	"github.com/YasserTalty/Reverse-Proxy/internal/health"
	"github.com/YasserTalty/Reverse-Proxy/internal/metrics"
	"github.com/YasserTalty/Reverse-Proxy/internal/proxy"
	"github.com/YasserTalty/Reverse-Proxy/internal/ratelimit"
)

// version is set at build time via -ldflags
var version = "dev"

func main() {
	configPath := flag.String("config", "config.json", "path to config file")
	debugFlag := flag.Bool("debug", false, "enable debug logging")
	versionFlag := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *versionFlag {
		fmt.Printf("go-proxy %s\n", version)
		os.Exit(0)
	}

	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.Printf("go-proxy %s starting up...", version)

	// Load config
	loader := config.NewLoader(*configPath)
	cfg, err := loader.Load()
	if err != nil {
		log.Fatalf("failed to load config from %q: %v", *configPath, err)
	}

	// Override debug from flag if set
	if *debugFlag {
		cfg.Debug = true
	}

	if cfg.Debug {
		log.Printf("[DEBUG] config loaded: port=%d, admin=%d, strategy=%s, backends=%d",
			cfg.Port, cfg.AdminPort, cfg.Strategy, len(cfg.Backends))
	}

	// Build the server pool
	pool := backend.NewServerPool()
	for _, bc := range cfg.Backends {
		b, err := backend.NewBackend(bc.URL)
		if err != nil {
			log.Printf("[WARN] skipping invalid backend URL %q: %v", bc.URL, err)
			continue
		}
		if bc.Weight > 0 {
			b.Weight = bc.Weight
		}
		pool.AddBackend(b)
		log.Printf("registered backend: %s", bc.URL)
	}

	if len(pool.GetBackends()) == 0 {
		log.Fatalf("no valid backends loaded — check your config.json")
	}

	// Set up metrics
	m := metrics.New()

	// Build the proxy handler
	proxyHandler := proxy.New(pool, cfg.Strategy, m, cfg.Debug)

	// Wrap with rate limiting if enabled
	var mainHandler http.Handler = proxyHandler
	if cfg.RateLimit.Enabled {
		limiter := ratelimit.NewLimiter(cfg.RateLimit.Rate, cfg.RateLimit.Burst)
		mainHandler = limiter.Middleware(proxyHandler)
		log.Printf("rate limiting enabled: %.0f req/s, burst %.0f", cfg.RateLimit.Rate, cfg.RateLimit.Burst)
	}

	// Set up health checker with a simple logger adapter
	logger := &stdLogger{debug: cfg.Debug}
	checker := health.New(
		pool,
		cfg.HealthCheckFreq.Duration,
		cfg.HealthCheckTimeout.Duration,
		logger,
	)

	// Build the admin API
	adminServer := admin.New(pool, checker, m)

	// Create HTTP servers with reasonable timeouts
	// (the default http.Server has no timeouts which is a footgun)
	proxyServer := &http.Server{
		Addr:         fmt.Sprintf(":%d", cfg.Port),
		Handler:      mainHandler,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: cfg.BackendTimeout.Duration + 5*time.Second, // backend timeout + buffer
		IdleTimeout:  120 * time.Second,
	}

	adminHTTPServer := &http.Server{
		Addr:         fmt.Sprintf(":%d", cfg.AdminPort),
		Handler:      adminServer,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// Start everything in goroutines
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Health checker runs until context is canceled
	go checker.Run(ctx)

	// Config watcher for hot reload
	done := make(chan struct{})
	loader.OnChange(func(newCfg *config.Config) {
		log.Printf("[CONFIG] hot reload applied (note: backend list not updated yet — TODO)")
		// TODO: diff old vs new backends and add/remove accordingly
		// For now, we just log that reload happened
	})
	go loader.WatchAndReload(5*time.Second, done)

	// Start proxy server
	go func() {
		log.Printf("proxy listening on :%d (strategy: %s)", cfg.Port, cfg.Strategy)
		if err := proxyServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("proxy server error: %v", err)
		}
	}()

	// Start admin server
	go func() {
		log.Printf("admin API listening on :%d", cfg.AdminPort)
		log.Printf("  → dashboard: http://localhost:%d/dashboard", cfg.AdminPort)
		log.Printf("  → status:    http://localhost:%d/status", cfg.AdminPort)
		log.Printf("  → metrics:   http://localhost:%d/metrics", cfg.AdminPort)
		if err := adminHTTPServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("admin server error: %v", err)
		}
	}()

	// Wait for shutdown signal
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	sig := <-sigChan
	log.Printf("received signal %s, shutting down gracefully...", sig)

	// Stop the config watcher
	close(done)

	// Cancel the health checker context
	cancel()

	// Give in-flight requests a chance to complete
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()

	if err := proxyServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("[WARN] proxy server shutdown error: %v", err)
	}
	if err := adminHTTPServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("[WARN] admin server shutdown error: %v", err)
	}

	log.Printf("shutdown complete. goodbye!")
}

// stdLogger adapts the standard log package to our Logger interface.
type stdLogger struct {
	debug bool
}

func (l *stdLogger) Infof(format string, args ...interface{}) {
	log.Printf("[HEALTH] "+format, args...)
}

func (l *stdLogger) Warnf(format string, args ...interface{}) {
	log.Printf("[HEALTH][WARN] "+format, args...)
}
