package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Srinidhi444/Reverse-Proxy/internal/config"
	"github.com/Srinidhi444/Reverse-Proxy/internal/proxy"
	"github.com/Srinidhi444/Reverse-Proxy/internal/requestid"
	"github.com/Srinidhi444/Reverse-Proxy/internal/router"
	"github.com/Srinidhi444/Reverse-Proxy/internal/upstream"
)

func TestRequestIDForwardingAndRequestLog(t *testing.T) {
	receivedIDs := make(chan string, 2)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedIDs <- r.Header.Get(requestid.Header)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer backend.Close()

	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatalf("parse backend URL: %v", err)
	}

	endpoint := &upstream.Endpoint{ID: "users:backend-1", URL: target}
	service := &upstream.Service{
		Name:      "users",
		Endpoints: []*upstream.Endpoint{endpoint},
		Transport: http.DefaultTransport.(*http.Transport).Clone(),
		Balancer:  staticBalancer{endpoint: endpoint},
	}

	for _, test := range []struct {
		name       string
		incomingID string
		wantSameID bool
	}{
		{name: "accept valid ID", incomingID: "client-request-42", wantSameID: true},
		{name: "replace invalid ID", incomingID: "invalid request id"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			proxyManager := proxy.New(logger, map[string]*upstream.Service{"users": service})
			requestRouter := router.New(
				[]config.RouteConfig{{Path: "/api", Match: "prefix", Service: "users"}},
				map[string]*upstream.Service{"users": service},
			)
			srv := New(":0", time.Second, time.Second, time.Second, requestRouter, logger, proxyManager)

			request := httptest.NewRequest(
				http.MethodGet,
				"http://gale.test/api/items?token=private-query",
				nil,
			)
			request.Header.Set(requestid.Header, test.incomingID)
			request.Header.Set("Authorization", "Bearer private-token")
			request.Header.Set("Cookie", "session=private-cookie")
			response := httptest.NewRecorder()

			srv.handleRequest(response, request)

			upstreamID := <-receivedIDs
			responseID := response.Header().Get(requestid.Header)
			if responseID == "" || upstreamID != responseID {
				t.Fatalf("request ID response=%q upstream=%q; want matching non-empty IDs", responseID, upstreamID)
			}
			if !requestid.Valid(responseID) {
				t.Fatalf("request ID %q is invalid", responseID)
			}
			if test.wantSameID && responseID != test.incomingID {
				t.Fatalf("request ID = %q; want existing ID %q", responseID, test.incomingID)
			}
			if !test.wantSameID && responseID == test.incomingID {
				t.Fatalf("invalid request ID %q was preserved", responseID)
			}
			if response.Code != http.StatusAccepted {
				t.Fatalf("response status = %d; want %d", response.Code, http.StatusAccepted)
			}

			var record map[string]any
			if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
				t.Fatalf("decode request log: %v", err)
			}
			assertLogAttribute(t, record, "request_id", responseID)
			assertLogAttribute(t, record, "method", http.MethodGet)
			assertLogAttribute(t, record, "path", "/api/items")
			assertLogAttribute(t, record, "service", "users")
			assertLogAttribute(t, record, "endpoint_id", endpoint.ID)
			assertLogAttribute(t, record, "outcome", "success")
			if record["status_code"] != float64(http.StatusAccepted) {
				t.Errorf("status_code = %v; want %d", record["status_code"], http.StatusAccepted)
			}
			if _, exists := record["duration"]; !exists {
				t.Error("request log is missing duration")
			}
			for _, secret := range []string{"private-query", "private-token", "private-cookie"} {
				if strings.Contains(logs.String(), secret) {
					t.Errorf("request log contains sensitive value %q", secret)
				}
			}
		})
	}
}

type staticBalancer struct {
	endpoint *upstream.Endpoint
}

func (b staticBalancer) Acquire() (*upstream.Lease, error) {
	return upstream.NewLease(b.endpoint, nil, nil), nil
}

func assertLogAttribute(t *testing.T, record map[string]any, key, want string) {
	t.Helper()
	if got, _ := record[key].(string); got != want {
		t.Errorf("%s = %q; want %q", key, got, want)
	}
}
