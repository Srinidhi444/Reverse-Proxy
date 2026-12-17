package balancer

import (
	"errors"
	"testing"
	"time"

	"github.com/Srinidhi444/Reverse-Proxy/internal/circuitbreaker"
	"github.com/Srinidhi444/Reverse-Proxy/internal/health"
	"github.com/Srinidhi444/Reverse-Proxy/internal/upstream"
)

type balancerFactory struct {
	name string
	new  func(
		[]*upstream.Endpoint,
		upstream.HealthProvider,
		upstream.CircuitBreakerProvider,
	) upstream.Balancer
}

var balancerFactories = []balancerFactory{
	{
		name: "RoundRobin",
		new: func(
			endpoints []*upstream.Endpoint,
			healthProvider upstream.HealthProvider,
			circuitBreaker upstream.CircuitBreakerProvider,
		) upstream.Balancer {
			return NewRoundRobin(endpoints, healthProvider, circuitBreaker)
		},
	},
	{
		name: "LeastConnections",
		new: func(
			endpoints []*upstream.Endpoint,
			healthProvider upstream.HealthProvider,
			circuitBreaker upstream.CircuitBreakerProvider,
		) upstream.Balancer {
			return NewLeastConnections(endpoints, healthProvider, circuitBreaker)
		},
	},
}

func TestBalancersSkipUnhealthyEndpointWithClosedCircuit(t *testing.T) {
	for _, factory := range balancerFactories {
		t.Run(factory.name, func(t *testing.T) {
			endpoints := testEndpoints("A", "B")
			healthManager := healthyManager(t, endpoints)
			healthManager.RecordFailure("A")
			circuitManager := circuitManagerFor(t, endpoints, 2, 2, time.Second)
			balancer := factory.new(endpoints, healthManager, circuitManager)

			for range 4 {
				lease := acquireLease(t, balancer)
				if lease.Endpoint.ID != "B" {
					t.Fatalf("selected endpoint %q; want B", lease.Endpoint.ID)
				}
				finishLease(lease, true)
				assertNoActiveLeases(t, balancer, endpoints)
			}

			assertCircuitState(t, circuitManager, "A", circuitbreaker.Closed)
			assertCircuitState(t, circuitManager, "B", circuitbreaker.Closed)
		})
	}
}

func TestBalancersSkipHealthyEndpointWithOpenCircuit(t *testing.T) {
	for _, factory := range balancerFactories {
		t.Run(factory.name, func(t *testing.T) {
			endpoints := testEndpoints("A", "B")
			healthManager := healthyManager(t, endpoints)
			circuitManager := circuitManagerFor(t, endpoints, 2, 2, time.Second)
			openCircuit(t, circuitManager, "A", 2)
			balancer := factory.new(endpoints, healthManager, circuitManager)

			for range 4 {
				lease := acquireLease(t, balancer)
				if lease.Endpoint.ID != "B" {
					t.Fatalf("selected endpoint %q; want B", lease.Endpoint.ID)
				}
				finishLease(lease, true)
				assertNoActiveLeases(t, balancer, endpoints)
			}

			assertCircuitState(t, circuitManager, "A", circuitbreaker.Open)
			assertCircuitState(t, circuitManager, "B", circuitbreaker.Closed)
		})
	}
}

func TestBalancersHealthRecoveryMakesEndpointEligible(t *testing.T) {
	for _, factory := range balancerFactories {
		t.Run(factory.name, func(t *testing.T) {
			endpoints := testEndpoints("A")
			healthManager := healthyManager(t, endpoints)
			healthManager.RecordFailure("A")
			circuitManager := circuitManagerFor(t, endpoints, 2, 2, time.Second)
			balancer := factory.new(endpoints, healthManager, circuitManager)

			if lease, err := balancer.Acquire(); lease != nil || !errors.Is(err, ErrNoEndpoints) {
				finishLease(lease, false)
				t.Fatalf("Acquire() = (%v, %v); want no lease and ErrNoEndpoints", lease, err)
			}

			healthManager.RecordSuccess("A")
			if !healthManager.IsHealthy("A") {
				t.Fatal("endpoint A should be healthy after its recovery success")
			}

			lease := acquireLease(t, balancer)
			if lease.Endpoint.ID != "A" {
				t.Fatalf("selected endpoint %q; want A", lease.Endpoint.ID)
			}
			finishLease(lease, true)
			assertNoActiveLeases(t, balancer, endpoints)
		})
	}
}

