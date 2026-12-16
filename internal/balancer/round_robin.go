package balancer

import (
	"errors"
	"slices"
	"sync"

	"github.com/Srinidhi444/Reverse-Proxy/internal/upstream"
)

var ErrNoEndpoints = errors.New("no healthy endpoints available")

type RoundRobin struct {
	endpoints      []*upstream.Endpoint
	healthProvider upstream.HealthProvider
	circuitBreaker upstream.CircuitBreakerProvider
	mu             sync.Mutex
	currentIndex   int
}

func NewRoundRobin(
	endpoints []*upstream.Endpoint,
	healthProvider upstream.HealthProvider,
	circuitBreaker upstream.CircuitBreakerProvider,
) *RoundRobin {
	return &RoundRobin{
		endpoints:      slices.Clone(endpoints),
		circuitBreaker: circuitBreaker,
		healthProvider: healthProvider,
	}
}

func (rr *RoundRobin) Acquire() (*upstream.Lease, error) {
	rr.mu.Lock()
	defer rr.mu.Unlock()

	if len(rr.endpoints) == 0 {
		return nil, ErrNoEndpoints
	}

	// Find the next healthy endpoint, preserving configured order.
	for i := 0; i < len(rr.endpoints); i++ {
		index := (rr.currentIndex + i) % len(rr.endpoints)
		endpoint := rr.endpoints[index]
		if rr.healthProvider == nil ||
			rr.healthProvider.IsHealthy(endpoint.ID) {
			var permit upstream.RequestPermit

			if rr.circuitBreaker != nil {
				var allowed bool

				permit, allowed = rr.circuitBreaker.Allow(endpoint.ID)
				if !allowed {
					continue
				}
			}
			rr.currentIndex = (index + 1) % len(rr.endpoints)
			return upstream.NewLease(endpoint, permit, nil), nil
		}
	}

	return nil, ErrNoEndpoints
}
