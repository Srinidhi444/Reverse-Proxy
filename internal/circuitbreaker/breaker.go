package circuitbreaker

import (
	"errors"
	"log/slog"
	"sync"
	"time"
)

var ErrInvalidConfiguration = errors.New("invalid circuit breaker configuration")

type Breaker struct {
	state               State
	failureCount        int
	successCount        int
	failureThreshold    int
	successThreshold    int
	openDuration        time.Duration
	openedAt            time.Time
	halfOpenInFlight    int
	maxHalfOpenRequests int
	logger              *slog.Logger
	endpointID          string

	// Invalidates results from requests admitted in an older state.
	generation uint64

	mu sync.Mutex
}

type Permit struct {
	breaker    *Breaker
	generation uint64
	state      State
	once       sync.Once
}

func NewBreaker(
	failureThreshold int,
	successThreshold int,
	openDuration time.Duration,
	maxHalfOpenRequests int,
) (*Breaker, error) {
	return newBreaker(
		failureThreshold,
		successThreshold,
		openDuration,
		maxHalfOpenRequests,
		nil,
		"",
	)
}

func newBreaker(
	failureThreshold int,
	successThreshold int,
	openDuration time.Duration,
	maxHalfOpenRequests int,
	logger *slog.Logger,
	endpointID string,
) (*Breaker, error) {
	if failureThreshold <= 0 ||
		successThreshold <= 0 ||
		openDuration <= 0 ||
		maxHalfOpenRequests <= 0 {
		return nil, ErrInvalidConfiguration
	}

	return &Breaker{
		state:               Closed,
		failureThreshold:    failureThreshold,
		successThreshold:    successThreshold,
		openDuration:        openDuration,
		maxHalfOpenRequests: maxHalfOpenRequests,
		logger:              logger,
		endpointID:          endpointID,
	}, nil
}

// Allow checks whether a request can proceed and grants a permit.
func (b *Breaker) Allow() (*Permit, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.state {
	case Closed:
		return b.newPermit(Closed), true

	case Open:
		if time.Since(b.openedAt) < b.openDuration {
			return nil, false
		}

		b.transition(HalfOpen, "open_duration_elapsed")
		b.successCount = 0
		b.halfOpenInFlight = 0
		b.generation++

	case HalfOpen:
		// Continue to half-open admission check.
	}

	if b.halfOpenInFlight >= b.maxHalfOpenRequests {
		return nil, false
	}

	b.halfOpenInFlight++

	return b.newPermit(HalfOpen), true
}

func (b *Breaker) newPermit(state State) *Permit {
	return &Permit{
		breaker:    b,
		generation: b.generation,
		state:      state,
	}
}

// Complete records the result of an admitted request.
// A permit can only be completed once.
func (p *Permit) Complete(success bool) {
	if p == nil || p.breaker == nil {
		return
	}

	p.once.Do(func() {
		b := p.breaker

		b.mu.Lock()
		defer b.mu.Unlock()

		// Ignore results from requests admitted before a state transition.
		if p.generation != b.generation || p.state != b.state {
			return
		}

		switch p.state {
		case Closed:
			if success {
				b.failureCount = 0
				return
			}

			b.failureCount++

			if b.failureCount >= b.failureThreshold {
				b.open("failure_threshold_reached")
			}

		case HalfOpen:
			b.halfOpenInFlight--

			if !success {
				b.open("half_open_request_failed")
				return
			}

			b.successCount++

			if b.successCount >= b.successThreshold {
				b.close("success_threshold_reached")
			}
		}
	})
}

func (b *Breaker) open(reason string) {
	b.openedAt = time.Now()
	b.transition(Open, reason)

	b.failureCount = 0
	b.successCount = 0
	b.halfOpenInFlight = 0

	b.generation++
}

func (b *Breaker) close(reason string) {
	b.transition(Closed, reason)

	b.failureCount = 0
	b.successCount = 0
	b.halfOpenInFlight = 0

	b.generation++
}

func (b *Breaker) transition(next State, reason string) {
	previous := b.state
	b.state = next

	if b.logger == nil || previous == next {
		return
	}

	level := slog.LevelInfo
	if next == Open {
		level = slog.LevelWarn
	}

	attributes := []any{
		"endpoint_id", b.endpointID,
		"previous_state", previous.String(),
		"new_state", next.String(),
		"reason", reason,
	}
	if level == slog.LevelWarn {
		b.logger.Warn("circuit breaker state changed", attributes...)
	} else {
		b.logger.Info("circuit breaker state changed", attributes...)
	}
}

// State returns the current breaker state safely.
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.state
}

func (p *Permit) Abandon() {
	if p == nil || p.breaker == nil {
		return
	}

	p.once.Do(func() {
		b := p.breaker

		b.mu.Lock()
		defer b.mu.Unlock()

		if p.generation != b.generation || p.state != b.state {
			return
		}

		if p.state == HalfOpen && b.halfOpenInFlight > 0 {
			b.halfOpenInFlight--
		}
	})
}
