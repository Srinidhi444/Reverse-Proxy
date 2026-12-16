package proxy

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"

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
				endpoint,
				service.Transport,
			)
		}
	}

	return p
}

func (p *Proxy) newReverseProxy(
	endpoint *upstream.Endpoint,
	transport http.RoundTripper,
) *httputil.ReverseProxy {
	targetURL := endpoint.URL

	return &httputil.ReverseProxy{
		Transport: transport,

		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(targetURL)
			pr.SetXForwarded()
		},

		ModifyResponse: func(resp *http.Response) error {
			tracker := trackerFromContext(resp.Request.Context())
			if tracker == nil {
				return nil
			}

			if resp.StatusCode >= http.StatusInternalServerError {
				tracker.Set(OutcomeUpstream5xx)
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

			p.logger.Error(
				"error forwarding request",
				"error", err,
				"outcome", outcome,
				"method", r.Method,
				"path", r.URL.Path,
				"target", targetURL.String(),
			)

			http.Error(w, "Bad Gateway", http.StatusBadGateway)
		},
	}
}

func (p *Proxy) Forward(
	w http.ResponseWriter,
	r *http.Request,
	endpoint *upstream.Endpoint,
) Outcome {
	reverseProxy, exists := p.proxies[endpoint.ID]
	if !exists {
		p.logger.Error(
			"reverse proxy not found",
			"endpoint", endpoint.ID,
		)
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return OutcomeUnknown
	}

	tracker := &outcomeTracker{}
	ctx := withTracker(r.Context(), tracker)

	reverseProxy.ServeHTTP(w, r.WithContext(ctx))

	return tracker.Get()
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
