// Package config handles loading and hot-reloading proxy configuration
// from a JSON file. The Config struct maps directly to config.json.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/YasserTalty/Reverse-Proxy/internal/proxy"
)

// Config is the top-level configuration structure.
// All durations are stored as strings (e.g., "30s", "1m") in JSON
// because time.Duration doesn't unmarshal cleanly from plain integers.
type Config struct {
	Port               int             `json:"port"`
	AdminPort          int             `json:"admin_port"`
	Strategy           proxy.Strategy  `json:"strategy"`
	HealthCheckFreq    Duration        `json:"health_check_frequency"`
	HealthCheckTimeout Duration        `json:"health_check_timeout"`
	BackendTimeout     Duration        `json:"backend_timeout"`
	Debug              bool            `json:"debug"`
	Backends           []BackendConfig `json:"backends"`
	RateLimit          RateLimitConfig `json:"rate_limit"`
}

// BackendConfig holds the configuration for a single backend.
type BackendConfig struct {
	URL    string `json:"url"`
	Weight int    `json:"weight"`
}

// RateLimitConfig configures the token bucket rate limiter.
type RateLimitConfig struct {
	Enabled bool    `json:"enabled"`
	Rate    float64 `json:"requests_per_second"`
	Burst   float64 `json:"burst"`
}

// Duration wraps time.Duration to provide JSON unmarshaling from strings.
// This is a bit annoying but standard library doesn't handle this for us.
type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	dur, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = dur
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.Duration.String())
}

// Defaults provides sane starting values for all config options.
var Defaults = Config{
	Port:               8080,
	AdminPort:          8081,
	Strategy:           proxy.StrategyRoundRobin,
	HealthCheckFreq:    Duration{30 * time.Second},
	HealthCheckTimeout: Duration{5 * time.Second},
	BackendTimeout:     Duration{30 * time.Second},
	Debug:              false,
	RateLimit: RateLimitConfig{
		Enabled: false,
		Rate:    100,
		Burst:   20,
	},
}

// Loader handles loading and optionally watching a config file.
type Loader struct {
	mu       sync.RWMutex
	current  *Config
	path     string
	onChange func(*Config) // called when config reloads
}

// NewLoader creates a config loader for the given file path.
func NewLoader(path string) *Loader {
	return &Loader{
		path:    path,
		current: &Defaults,
	}
}

// Load reads and parses the config file. Returns the parsed config.
func (l *Loader) Load() (*Config, error) {
	data, err := os.ReadFile(l.path)
	if err != nil {
		return nil, fmt.Errorf("reading config %q: %w", l.path, err)
	}

	// Start with defaults so unspecified fields get sane values
	cfg := Defaults
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config %q: %w", l.path, err)
	}

	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	l.mu.Lock()
	l.current = &cfg
	l.mu.Unlock()

	return &cfg, nil
}

// Current returns the currently loaded configuration.
func (l *Loader) Current() *Config {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.current
}

// OnChange registers a callback to be called when the config reloads.
func (l *Loader) OnChange(fn func(*Config)) {
	l.onChange = fn
}

// WatchAndReload watches the config file and reloads it when modified.
// Runs until ctx is done. Call in a goroutine.
func (l *Loader) WatchAndReload(interval time.Duration, done <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var lastMod time.Time

	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			info, err := os.Stat(l.path)
			if err != nil {
				continue
			}
			if info.ModTime().After(lastMod) && !lastMod.IsZero() {
				cfg, err := l.Load()
				if err != nil {
					fmt.Printf("[CONFIG] reload failed: %v\n", err)
					continue
				}
				fmt.Printf("[CONFIG] reloaded successfully\n")
				if l.onChange != nil {
					l.onChange(cfg)
				}
			}
			lastMod = info.ModTime()
		}
	}
}

// validate checks the config for obvious errors.
func (c *Config) validate() error {
	if c.Port <= 0 || c.Port > 65535 {
		return fmt.Errorf("invalid port %d", c.Port)
	}
	if c.AdminPort <= 0 || c.AdminPort > 65535 {
		return fmt.Errorf("invalid admin_port %d", c.AdminPort)
	}
	if c.Port == c.AdminPort {
		return fmt.Errorf("port and admin_port must be different")
	}
	if c.Strategy != proxy.StrategyRoundRobin && c.Strategy != proxy.StrategyLeastConnections {
		return fmt.Errorf("unknown strategy %q (use 'round-robin' or 'least-conn')", c.Strategy)
	}
	if c.RateLimit.Enabled {
		if c.RateLimit.Rate <= 0 {
			return fmt.Errorf("rate_limit.requests_per_second must be > 0")
		}
		if c.RateLimit.Burst < 0 {
			return fmt.Errorf("rate_limit.burst cannot be negative")
		}
	}
	for _, b := range c.Backends {
		if b.URL == "" {
			return fmt.Errorf("backend URL cannot be empty")
		}
	}
	return nil
}
