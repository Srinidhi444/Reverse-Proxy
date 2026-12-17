package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Srinidhi444/Reverse-Proxy/internal/requestid"
	"github.com/Srinidhi444/Reverse-Proxy/internal/upstream"
)

func TestLogsUpstream5xxFailure(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer backend.Close()

	assertFailureLog(t, backend.URL, OutcomeUpstream5xx, http.StatusServiceUnavailable)
}

func TestLogsConnectionFailureWithoutRequestQuery(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	target := backend.URL
	backend.Close()

	assertFailureLog(t, target, OutcomeConnectionFailure, http.StatusBadGateway)
}

func assertFailureLog(t *testing.T, target string, want Outcome, wantStatus int) {
	t.Helper()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	endpointURL, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse endpoint URL: %v", err)
	}
	endpoint := &upstream.Endpoint{ID: "payments:backend-1", URL: endpointURL}
	service := &upstream.Service{
		Name:      "payments",
		Endpoints: []*upstream.Endpoint{endpoint},
		Transport: http.DefaultTransport.(*http.Transport).Clone(),
	}
	proxyManager := New(logger, map[string]*upstream.Service{"payments": service})

	request := httptest.NewRequest(
		http.MethodPost,
		"http://gale.test/payments/charge?token=private-query",
		strings.NewReader("private-body"),
	)
	request.Header.Set(requestid.Header, "request-123")
	request.Header.Set("Authorization", "Bearer private-token")
	request.Header.Set("Cookie", "session=private-cookie")
	response := httptest.NewRecorder()

	outcome := proxyManager.Forward(response, request, service.Name, endpoint)
	if outcome != want {
		t.Fatalf("Forward() outcome = %q; want %q", outcome, want)
	}
	if response.Code != wantStatus {
		t.Fatalf("response status = %d; want %d", response.Code, wantStatus)
	}

	var record map[string]any
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatalf("decode upstream failure log: %v", err)
	}
	for key, expected := range map[string]string{
		"service":                "payments",
		"endpoint_id":            endpoint.ID,
		"method":                 http.MethodPost,
		"path":                   "/payments/charge",
		"request_id":             "request-123",
		"failure_classification": want.String(),
	} {
		if got, _ := record[key].(string); got != expected {
			t.Errorf("%s = %q; want %q", key, got, expected)
		}
	}
	if _, exists := record["error"]; !exists {
		t.Error("upstream failure log is missing error details")
	}
	if want == OutcomeUpstream5xx && record["status_code"] != float64(wantStatus) {
		t.Errorf("status_code = %v; want %d", record["status_code"], wantStatus)
	}
	for _, secret := range []string{"private-query", "private-token", "private-cookie", "private-body"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("upstream failure log contains sensitive value %q", secret)
		}
	}
}

func TestClassifyUpstreamFailure(t *testing.T) {
	canceledContext, cancel := context.WithCancel(context.Background())
	cancel()
	deadlineContext, cancelDeadline := context.WithDeadline(
		context.Background(),
		time.Now().Add(-time.Second),
	)
	defer cancelDeadline()

	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want Outcome
	}{
		{name: "connection failure", ctx: context.Background(), err: errors.New("connection refused"), want: OutcomeConnectionFailure},
		{name: "timeout error", ctx: context.Background(), err: timeoutError{}, want: OutcomeTimeout},
		{name: "request deadline", ctx: deadlineContext, err: errors.New("deadline exceeded"), want: OutcomeTimeout},
		{name: "client cancellation", ctx: canceledContext, err: errors.New("request canceled"), want: OutcomeClientCanceled},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "http://backend.test/", nil)
			request = request.WithContext(test.ctx)
			if got := classifyError(request, test.err); got != test.want {
				t.Errorf("classifyError() = %q; want %q", got, test.want)
			}
		})
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "connection timed out" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

var _ net.Error = timeoutError{}
