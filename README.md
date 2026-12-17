# Gale

Gale is a small Go-based HTTP reverse proxy and traffic gateway. It routes incoming
requests to configured services, selects an eligible backend endpoint, and forwards
the request. Its focus is a straightforward, single-process V1 that can be configured
and run without adding a separate control plane.

Gale is suitable for local development, learning, and simple deployments where a
small set of statically configured HTTP services is sufficient. It is not a
feature-complete ingress controller or a replacement for a tested, highly available
gateway.

## Features

Implemented:

- HTTP reverse proxying with Go's `httputil.ReverseProxy`.
- Strict YAML loading and semantic validation.
- Path routing with exact and prefix matches.
- Round Robin and Least Connections endpoint selection.
- Active endpoint health checks and per-endpoint circuit breakers.
- Shared upstream HTTP transports per service.
- Request IDs and structured JSON logs through Go's `log/slog`.
- Request, connection, response-header, health-check, and graceful-shutdown timeouts.
- Graceful HTTP server shutdown.
- Docker multi-stage build with a non-root, minimal runtime image.

Scope notes:

- Routing currently uses URL paths only; host-based matching is not implemented.
- Gale listens for plain HTTP. It can connect to HTTPS upstreams but does not terminate
  client-side TLS.
- Health-check, breaker, proxy-request, and shutdown timing thresholds are currently
  code defaults, not YAML fields.

## Request flow

```mermaid
flowchart LR
    C[Client] --> S[HTTP server]
    S --> R[Path router]
    R --> V[Service balancer]
    V --> H{Health is healthy?}
    H -->|yes| B{Circuit breaker allows?}
    H -->|no| U[Skip endpoint]
    B -->|yes| L[Endpoint lease and breaker permit]
    B -->|no| U
    L --> P[ReverseProxy]
    P --> T[Shared service transport]
    T --> E[Upstream endpoint]
    E --> P
    P --> S
    S --> C
```

The lease tracks a Least Connections reservation; the circuit-breaker permit tracks
the request result. They have separate completion and cleanup lifecycles.

## Quick start with Docker

Requirements: Docker with a running Linux container engine, Node.js for the two
included demo backends, and `curl` for the request check.

Start each demo backend in a separate terminal from the repository root:

```sh
node backend1/server.js
node backend2/server.js
```

The demo servers answer `/health` immediately and delay normal responses so the
Least Connections strategy is observable.

Build the image:

```sh
docker build -t gale:local .
```

Run Gale with the example config mounted read-only from the host:

```sh
docker run -d --rm --name gale \
  -p 8080:8080 \
  --add-host host.docker.internal:host-gateway \
  --mount "type=bind,source=$(pwd)/examples,target=/etc/gale,readonly" \
  gale:local --config /etc/gale/gale.yaml
```

`host.docker.internal` is provided by Docker Desktop. The `--add-host` mapping also
supports Linux Docker engines that implement the `host-gateway` value. If your engine
already provides this name, the extra-host option may be omitted.

For PowerShell, use:

```powershell
docker run -d --rm --name gale `
  -p 8080:8080 `
  --add-host host.docker.internal:host-gateway `
  --mount "type=bind,source=$((Get-Location).Path)\examples,target=/etc/gale,readonly" `
  gale:local --config /etc/gale/gale.yaml
```

Send a request and inspect Gale's JSON logs:

```sh
curl -i http://localhost:8080/users
docker logs gale
```

Stop the container gracefully. Gale allows up to 10 seconds for HTTP shutdown, so
leave Docker a little more time before it sends SIGKILL:

```sh
docker stop --timeout 15 gale
```

The image uses a `scratch` runtime: the Linux binary is built with CGO disabled, and
the only additional runtime asset is the CA bundle for HTTPS upstreams. Docker
provides the resolver configuration; Gale needs no shell, writable data directory,
or timezone database. A numeric non-root UID runs the process. The image contains
no deployment config; it is supplied through the read-only bind mount. The exec-form
entrypoint keeps Gale as the container process so Docker's SIGTERM reaches its
signal handler.

## Configuration

Gale reads one YAML file at startup. The CLI flag is `--config`; without it, the
binary looks for `configs/gale.yaml` relative to its working directory. The Docker
image does not contain that repository config, so pass a mounted config path when
running the container.

The working example is [`examples/gale.yaml`](examples/gale.yaml):

```yaml
server:
  address: ":8080"
  read_timeout: 10s
  write_timeout: 30s
  idle_timeout: 60s

services:
  demo:
    load_balancer: least_connections
    endpoints:
      - url: "http://host.docker.internal:3001"
      - url: "http://host.docker.internal:3002"

routes:
  - path: "/users"
    match: prefix
    service: demo
```

