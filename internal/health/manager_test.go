package health

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/Srinidhi444/Reverse-Proxy/internal/upstream"
)

func TestManagerLogsHealthStateTransitionsOnly(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	manager := NewManagerWithLogger(logger, 2, 2)
	manager.Register(&upstream.Endpoint{ID: "endpoint-1"})

	manager.RecordSuccess("endpoint-1")
	manager.RecordFailure("endpoint-1")
	manager.RecordFailure("endpoint-1")
	manager.RecordSuccess("endpoint-1")
	manager.RecordSuccess("endpoint-1")

	want := []struct {
		previous string
		current  string
		reason   string
	}{
		{previous: "unknown", current: "healthy", reason: "initial_health_check_succeeded"},
		{previous: "healthy", current: "unhealthy", reason: "failure_threshold_reached"},
		{previous: "unhealthy", current: "healthy", reason: "recovery_threshold_reached"},
	}
	records := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(records) != len(want) {
		t.Fatalf("logged %d health transitions; want %d", len(records), len(want))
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
