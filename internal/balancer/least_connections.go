package balancer

import (
	"sort"
	"sync"

	"github.com/Srinidhi444/Reverse-Proxy/internal/upstream"
)

type LeastConnections struct {
	endpoints      []*upstream.Endpoint
	circuitBreaker upstream.CircuitBreakerProvider
	activeRequests map[string]int
	mu             sync.Mutex
	nextIndex      int
	healthProvider upstream.HealthProvider
}

func NewLeastConnections(
	endpoints []*upstream.Endpoint,
	healthProvider upstream.HealthProvider,
	circuitBreaker upstream.CircuitBreakerProvider,
) *LeastConnections {
	return &LeastConnections{
		endpoints:      append([]*upstream.Endpoint(nil), endpoints...),
		activeRequests: make(map[string]int),
		healthProvider: healthProvider,
		circuitBreaker: circuitBreaker,
	}
}

func (lc *LeastConnections) Acquire() (*upstream.Lease, error) {
	lc.mu.Lock()
	defer lc.mu.Unlock()

	if len(lc.endpoints) == 0 {
		return nil, ErrNoEndpoints
	}

	// Collect healthy endpoints with their active request counts.
	type candidate struct {
		endpoint *upstream.Endpoint
		active   int
		index    int
	}

	candidates := make([]candidate, 0, len(lc.endpoints))

	for i := 0; i < len(lc.endpoints); i++ {
		index := (lc.nextIndex + i) % len(lc.endpoints)
		endpoint := lc.endpoints[index]

		if lc.healthProvider != nil &&
			!lc.healthProvider.IsHealthy(endpoint.ID) {
			continue
		}

		candidates = append(candidates, candidate{
			endpoint: endpoint,
			active:   lc.activeRequests[endpoint.ID],
			index:    index,
		})
	}

	if len(candidates) == 0 {
		return nil, ErrNoEndpoints
	}

	// Sort by active requests, preserving round-robin tie-breaking.
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].active < candidates[j].active
	})

	// Try candidates in order until a circuit breaker grants permission.
	for _, candidate := range candidates {
		var permit upstream.RequestPermit

		if lc.circuitBreaker != nil {
			var allowed bool

			permit, allowed = lc.circuitBreaker.Allow(candidate.endpoint.ID)
			if !allowed {
				continue
			}
		}

		selectedEndpoint := candidate.endpoint

		// Reserve the endpoint only after breaker admission succeeds.
		lc.activeRequests[selectedEndpoint.ID]++

		lc.nextIndex = (candidate.index + 1) % len(lc.endpoints)

		// Release the reservation when the request finishes.
		release := func() {
			lc.mu.Lock()
			defer lc.mu.Unlock()

			if lc.activeRequests[selectedEndpoint.ID] > 0 {
				lc.activeRequests[selectedEndpoint.ID]--
			}
		}

		return upstream.NewLease(selectedEndpoint, permit, release), nil
	}

	return nil, ErrNoEndpoints
}
