package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/Srinidhi444/Reverse-Proxy/internal/requestid"
	"github.com/Srinidhi444/Reverse-Proxy/internal/upstream"
)

type Proxy struct {
	logger  *slog.Logger
	proxies map[string]*httputil.ReverseProxy
}

func New(
	logger *slog.Logger,
	services map[string]*upstream.Service,
) *Proxy {
	p := &Proxy{
		logger:  logger,
		proxies: make(map[string]*httputil.ReverseProxy),
	}

	// Build one ReverseProxy per endpoint.
	for _, service := range services {
		for _, endpoint := range service.Endpoints {
			p.proxies[endpoint.ID] = p.newReverseProxy(
				service.Name,
				endpoint,
				service.Transport,
			)
		}
	}

	return p
}

func (p *Proxy) newReverseProxy(
	serviceName string,
	endpoint *upstream.Endpoint,
	transport http.RoundTripper,
) *httputil.ReverseProxy {
	targetURL := endpoint.URL

	return &httputil.ReverseProxy{
		Transport: transport,

		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(targetURL)
			pr.SetXForwarded()
			requestID := pr.In.Header.Get(requestid.Header)
			if requestID == "" {
				pr.Out.Header.Del(requestid.Header)
			} else {
				pr.Out.Header.Set(requestid.Header, requestID)
			}
		},

		ModifyResponse: func(resp *http.Response) error {
			tracker := trackerFromContext(resp.Request.Context())
			if tracker == nil {
				return nil
			}

			if resp.StatusCode >= http.StatusInternalServerError {
				tracker.Set(OutcomeUpstream5xx)
				info := requestInfoFromContext(resp.Request.Context())
				p.logUpstreamFailure(
					serviceName,
					endpoint.ID,
					info,
					OutcomeUpstream5xx,
					fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode),
					resp.StatusCode,
				)
			} else {
				// A 4xx response still proves the upstream is reachable.
				tracker.Set(OutcomeSuccess)
			}

			return nil
		},

		ErrorHandler: func(
			w http.ResponseWriter,
			r *http.Request,
			err error,
		) {
			tracker := trackerFromContext(r.Context())

			outcome := classifyError(r, err)
			if tracker != nil {
				tracker.Set(outcome)
			}

			info := requestInfoFromContext(r.Context())
			p.logUpstreamFailure(
				serviceName,
				endpoint.ID,
				info,
				outcome,
				safeErrorDetails(err, r.URL),
				0,
			)

			http.Error(w, "Bad Gateway", http.StatusBadGateway)
		},
	}
}

func (p *Proxy) Forward(
	w http.ResponseWriter,
	r *http.Request,
	serviceName string,
	endpoint *upstream.Endpoint,
) Outcome {
	reverseProxy, exists := p.proxies[endpoint.ID]
	if !exists {
		p.logger.Error(
			"reverse proxy not found",
			"service", serviceName,
			"endpoint_id", endpoint.ID,
			"request_id", r.Header.Get(requestid.Header),
		)
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return OutcomeUnknown
	}

	tracker := &outcomeTracker{}
	info := requestInfo{
		method:    r.Method,
		path:      r.URL.Path,
		requestID: r.Header.Get(requestid.Header),
	}
	ctx := withRequestInfo(r.Context(), info)
	ctx = withTracker(ctx, tracker)

	reverseProxy.ServeHTTP(w, r.WithContext(ctx))

	return tracker.Get()
}

func safeErrorDetails(err error, requestURL *url.URL) string {
	details := err.Error()
	if requestURL == nil {
		return details
	}

	sanitizedURL := *requestURL
	sanitizedURL.User = nil
	sanitizedURL.RawQuery = ""
	sanitizedURL.ForceQuery = false
	sanitizedURL.Fragment = ""

	return strings.ReplaceAll(details, requestURL.String(), sanitizedURL.String())
}

func (p *Proxy) logUpstreamFailure(
	serviceName, endpointID string,
	info requestInfo,
	outcome Outcome,
	errorDetails string,
	statusCode int,
) {
	attributes := []any{
		"service", serviceName,
		"endpoint_id", endpointID,
		"method", info.method,
		"path", info.path,
		"request_id", info.requestID,
		"error", errorDetails,
		"failure_classification", outcome.String(),
	}
	if statusCode != 0 {
		attributes = append(attributes, "status_code", statusCode)
	}

	if outcome == OutcomeClientCanceled {
		p.logger.Warn("upstream request failed", attributes...)
	} else {
		p.logger.Error("upstream request failed", attributes...)
	}
}

func classifyError(r *http.Request, err error) Outcome {
	// A disconnected or canceled client should not count against the endpoint.
	if errors.Is(r.Context().Err(), context.Canceled) ||
		errors.Is(err, context.Canceled) {
		return OutcomeClientCanceled
	}

	if errors.Is(r.Context().Err(), context.DeadlineExceeded) ||
		errors.Is(err, context.DeadlineExceeded) {
		return OutcomeTimeout
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return OutcomeTimeout
	}

	return OutcomeConnectionFailure
}
