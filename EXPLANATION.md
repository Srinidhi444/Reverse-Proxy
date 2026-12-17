# Gale: Internal Architecture and Engineering Decisions

This document describes the behavior of the current source tree. Where this differs
from the initial feature outline, the implementation is treated as authoritative.

## 1. Introduction and design goals

Gale is a standalone Go HTTP reverse proxy and traffic gateway. It accepts a static
YAML configuration, maps paths to named services, chooses an eligible endpoint, and
uses Go's HTTP reverse proxy to relay requests and responses.

The implementation aims to keep responsibilities distinct:

- Configuration describes services, endpoints, routes, and listener timeouts.
- The router maps a request path to a service.
- Balancers select among endpoints but do not perform health checks.
- Health and circuit-breaker managers own their respective runtime state.
- A lease accounts for a selected endpoint's active request reservation.
- A breaker permit records the outcome of an individual request.
- The proxy owns HTTP forwarding and outcome classification.
- The executable owns construction, logging, signal handling, and shutdown.

The design favors a small set of explicit V1 behaviors over dynamic policy
configuration. Runtime state is process-local; there is no control plane or shared
state between Gale instances.

## 2. Overall architecture

```mermaid
flowchart TD
    YAML[YAML file] --> Loader[config.Load and Validate]
    Loader --> Runtime[runtime.BuildWithLogger]
    Runtime --> Services[Services and endpoint objects]
    Runtime --> Health[Health manager and checker]
    Runtime --> Breakers[Circuit breaker manager]
    Services --> Balancers[Round Robin or Least Connections]
    Health --> Balancers
    Breakers --> Balancers
    Main[cmd/gale] --> Router[Path router]
    Main --> Proxy[Per-endpoint ReverseProxy handlers]
    Main --> Server[HTTP server]
    Client[Client] --> Server
    Server --> Router
    Router --> Balancers
    Balancers --> Lease[Endpoint lease and breaker permit]
    Lease --> Proxy
    Proxy --> Transport[Shared service transport]
    Transport --> Backend[Upstream endpoint]
    Backend --> Proxy
    Proxy --> Server
    Server --> Client
```

Startup proceeds in `cmd/gale`: load YAML, log its successful parse, build the
runtime, log configured services/endpoints/strategies, start health checks and wait
for their initial cycle, then construct the router, proxy, and HTTP server. The server
binds its listener before signaling readiness and accepting traffic. A bind error is
returned to `main`, which logs the error and exits non-zero.

The runtime creates one `http.Transport` per service and one balancer per service.
Each endpoint gets a health record and a circuit breaker. The shared logger is
created once in `main` and passed to the runtime managers, proxy, and server.

The container build uses an official Go Alpine image only for compilation and a
`scratch` runtime stage. `CGO_ENABLED=0` produces a static Linux executable; the build
stage contributes only that executable and the CA certificate bundle to the runtime.
The pure-Go resolver uses the resolver configuration Docker supplies. Gale writes no
application files and needs no shell or timezone database, so a larger distroless
runtime would add assets the current executable does not use. The final image runs
as numeric UID/GID 65532, exposes the example port 8080, and contains no deployment
config. Its exec-form entrypoint makes Gale PID 1 so Docker's SIGTERM is delivered
to the Go signal handler.

## 3. Configuration subsystem

`internal/config/config.go` defines the YAML structures:

- `Config`: server, named services, and routes.
- `ServerConfig`: address and read, write, and idle timeouts.
- `ServiceConfig`: load-balancing name and a list of endpoint URLs.
- `EndpointConfig`: URL.
- `RouteConfig`: path, match type, and service name.

`config.Load` opens the requested file and decodes one YAML document with
`yaml.Decoder.KnownFields(true)`. Unknown fields are rejected rather than ignored.
`Config.Validate` performs semantic validation before runtime construction:

- Server address is non-empty and all three server durations parse and are positive.
- At least one service and route must exist.
- Each service has a supported strategy and at least one endpoint.
- Endpoint URLs must be HTTP or HTTPS, have a host, and must not contain URL user
  information or fragments.
- Routes use an absolute path, an `exact` or `prefix` match, and a known service.
- Duplicate route definitions with the same match type and path are rejected.

Invalid endpoint URL diagnostics omit the URL contents so credentials are not copied
into startup error logs. Runtime endpoint IDs are generated as `service:index` rather
than embedding URLs, which also prevents URL query values from appearing in logs.

Configuration and runtime state are separate. The YAML is read and validated once at
startup; the router and services retain the resulting in-memory objects. There is no
watcher, reload API, or atomic configuration replacement in V1.

