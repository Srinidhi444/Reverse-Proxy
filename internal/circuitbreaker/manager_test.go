package circuitbreaker

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestManagerLogsCircuitStateTransitions(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	openDuration := 5 * time.Millisecond
	manager, err := NewManagerWithLogger(
		logger,
		[]string{"endpoint-1"},
		1,
		1,
		openDuration,
		1,
	)
	if err != nil {
		t.Fatalf("create circuit breaker manager: %v", err)
	}

	permit, allowed := manager.Allow("endpoint-1")
	if !allowed {
		t.Fatal("closed circuit denied request")
	}
	permit.Complete(false)

	time.Sleep(openDuration + time.Millisecond)
	permit, allowed = manager.Allow("endpoint-1")
	if !allowed {
		t.Fatal("expired open circuit denied half-open trial")
	}
	permit.Complete(false)

	time.Sleep(openDuration + time.Millisecond)
	permit, allowed = manager.Allow("endpoint-1")
	if !allowed {
		t.Fatal("expired open circuit denied second half-open trial")
	}
	permit.Complete(true)

	want := []struct {
		previous string
		current  string
		reason   string
	}{
		{previous: "CLOSED", current: "OPEN", reason: "failure_threshold_reached"},
		{previous: "OPEN", current: "HALF-OPEN", reason: "open_duration_elapsed"},
		{previous: "HALF-OPEN", current: "OPEN", reason: "half_open_request_failed"},
		{previous: "OPEN", current: "HALF-OPEN", reason: "open_duration_elapsed"},
		{previous: "HALF-OPEN", current: "CLOSED", reason: "success_threshold_reached"},
	}

	records := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(records) != len(want) {
		t.Fatalf("logged %d transitions; want %d", len(records), len(want))
	}
	for i, line := range records {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode transition %d: %v", i, err)
		}
		for key, expected := range map[string]string{
			"endpoint_id":    "endpoint-1",
			"previous_state": want[i].previous,
			"new_state":      want[i].current,
			"reason":         want[i].reason,
		} {
			if got, _ := record[key].(string); got != expected {
				t.Errorf("transition %d %s = %q; want %q", i, key, got, expected)
			}
		}
	}
}