| Field | Meaning and validation |
|---|---|
| `server.address` | Address passed to the HTTP listener, such as `:8080`. Required and non-empty. |
| `server.read_timeout` | Positive Go duration limiting request reads. |
| `server.write_timeout` | Positive Go duration limiting response writes. |
| `server.idle_timeout` | Positive Go duration for idle keep-alive connections. |
| `services` | Map of service names to service definitions; at least one service is required. |
| `services.<name>.load_balancer` | `round_robin` or `least_connections`. |
| `services.<name>.endpoints` | Non-empty list of HTTP or HTTPS URLs. URLs must have a host and cannot include user info or fragments. |
| `routes` | Non-empty ordered list of route definitions. |
| `routes[].path` | Absolute path beginning with `/`; query and fragment characters are not allowed. |
| `routes[].match` | `exact` or `prefix`. |
| `routes[].service` | Name of a configured service. |

Unknown YAML fields, invalid values, unknown service references, and duplicate
definitions with the same match type and path are rejected. Exact routes are checked
before prefixes; among prefixes, the longest match wins. Prefixes respect path
segment boundaries, so `/users` does not match `/users-old`.

The following operational settings are currently code defaults, not YAML options:

| Setting | Current value |
|---|---:|
| Health failure / recovery thresholds | 3 failures / 2 successes |
| Health-check interval / timeout / path / workers | 5s / 2s / `/health` / 10 |
| Circuit-breaker failure / success thresholds | 5 / 2 |
| Circuit-breaker open duration / half-open concurrent trials | 10s / 2 |
| Proxied request context timeout | 30s |
| Graceful shutdown deadline | 10s |
| Upstream dial / response-header / TLS-handshake timeouts | 5s / 10s / 5s |

The example's `server.*_timeout` values are configuration values; they are not
defaults applied by the binary. Every required server field must be provided.

## Example behavior

The example service has two endpoints and uses Least Connections. The balancer only
considers endpoints whose health state is `healthy` and whose circuit breaker grants
a permit. Requests with equally low active counts are considered in a rotating order.
The demo servers return distinct response bodies, so consecutive or concurrent
requests can be observed with:

```sh
curl http://localhost:8080/users
curl http://localhost:8080/users/profile
```

Health checks use `/health`; an endpoint that fails the configured number of checks
is excluded until its recovery checks succeed. Circuit breakers independently stop
requests to endpoints that exceed their failure threshold.

## Logging and request IDs

Gale writes structured JSON records to standard output. Request completion records
include the method, path (without query), service, endpoint ID, status, duration,
outcome, and request ID. A valid incoming `X-Request-ID` is preserved; otherwise Gale
generates a random ID. The ID is returned to the caller and forwarded upstream.

Upstream failures include a failure classification. Health and circuit-breaker logs
are emitted on state transitions rather than for every periodic check. Authorization
headers, cookies, and request bodies are not logged. In Docker, use `docker logs gale`.

## Project structure

```text
Dockerfile                 multi-stage image definition
.dockerignore              Docker build-context exclusions
README.md                  user guide
EXPLANATION.md             engineering architecture notes
go.mod, go.sum             Go module metadata
cmd/gale/                 executable entrypoint and lifecycle
configs/                  repository-local default config
examples/                 Docker-friendly example config
backend1/, backend2/       small Node.js demo upstreams
internal/
  balancer/                Round Robin and Least Connections
  circuitbreaker/          per-endpoint breaker state and permits
  config/                  YAML types, loading, validation
  health/                  health state and active checker
  proxy/                   ReverseProxy handlers and outcome classification
  requestid/               request-ID validation and generation
  router/                  exact and prefix path routing
  runtime/                 service, endpoint, transport, and manager construction
  server/                  HTTP lifecycle and request handling
  upstream/                shared service, endpoint, lease, and provider interfaces
```

## Limitations and roadmap

Not implemented in this V1:

- Hot configuration reload or dynamic service discovery.
- Host-based routing, TLS termination, authentication, or rate limiting.
- Weighted, canary, or header-based routing.
- Retries, passive health checks, or request hedging.
- Distributed tracing, Prometheus metrics, or an admin dashboard.
- HTTP/2 or gRPC proxy support.

HTTPS upstream URLs are accepted and use the runtime's CA bundle. Client connections
to Gale are plain HTTP in the current server setup.

## Development

The module declares Go `1.27.1`. From the repository root:

```sh
gofmt -w .
go build ./...
go test ./...
go test -race ./...
docker build -t gale:local .
```

The race detector requires CGO and a working C compiler. Docker builds require a
running Docker engine. The tests cover configuration validation, balancer/health/
breaker integration, proxy failure classification and logging, request-ID forwarding,
and runtime endpoint identity.