The binary's default config path is `configs/gale.yaml`, relative to its working
directory. The Docker image intentionally contains no config file; a deployment
must mount one and pass its path.

## 4. Router

`internal/router.Router.Match` uses `r.URL.Path`; it does not match the request host.
It performs two passes:

1. Return the first exact route whose path equals the request path.
2. Among matching prefixes, choose the route with the longest configured prefix.

Prefix matching accepts equality, accepts `/` as the root prefix, and otherwise
requires the next character after the prefix to be `/`. Thus `/users` matches
`/users` and `/users/42`, but not `/users-old`.

Exact matches are checked before prefixes regardless of their position in the route
list. Equal-length prefixes retain the first matching route in configuration order.
Validation prevents duplicate route definitions with the same match and path.
Unmatched paths return `router.ErrNoRoute`; the server turns this into HTTP 404.

Path rewriting is not implemented as a route feature. The reverse proxy combines
the configured upstream base URL with the incoming request URL using Go's
`ProxyRequest.SetURL`; route matching itself does not strip or replace a route prefix.

## 5. Service and endpoint model

A runtime `upstream.Service` groups a name, endpoint pointers, one HTTP transport,
and one balancer. Each `upstream.Endpoint` contains an ID and parsed URL. A service's
endpoint list preserves the order in its YAML definition.

Runtime IDs use `service:index` (one-based within that service). This avoids exposing
full URLs in logs and remains deterministic as long as that service's endpoint order
does not change. Reordering the config changes the index; IDs are internal runtime
identifiers, not durable external resource IDs. The URL itself remains available to
the proxy and transport but is not written as an access-log attribute.

The balancer, health manager, circuit-breaker manager, and proxy refer to endpoints
by the same ID. Service names and endpoint IDs are separate log attributes.

## 6. Load balancing

Both balancers implement the `upstream.Balancer` interface and return an
`upstream.Lease`. They consult the health provider first and request a circuit-breaker
permit only for a healthy candidate. A candidate denied by its breaker is skipped;
if none remain, acquisition returns `ErrNoEndpoints`. The server responds with 503
when acquisition fails.

### Round Robin

`RoundRobin` holds a cloned endpoint slice, a current index, and a mutex. Each
acquisition scans from the current index, skipping unhealthy endpoints and endpoints
whose breaker denies admission. It advances the index only after selecting an
endpoint. The mutex serializes selection and index updates.

The balancer has no per-request reservation count, so its returned lease has no
release callback. Its breaker permit still needs to be completed or abandoned by the
server after forwarding.

### Least Connections

`LeastConnections` tracks active request reservations by endpoint ID. Under its
mutex, acquisition gathers healthy endpoints and their active counts, then performs
a stable ascending sort. The starting scan index provides rotating tie order. It
tries candidates in that order until a breaker grants a permit.

The active count is incremented only after breaker admission succeeds. The returned
lease captures the selected endpoint and a release closure. When the request ends,
the closure decrements that endpoint's count. The lease's `sync.Once` ensures the
closure runs no more than once.

Health checking is intentionally outside both algorithms. A separate manager owns
health state and exposes the small `HealthProvider.IsHealthy` interface; this keeps
selection policy from also owning probe scheduling, HTTP calls, or health thresholds.

## 7. Health-check subsystem

`health.Manager` owns a synchronized state record per registered endpoint. New
records start `unknown`. A first successful check establishes `healthy`; a first
failed check establishes `unhealthy`. After that, consecutive failures and successes
are compared with the configured thresholds. In Gale's runtime these are three
failures and two recovery successes. Unknown and unhealthy endpoints are not eligible
because `IsHealthy` returns true only for the `healthy` state.

`health.Checker` registers its endpoint list with the manager when constructed. It
uses an HTTP client with a two-second timeout, disables redirect following, and
checks the configured path (runtime default `/health`) at a five-second interval.
The runtime uses up to ten workers per cycle. A 2xx response records success; other
statuses and transport errors record failure. A context cancellation does not count
as an endpoint failure.

The checker performs an initial check cycle before closing its readiness channel.
`Runtime.StartHealthChecks` waits on that channel, and `main` does not start the
HTTP listener until that initial cycle finishes. A failed initial check marks that
endpoint unhealthy; it does not prevent Gale from starting if other endpoints remain
or if all endpoints are unhealthy.

The manager logs health state transitions, not every probe. `RecordFailure` and
`RecordSuccess` emit endpoint ID, old and new states, and a reason only when the
state changes. Repeated checks in an unchanged state do not create periodic log
noise.