func TestBalancersCircuitRecoveryMakesEndpointEligible(t *testing.T) {
	for _, factory := range balancerFactories {
		t.Run(factory.name, func(t *testing.T) {
			endpoints := testEndpoints("A")
			healthManager := healthyManager(t, endpoints)
			openDuration := 100 * time.Millisecond
			circuitManager := circuitManagerFor(t, endpoints, 2, 2, openDuration)
			openCircuit(t, circuitManager, "A", 2)
			balancer := factory.new(endpoints, healthManager, circuitManager)

			if lease, err := balancer.Acquire(); lease != nil || !errors.Is(err, ErrNoEndpoints) {
				finishLease(lease, false)
				t.Fatalf("Acquire() before open duration = (%v, %v); want no lease and ErrNoEndpoints", lease, err)
			}

			// Health filtering must not consume the circuit breaker's half-open permit.
			healthManager.RecordFailure("A")
			time.Sleep(openDuration + time.Millisecond)
			if lease, err := balancer.Acquire(); lease != nil || !errors.Is(err, ErrNoEndpoints) {
				finishLease(lease, false)
				t.Fatalf("Acquire() while unhealthy = (%v, %v); want no lease and ErrNoEndpoints", lease, err)
			}
			assertCircuitState(t, circuitManager, "A", circuitbreaker.Open)

			healthManager.RecordSuccess("A")
			lease := acquireLease(t, balancer)
			if lease.Endpoint.ID != "A" || lease.Permit == nil {
				finishLease(lease, false)
				t.Fatalf("Acquire() after open duration = (%v, %v); want A with a trial permit", lease.Endpoint.ID, lease.Permit)
			}
			finishLease(lease, true)
			assertCircuitState(t, circuitManager, "A", circuitbreaker.HalfOpen)

			lease = acquireLease(t, balancer)
			if lease.Endpoint.ID != "A" || lease.Permit == nil {
				finishLease(lease, false)
				t.Fatalf("second trial = (%v, %v); want A with a trial permit", lease.Endpoint.ID, lease.Permit)
			}
			finishLease(lease, true)
			assertCircuitState(t, circuitManager, "A", circuitbreaker.Closed)

			lease = acquireLease(t, balancer)
			if lease.Endpoint.ID != "A" {
				finishLease(lease, false)
				t.Fatalf("selected endpoint after recovery %q; want A", lease.Endpoint.ID)
			}
			finishLease(lease, true)
			assertNoActiveLeases(t, balancer, endpoints)
		})
	}
}

func TestBalancersRequireHealthyEndpointAndPermittingCircuit(t *testing.T) {
	for _, factory := range balancerFactories {
		for _, test := range []struct {
			name          string
			healthy       bool
			circuitClosed bool
			eligible      bool
		}{
			{name: "healthy_and_closed", healthy: true, circuitClosed: true, eligible: true},
			{name: "unhealthy_and_closed", healthy: false, circuitClosed: true},
			{name: "healthy_and_open", healthy: true, circuitClosed: false},
			{name: "unhealthy_and_open", healthy: false, circuitClosed: false},
		} {
			t.Run(factory.name+"/"+test.name, func(t *testing.T) {
				endpoints := testEndpoints("A")
				healthManager := healthyManager(t, endpoints)
				if !test.healthy {
					healthManager.RecordFailure("A")
				}
				circuitManager := circuitManagerFor(t, endpoints, 2, 2, time.Second)
				if !test.circuitClosed {
					openCircuit(t, circuitManager, "A", 2)
				}
				balancer := factory.new(endpoints, healthManager, circuitManager)

				lease, err := balancer.Acquire()
				if !test.eligible {
					if lease != nil || !errors.Is(err, ErrNoEndpoints) {
						finishLease(lease, false)
						t.Fatalf("Acquire() = (%v, %v); want no lease and ErrNoEndpoints", lease, err)
					}
					return
				}
				if err != nil || lease == nil || lease.Endpoint == nil {
					finishLease(lease, false)
					t.Fatalf("Acquire() = (%v, %v); want a lease with endpoint A", lease, err)
				}
				if lease.Endpoint.ID != "A" {
					finishLease(lease, false)
					t.Fatalf("selected endpoint %q; want A", lease.Endpoint.ID)
				}
				finishLease(lease, true)
				assertNoActiveLeases(t, balancer, endpoints)
			})
		}
	}
}

