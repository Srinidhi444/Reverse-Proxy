package upstream

type Balancer interface {
	Acquire() (*Lease, error)
}

type HealthProvider interface {
	IsHealthy(endpointID string) bool
}

type RequestPermit interface {
	Complete(success bool)
	Abandon()
}

type CircuitBreakerProvider interface {
	Allow(endpointID string) (RequestPermit, bool)
}