Health is runtime state rather than a field in endpoint configuration: the same
configured URL can move between healthy and unhealthy as checks complete, without
mutating the config object.

## 8. Circuit-breaker subsystem

Each endpoint receives its own `circuitbreaker.Breaker`. The runtime defaults are
five failures to open, two successful half-open trials to close, a ten-second open
duration, and at most two concurrent half-open permits.

- **CLOSED:** `Allow` grants permits. Failed completions increment the failure count;
  success resets it. Reaching the threshold opens the breaker.
- **OPEN:** `Allow` denies requests until the open duration has elapsed.
- **HALF-OPEN:** Once the duration has elapsed, the next `Allow` lazily changes the
  state and may grant a limited trial permit. A failed trial reopens the breaker;
  enough successful trials close it.

There is no timer or background goroutine to move an open breaker. The transition
occurs only when a request attempts admission after the recovery interval.

```mermaid
stateDiagram-v2
    [*] --> CLOSED
    CLOSED --> OPEN: failure threshold reached
    OPEN --> HALF_OPEN: Allow after open duration
    HALF_OPEN --> OPEN: trial failure
    HALF_OPEN --> CLOSED: success threshold reached
```

Every permit captures the breaker state and a generation number. `Complete` and
`Abandon` compare both against the current breaker before modifying state. A result
from an earlier generation is ignored, so a late completion cannot change a breaker
after a newer transition. `sync.Once` makes each permit terminal action one-shot.

Breaker logs are emitted at the transition site and include endpoint ID, previous
state, new state, and reason. They are endpoint-scoped events; periodic denials while
the breaker remains open are not individually logged.

Per-endpoint breakers isolate failures: one unhealthy backend does not automatically
block other endpoints in the same service. A service-wide breaker would discard this
distinction and prevent healthy siblings from serving.

## 9. Request acquisition and lease lifecycle

The request path composes health eligibility, breaker admission, and the selected
balancer:

1. The HTTP handler matches the request path to a service.
2. The service balancer scans its endpoint list.
3. The health provider excludes endpoints that are not healthy.
4. For each remaining candidate, the breaker manager attempts to grant a permit.
5. The balancer returns an eligible endpoint and lease; Least Connections also
   increments its active count.
6. The proxy forwards the request to that endpoint.
7. The proxy classifies the outcome.
8. The server completes the breaker permit as success or failure, or abandons it for
   a neutral/unknown outcome.
9. Deferred lease release decrements the Least Connections reservation.

These are distinct concepts:

- **Endpoint:** configured upstream identity and URL.
- **Lease:** ownership of a logical balancer reservation for one request. It is not
  a socket or network connection.
- **Circuit-breaker permit:** permission to issue a request and a handle for
  reporting its result. It does not release a balancer reservation.
- **Network connection:** managed and pooled by `http.Transport`, not by the lease.

Permit completion answers “what happened to this upstream attempt?” Lease release
answers “is this endpoint still serving an active request?” Separating them lets
health/breaker admission work with either balancer, while Least Connections tracks
in-flight requests. In the server, permit handling and lease release are deferred or
explicitly finished on their own paths.

## 10. Reverse proxy and transport management

`proxy.New` builds one `httputil.ReverseProxy` per endpoint ID. Its `Rewrite` callback
sets the endpoint URL, adds the standard `X-Forwarded-*` values, and forwards the
validated request ID. `ModifyResponse` records status-based outcomes. `ErrorHandler`
classifies transport errors and returns HTTP 502 to the caller.

Each service owns one cloned `http.Transport`, shared by all its endpoint proxy
handlers. The runtime configures connection limits and reuse, a 30-second keep-alive,
90-second idle-connection timeout, five-second dial and TLS handshake timeouts, and
a ten-second response-header timeout. HTTPS upstreams use the system CA bundle.

Reusing a transport preserves connection pooling and avoids repeated socket and TLS
setup. Creating a transport per request would defeat pooling and could exhaust
connections or file descriptors under load.

The incoming request context is copied into the outbound proxy request. Client
cancellation and the server's fixed 30-second request context timeout therefore
propagate to the upstream operation and response body. The transport additionally
has five-second dial and TLS handshake timeouts and a ten-second response-header
timeout. None of these proxy/transport values are YAML fields.

## 11. Request outcome classification

`proxy.Outcome` distinguishes:

- **Success:** an upstream response below HTTP 500. A 4xx is included because it
  demonstrates that the endpoint returned an HTTP response and was reachable.
- **Upstream 5xx:** `ModifyResponse` sees status 500 or higher.
- **Connection failure:** a proxy transport error that is not classified as timeout
  or client cancellation.