func testEndpoints(ids ...string) []*upstream.Endpoint {
	endpoints := make([]*upstream.Endpoint, 0, len(ids))
	for _, id := range ids {
		endpoints = append(endpoints, &upstream.Endpoint{ID: id})
	}
	return endpoints
}

func healthyManager(t *testing.T, endpoints []*upstream.Endpoint) *health.Manager {
	t.Helper()

	manager := health.NewManager(1, 1)
	for _, endpoint := range endpoints {
		manager.Register(endpoint)
		manager.RecordSuccess(endpoint.ID)
	}
	return manager
}

func circuitManagerFor(
	t *testing.T,
	endpoints []*upstream.Endpoint,
	failureThreshold int,
	successThreshold int,
	openDuration time.Duration,
) *circuitbreaker.Manager {
	t.Helper()

	ids := make([]string, 0, len(endpoints))
	for _, endpoint := range endpoints {
		ids = append(ids, endpoint.ID)
	}

	manager, err := circuitbreaker.NewManager(
		ids,
		failureThreshold,
		successThreshold,
		openDuration,
		1,
	)
	if err != nil {
		t.Fatalf("create circuit breaker manager: %v", err)
	}
	return manager
}

func openCircuit(t *testing.T, manager *circuitbreaker.Manager, endpointID string, failures int) {
	t.Helper()

	for range failures {
		permit, allowed := manager.Allow(endpointID)
		if !allowed {
			t.Fatalf("circuit breaker denied failure-recording request for %q", endpointID)
		}
		permit.Complete(false)
	}
	assertCircuitState(t, manager, endpointID, circuitbreaker.Open)
}

func acquireLease(t *testing.T, balancer upstream.Balancer) *upstream.Lease {
	t.Helper()

	lease, err := balancer.Acquire()
	if err != nil {
		t.Fatalf("Acquire() error = %v; want nil", err)
	}
	if lease == nil || lease.Endpoint == nil {
		t.Fatal("Acquire() returned a nil lease or endpoint")
	}
	return lease
}

func finishLease(lease *upstream.Lease, success bool) {
	if lease == nil {
		return
	}
	if lease.Permit != nil {
		lease.Permit.Complete(success)
	}
	lease.Release()
}

func assertCircuitState(
	t *testing.T,
	manager *circuitbreaker.Manager,
	endpointID string,
	want circuitbreaker.State,
) {
	t.Helper()

	got, exists := manager.State(endpointID)
	if !exists || got != want {
		t.Fatalf("circuit state for %q = (%v, %v); want (%v, true)", endpointID, got, exists, want)
	}
}

func assertNoActiveLeases(
	t *testing.T,
	balancer upstream.Balancer,
	endpoints []*upstream.Endpoint,
) {
	t.Helper()

	leastConnections, ok := balancer.(*LeastConnections)
	if !ok {
		return
	}

	leastConnections.mu.Lock()
	defer leastConnections.mu.Unlock()
	for _, endpoint := range endpoints {
		if got := leastConnections.activeRequests[endpoint.ID]; got != 0 {
			t.Errorf("active request count for %q = %d after lease release; want 0", endpoint.ID, got)
		}
	}
}
