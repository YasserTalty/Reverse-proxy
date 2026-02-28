package backend

import (
	"net/url"
	"sync"
	"testing"
)

func TestNewBackend(t *testing.T) {
	b, err := NewBackend("http://localhost:8080")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if b.URL.String() != "http://localhost:8080" {
		t.Errorf("expected http://localhost:8080, got %s", b.URL.String())
	}
	if !b.Alive {
		t.Error("new backend should default to alive=true")
	}
}

func TestNewBackend_InvalidURL(t *testing.T) {
	_, err := NewBackend("://bad-url")
	if err == nil {
		t.Error("expected error for invalid URL")
	}
}

func TestBackend_ConcurrentConnections(t *testing.T) {
	b, _ := NewBackend("http://localhost:8080")

	var wg sync.WaitGroup
	const goroutines = 100

	// Hammer IncrementConnections from multiple goroutines
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.IncrementConnections()
		}()
	}
	wg.Wait()

	if b.GetConnections() != goroutines {
		t.Errorf("expected %d connections, got %d", goroutines, b.GetConnections())
	}

	// Now decrement all
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.DecrementConnections()
		}()
	}
	wg.Wait()

	if b.GetConnections() != 0 {
		t.Errorf("expected 0 connections after decrement, got %d", b.GetConnections())
	}
}

func TestServerPool_AddRemove(t *testing.T) {
	pool := NewServerPool()

	b1, _ := NewBackend("http://localhost:8081")
	b2, _ := NewBackend("http://localhost:8082")

	pool.AddBackend(b1)
	pool.AddBackend(b2)

	if len(pool.GetBackends()) != 2 {
		t.Errorf("expected 2 backends, got %d", len(pool.GetBackends()))
	}

	removed := pool.RemoveBackend("http://localhost:8081")
	if !removed {
		t.Error("expected RemoveBackend to return true")
	}
	if len(pool.GetBackends()) != 1 {
		t.Errorf("expected 1 backend after removal, got %d", len(pool.GetBackends()))
	}

	// Try removing non-existent
	if pool.RemoveBackend("http://doesnotexist:9999") {
		t.Error("expected false when removing non-existent backend")
	}
}

func TestServerPool_RoundRobin(t *testing.T) {
	pool := NewServerPool()

	b1, _ := NewBackend("http://localhost:8081")
	b2, _ := NewBackend("http://localhost:8082")
	b3, _ := NewBackend("http://localhost:8083")
	pool.AddBackend(b1)
	pool.AddBackend(b2)
	pool.AddBackend(b3)

	// Should cycle through backends
	seen := make(map[string]int)
	for i := 0; i < 9; i++ {
		b := pool.GetNextRoundRobin()
		if b == nil {
			t.Fatal("unexpected nil backend")
		}
		seen[b.URL.String()]++
	}

	// Each backend should be hit ~3 times
	for k, v := range seen {
		if v < 2 || v > 4 {
			t.Errorf("backend %s hit %d times, expected ~3", k, v)
		}
	}
}

func TestServerPool_RoundRobin_SkipsDead(t *testing.T) {
	pool := NewServerPool()

	b1, _ := NewBackend("http://localhost:8081")
	b2, _ := NewBackend("http://localhost:8082")
	b1.SetAlive(false) // mark first backend as dead

	pool.AddBackend(b1)
	pool.AddBackend(b2)

	for i := 0; i < 5; i++ {
		b := pool.GetNextRoundRobin()
		if b == nil {
			t.Fatal("unexpected nil")
		}
		if b.URL.String() == "http://localhost:8081" {
			t.Error("round-robin returned a dead backend")
		}
	}
}

func TestServerPool_AllDead(t *testing.T) {
	pool := NewServerPool()
	b1, _ := NewBackend("http://localhost:8081")
	b1.SetAlive(false)
	pool.AddBackend(b1)

	if pool.GetNextRoundRobin() != nil {
		t.Error("expected nil when all backends are dead")
	}
	if pool.GetNextLeastConnections() != nil {
		t.Error("expected nil for least-conn when all dead")
	}
}

func TestServerPool_LeastConnections(t *testing.T) {
	pool := NewServerPool()

	b1, _ := NewBackend("http://localhost:8081")
	b2, _ := NewBackend("http://localhost:8082")
	pool.AddBackend(b1)
	pool.AddBackend(b2)

	// Give b1 more connections
	b1.IncrementConnections()
	b1.IncrementConnections()

	next := pool.GetNextLeastConnections()
	if next.URL.String() != "http://localhost:8082" {
		t.Errorf("expected least-conn to pick b2, got %s", next.URL.String())
	}
}

func TestServerPool_SetBackendStatus(t *testing.T) {
	pool := NewServerPool()
	b, _ := NewBackend("http://localhost:8081")
	pool.AddBackend(b)

	u, _ := url.Parse("http://localhost:8081")
	pool.SetBackendStatus(u, false)

	if b.IsAlive() {
		t.Error("expected backend to be marked dead")
	}

	pool.SetBackendStatus(u, true)
	if !b.IsAlive() {
		t.Error("expected backend to be marked alive")
	}
}

func TestServerPool_ConcurrentAccess(t *testing.T) {
	pool := NewServerPool()

	b1, _ := NewBackend("http://localhost:8081")
	b2, _ := NewBackend("http://localhost:8082")
	pool.AddBackend(b1)
	pool.AddBackend(b2)

	var wg sync.WaitGroup
	// Simulate concurrent reads and writes — if there's a race condition,
	// running with -race will catch it
	for i := 0; i < 50; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			pool.GetNextRoundRobin()
		}()
		go func() {
			defer wg.Done()
			pool.GetNextLeastConnections()
		}()
		go func(alive bool) {
			defer wg.Done()
			b1.SetAlive(alive)
		}(i%2 == 0)
	}
	wg.Wait()
}