- **Timeout:** a deadline error or a `net.Error` with `Timeout() == true`.
- **Client cancellation:** the request context or transport error is canceled.

The server calls `Permit.Complete(true)` for success, `Complete(false)` for outcomes
marked as failures, and `Abandon()` for neutral outcomes such as client cancellation
or an unknown proxy result. Thus client cancellation does not count against the
endpoint's breaker. A 4xx response completes as success for breaker purposes even
though it can represent an application-level error for the client.

## 12. HTTP server and request lifecycle

The server matches a request, creates a 30-second request context, and asks the
service balancer for a lease. An unmatched route returns 404; if no endpoint can be
acquired, it returns 503. Once an endpoint is selected, the proxy performs the
forwarding and writes the upstream response (or 502 on a transport error).

The handler records the response status and emits one request-completion log when
the handler returns. It includes method, path without query, service, selected
endpoint, status, duration, outcome, and request ID. An upstream failure also has a
separate detailed failure event; the request-completion record does not duplicate
the error string.

The response writer wrapper records final status codes and implements `Unwrap` so
`http.ResponseController` operations used by the reverse proxy can reach the
underlying writer.

## 13. Structured logging

`cmd/gale` constructs one JSON `slog.Logger` writing to standard output. That same
logger is passed to the runtime managers, proxy, and server. The executable logs
configuration load, services/endpoints and strategies, health-check startup, actual
listener startup, graceful shutdown, and startup/shutdown errors.

Request IDs use the `X-Request-ID` header. Existing IDs are accepted only when they
are 1–128 ASCII alphanumeric characters or `-`, `_`, `.`, and `:`. Otherwise Gale
generates 16 random bytes with UUID-v4 version/variant bits and hex-encodes them.
The response returns the ID and the reverse proxy explicitly forwards it upstream.

Request paths are logged without query strings. The proxy removes credentials and
query data from the request URL when it appears in a transport error, and runtime
endpoint IDs do not contain URLs. Authorization headers, cookies, and request bodies
are not included in log attributes.

Upstream failures are logged once by the proxy with service, endpoint, method, path,
request ID, error detail, and failure classification. The server separately emits
the required completion record, without logging the same error detail again.
Health and breaker messages are emitted on state transitions rather than every
periodic health check or every open-breaker denial.

The normal executable path supplies a shared logger through `BuildWithLogger`.
Compatibility constructors such as `runtime.Build` and the manager constructors
without a logger remain available and do not emit manager transition logs.

## 14. Graceful shutdown and resource ownership

`main` subscribes to interrupt and SIGTERM using `signal.NotifyContext`. The same
context is passed to the health checker. When canceled, the checker stops scheduling
cycles and its current HTTP probes observe cancellation. The main routine then calls
`http.Server.Shutdown` with a fresh ten-second context. This stops accepting new
connections and waits for active HTTP handlers to finish until the deadline.

After `run` returns, `Runtime.CloseIdleConnections` closes idle upstream transport
connections. Active handler requests are owned by `net/http` and drained by
`Shutdown`; the `http.Transport` owns and manages upstream network connections.

The checker has cancellation but no explicit `Wait`/join exposed by
`Runtime.StartHealthChecks`. Main does not wait on a checker-done channel before
returning. It normally exits the checker via context cancellation, but explicit
background-goroutine joining would make shutdown completion more observable and is
a possible future improvement. If HTTP shutdown exceeds ten seconds, the error is
returned and logged; the process then exits non-zero.

## 15. Concurrency and correctness

- Both balancers serialize their mutable selection state with a mutex.
- Least Connections increments and decrements active counts under its mutex.
- `Lease.Release` uses `sync.Once` to prevent duplicate decrements.
- Each breaker guards state and counters with a mutex.
- Each permit is one-shot and verifies its state/generation before applying a result.
- The health manager protects state maps and records with an RW mutex.
- A shared `http.Transport` is safe for concurrent use and pools connections.
- Request outcome tracking uses a mutex because proxy callbacks and the main handler
  observe the same request-scoped tracker.
- Request metadata is attached to the request context; it is not stored in mutable
  global state.
- The shared `slog.Logger` and its handlers support concurrent logging.

The tests exercise both balancers with health and breaker admission, manager state
transitions, request-ID forwarding, failure classifications, runtime endpoint IDs,
and safe validation errors. The race detector is useful for checking the shared
manager, tracker, and reservation state under concurrent execution.

## 16. Engineering decisions and trade-offs

Alternatives in this table are engineering comparisons, not claims that every
alternative was part of a recorded historical decision.

