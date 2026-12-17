package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/Srinidhi444/Reverse-Proxy/internal/proxy"
	"github.com/Srinidhi444/Reverse-Proxy/internal/requestid"
	"github.com/Srinidhi444/Reverse-Proxy/internal/router"
)

type Server struct {
	httpServer *http.Server
	router     *router.Router
	logger     *slog.Logger
	proxy      *proxy.Proxy
	ready      chan struct{}
	readyOnce  sync.Once
}

const requestTimeout = 30 * time.Second

func New(
	address string,
	readTimeout, writeTimeout, idleTimeout time.Duration,
	router *router.Router,
	logger *slog.Logger,
	proxyManager *proxy.Proxy,
) *Server {
	srv := &Server{
		router: router,
		logger: logger,
		proxy:  proxyManager,
		ready:  make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.handleRequest)

	srv.httpServer = &http.Server{
		Addr:         address,
		Handler:      mux,
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}

	return srv
}

func (s *Server) handleRequest(w http.ResponseWriter, r *http.Request) {
	startedAt := time.Now()
	requestID := r.Header.Get(requestid.Header)
	if !requestid.Valid(requestID) {
		var err error
		requestID, err = requestid.New()
		if err != nil {
			s.logger.Error("failed to generate request ID", "error", err)
		}
	}

	response := &statusRecorder{ResponseWriter: w}
	serviceName := ""
	endpointID := ""
	outcome := "unknown"

	if requestID != "" {
		r.Header.Set(requestid.Header, requestID)
		response.Header().Set(requestid.Header, requestID)
	}

	defer func() {
		statusCode := response.statusCode
		if statusCode == 0 {
			statusCode = http.StatusOK
		}

		attributes := []any{
			"request_id", requestID,
			"method", r.Method,
			"path", r.URL.Path,
			"service", serviceName,
			"endpoint_id", endpointID,
			"status_code", statusCode,
			"duration", time.Since(startedAt),
			"outcome", outcome,
		}
		if statusCode >= http.StatusInternalServerError {
			s.logger.Warn("HTTP request completed", attributes...)
		} else {
			s.logger.Info("HTTP request completed", attributes...)
		}
	}()

	if requestID == "" {
		outcome = "request_id_generation_failed"
		http.Error(response, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	service, err := s.router.Match(r)
	if err != nil {
		outcome = "no_route"
		http.NotFound(response, r)
		return
	}
	serviceName = service.Name

	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()

	r = r.WithContext(ctx)

	lease, err := service.Balancer.Acquire()
	if err != nil {
		outcome = "upstream_unavailable"
		http.Error(response, "Service unavailable", http.StatusServiceUnavailable)
		return
	}

	defer lease.Release()

	endpoint := lease.Endpoint
	endpointID = endpoint.ID

	requestOutcome := s.proxy.Forward(response, r, service.Name, endpoint)
	outcome = requestOutcome.String()

	if lease.Permit != nil {
		switch {
		case requestOutcome == proxy.OutcomeSuccess:
			lease.Permit.Complete(true)

		case requestOutcome.IsFailure():
			lease.Permit.Complete(false)

		default:
			lease.Permit.Abandon()
		}
	}

}

func (s *Server) Start() error {
	listener, err := net.Listen("tcp", s.httpServer.Addr)
	if err != nil {
		return fmt.Errorf("failed to start server: %w", err)
	}

	s.readyOnce.Do(func() {
		close(s.ready)
	})
	s.logger.Info("HTTP server started", "address", s.httpServer.Addr)

	if err := s.httpServer.Serve(listener); err != nil &&
		!errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("HTTP server failed: %w", err)
	}

	return nil
}

func (s *Server) Shutdown(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

func (s *Server) Ready() <-chan struct{} {
	return s.ready
}

type statusRecorder struct {
	http.ResponseWriter
	statusCode int
}

func (w *statusRecorder) WriteHeader(statusCode int) {
	if w.statusCode != 0 {
		return
	}
	if statusCode >= http.StatusOK || statusCode == http.StatusSwitchingProtocols {
		w.statusCode = statusCode
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *statusRecorder) Write(body []byte) (int, error) {
	if w.statusCode == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