| Decision | Chosen approach | Alternative considered | Reason / status |
|---|---|---|---|
| Application shape | Standalone executable in `cmd/gale` | Public library API or control-plane service | Matches the V1 run-from-config workflow; internals remain package-separated. |
| Configuration format | Strict YAML | JSON, TOML, environment-only config | YAML is readable for routes and endpoint lists; unknown fields fail fast. |
| Configuration lifecycle | Validate once at startup | Hot reload and live state replacement | Keeps runtime state ownership simple; hot reload is not implemented. |
| Routing | Exact and prefix path rules | Regex, host rules, or arbitrary predicates | Predictable matching with exact precedence and longest-prefix selection; host matching is not implemented. |
| Load balancing | Round Robin and Least Connections | Random, weighted, or adaptive scheduling | Covers simple rotation and active-load awareness without external dependencies. |
| Health ownership | Separate manager/checker queried through an interface | Probe inside every balancer | Separates HTTP probe scheduling and state from selection algorithms. |
| Circuit-breaker scope | One breaker per endpoint | One breaker per service | Isolates a single failing backend while siblings remain eligible. |
| Half-open transition | Lazy on a post-duration `Allow` call | Timer or background transition goroutine | Avoids another timer lifecycle and makes admission the transition point. |
| Upstream transport | One reusable transport per service | New transport per request or per endpoint | Reuses Go's connection pools and keeps service-level transport settings together. |
| Proxy implementation | `httputil.ReverseProxy` | Hand-written HTTP relay | Uses the standard library's established request/response forwarding behavior. |
| Least Connections ownership | Lease with one-shot release | Manual counter changes at every caller branch | Centralizes the reservation cleanup invariant. |
| Circuit outcome ownership | Separate breaker permit | Put breaker counters in the lease | Keeps request-result reporting independent from reservation release. |
| Health checks in V1 | Active HTTP checks | Passive failure-only health | Active checks can recover idle endpoints; passive checks are deferred. |
| Retry policy | No automatic retry | Retry failed upstream requests | Avoids replaying non-idempotent requests and hiding latency/failure in V1. |
| Protocol scope | Plain HTTP listener; HTTP/2 attempt disabled for upstream transport | TLS listener, HTTP/2, or gRPC proxy | Keeps the V1 listener and forwarding scope small; HTTPS upstream URLs are supported. |
| Logging | Shared standard-library `slog` JSON logger | Third-party logger or tracing backend | Structured records without adding a logging dependency or external service. |
| Distribution | Multi-stage Go build plus `scratch` runtime | Require users to build Go locally; use a larger distroless runtime | The static binary needs only CA certificates and Docker-provided DNS configuration, so the smaller runtime is sufficient. |
| Metrics | No metrics endpoint | Prometheus or another metrics exporter | Avoids adding an observability API before its semantics and lifecycle are defined. |

## 17. Current limitations and future improvements

Current limitations in the source:

- No configuration reload, host-based routing, TLS termination, authentication, or
  rate limiting.
- No retries, passive health, weighted/canary policy, or service discovery.
- No metrics endpoint, tracing integration, admin API, or dashboard.
- Active health and breaker values are constants in runtime construction rather than
  YAML options.
- Health-check goroutine cancellation has no explicit join.
- Request timeout and graceful-shutdown timeout are fixed in code.
- The server binds plain HTTP; the upstream transport is configured not to attempt
  HTTP/2.

Potential future work includes configurable health/breaker policies, an explicit
checker shutdown/join API, carefully specified retries for safe methods, metrics,
host matching, and TLS termination. Those are not current capabilities.

## 18. Testing strategy

The current tests are focused on:

- Balancer integration with health eligibility, breaker admission, recovery, permit
  completion, and Least Connections lease accounting.
- Circuit-breaker transitions and structured transition attributes.
- Health-state transitions and the absence of logs for intermediate non-transition
  observations.
- Proxy outcome classification, upstream 5xx/connection-failure logs, and omission of
  request secrets.
- Request-ID validation/forwarding behavior and request-completion log attributes.
- Runtime endpoint IDs and config validation that avoids exposing URL credentials.
- Loading and validating the shipped example YAML.

Run the unit and integration test packages from the repository root with
`go test ./...`. `go test -race ./...` can additionally check concurrent state when
CGO and a C compiler are available. `go build ./...` verifies all packages compile.

Docker verification is separate from Go tests: build with `docker build`, then run
the image with a mounted config and live upstreams to check port reachability,
request forwarding, log output, and SIGTERM shutdown. A successful Go test run does
not verify that a Docker daemon is available or that an image can be built.
