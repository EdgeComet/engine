---
title: Edge Gateway configuration
description: How to structure Edge Gateway configuration files
---

# Edge Gateway configuration

## Overview

Edge Gateway uses a three-level configuration hierarchy that lets you set defaults globally and override them for specific hosts or URL patterns:

1. **Global** - Default settings for all hosts
2. **Host** - Per-domain overrides
3. **URL Rule** - Path-specific behavior within a host

Almost all settings can be overridden at any level, only a few must be defined at a specific level, such as server configuration at the global level or host identifiers at the host level.

## Configuration validation

Edge Gateway follows a fail-early principle, if the configuration has any issues, the application won't start. This ensures you catch problems during deployment rather than at runtime.

Use the `-t` flag to validate your configuration without starting the server:

```bash
./edge-gateway -c configs/edge-gateway.yaml -t
```

You can also test how specific URLs will be processed by passing a URL as an argument. See [Testing rules](url-rules.md#testing-rules) for details.

## Merge behavior

When settings exist at multiple levels, they merge as follows:

- **Scalar values** - More specific level wins
- **Array values** - Full replacement (no merging of array items)

### Scalar example

::: code-group
```yaml [Global - edge-gateway.yaml]
render:
  timeout: 30s
```

```yaml [Host - example.com.yaml]
render:
  timeout: 45s
```
:::

Result: `timeout` is `45s` for example.com.

### Array example

::: code-group
```yaml [Global - edge-gateway.yaml]
render:
  blocked_resource_types:
    - Image
    - Font
    - Stylesheet
```

```yaml [Host - example.com.yaml]
render:
  blocked_resource_types:
    - Image
```
:::

Result: `blocked_resource_types` is `[image]` for example.com - the host array fully replaces the global array.

## Configuration example

Complete edge-gateway.yaml with all parameters, descriptions, and default values:

```yaml
# Unique identifier for this Edge Gateway instance
# Required for cache sharding
# Default: ""
eg_id: "eg-1"

server:
  # HTTP server listen address
  # Required
  listen: ":10070"

  # Request timeout
  # Required
  timeout: 120s

  # TLS/HTTPS configuration (optional)
  # When enabled, Edge Gateway serves HTTPS alongside HTTP
  tls:
    # Enable HTTPS server
    # Default: false
    enabled: false

    # HTTPS server listen address (must differ from server.listen)
    # Required if enabled
    listen: ":10073"

    # Path to PEM-formatted certificate file
    # Relative paths resolved from config file directory
    # Required if enabled
    cert_file: "/path/to/certificate.pem"

    # Path to PEM-formatted private key file
    # Relative paths resolved from config file directory
    # Required if enabled
    key_file: "/path/to/private-key.pem"

# Internal server for inter-EG and daemon communication
# Required if cache sharding enabled
internal:
  # Listen address (host:port)
  # Default: ""
  listen: "192.168.1.10:10071"

  # Shared secret for authentication
  # Default: ""
  auth_key: "your-secret-key"

redis:
  # Redis connection address
  # Required
  addr: "localhost:6379"

  # Redis authentication password
  # Default: ""
  password: ""

  # Redis database number
  # Default: 0
  db: 0

storage:
  # Base path for cached HTML files
  # Required
  base_path: "/var/cache/edgecomet"

  # Format of new cache files: "none", "snappy", "lz4" or "gzip"
  # Default: "snappy"
  # gzip (level 6) files are about a quarter smaller than snappy's and take
  # about 2 ms longer to write on a large page. Select gzip only once every
  # Edge Gateway and cache reader runs a version that reads .gz files.
  # Existing files keep their format until they expire. See Caching > Compression.
  compression: "snappy"

  # Send a .gz entry's stored bytes, unchanged, to requests that accept gzip,
  # on cache hits and on responses the request itself caches as .gz
  # Default: false
  # Responses served from a .gz entry then carry Vary: Accept-Encoding. Turn it on
  # after checking that the CDN or proxy in front of Edge Gateway relays gzip.
  # See Caching > Serving gzip entries as stored.
  serve_encoded: false

  cleanup:
    # Enable filesystem cleanup worker
    # Required
    enabled: true

    # How often cleanup runs
    # Required
    interval: 1h

    # Extra time beyond stale_ttl before deletion
    # Required
    safety_margin: 2h

render:
  cache:
    # Global render cache TTL
    # Default: 1h
    ttl: 1h

    # HTTP status codes to cache
    # Default: [200, 301, 302, 307, 308, 404]
    status_codes: [200, 301, 302, 307, 308, 404]

    expired:
      # Expiration strategy: "serve_stale" or "delete"
      # Default: "delete"
      strategy: "serve_stale"

      # How long to serve stale cache after expiration
      # Only used with strategy: "serve_stale"
      # Default: nil (disabled)
      stale_ttl: 24h

  events:
    # Page ready signal
    # Lifecycle events: "DOMContentLoaded", "load", "networkIdle", "networkAlmostIdle"
    # Readiness properties: "prerenderContentReady", "prerenderReady"
    #   These wait on a property the page sets on itself and also set
    #   window.isPrerender before any page script runs. They change how redirects
    #   and not-found URLs render - read the render mode guide before using them.
    # Default: "networkIdle"
    wait_for: "networkIdle"

    # Additional wait time after lifecycle event
    # Default: 0s
    additional_wait: 0s

  # Resource types to block during rendering
  # Options: "Document", "Stylesheet", "Image", "Media", "Font", "Script", "TextTrack", "XHR", "Fetch", "Prefetch", "EventSource", "WebSocket", "Manifest", "SignedExchange", "Ping", "CSPViolationReport", "Preflight", "Other"
  # Default: []
  blocked_resource_types:
    - Image
    - Media
    - Font

  # URL patterns to block during rendering
  # Default: []
  blocked_patterns:
    - "*.google-analytics.com"
    - "*.doubleclick.net"

  # Remove executable scripts from rendered HTML
  # Default: true
  strip_scripts: true

  # Scroll to the bottom before capturing HTML, for sites that load content on scroll
  # Costs seconds of render time per render - enable per host, not globally
  # Default: false
  scroll:
    enabled: false

# Behavior for unmatched User-Agent
# Options: "bypass", "block", or dimension name
# Default: "bypass"
unmatched_dimension: "bypass"

# Viewport and User-Agent configurations for different device types
# Each dimension creates separate cache entries
# Dimensions at host level REPLACE global dimensions (no merge)
dimensions:
  desktop:
    # Unique numeric identifier (ID 0 is reserved for built-in bypass dimension)
    # Required, must be unique per host
    id: 1

    # Dimension action
    # Options: "render" (default), "block"
    # "render" - render with Chrome and cache the result
    # "block" - return 403 Forbidden (requires match_ua)
    # "bypass" is reserved for the built-in bypass dimension
    action: "render"

    # Viewport width in pixels
    # Required for render dimensions
    width: 1920

    # Viewport height in pixels
    # Required for render dimensions
    height: 1080

    # User-Agent string for rendering
    # Required for render dimensions
    render_ua: "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"

    # User-Agent patterns to match this dimension
    # Supports: exact, wildcard (*), regexp (~), case-insensitive regexp (~*)
    # Required for block dimensions, recommended for render dimensions
    match_ua:
      - "*Googlebot*"
      - "*Bingbot*"
      - "*baiduspider*"

  mobile:
    id: 2
    action: "render"
    width: 412
    height: 915
    render_ua: "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/114.0.0.0 Mobile Safari/537.36"
    match_ua:
      - "*Googlebot-Mobile*"
      - "*iPhone*"

  # Block dimension - rejects matching User-Agents with 403 Forbidden
  # scrapers:
  #   id: 3
  #   action: "block"
  #   match_ua:
  #     - "*SemrushBot*"
  #     - "*AhrefsBot*"

  # The bypass dimension (ID 0) is auto-injected if not declared.
  # Customize it to add explicit User-Agent matching:
  # bypass:
  #   match_ua:
  #     - "*Chrome*"

bypass:
  # Timeout for origin requests
  # Default: 30s
  timeout: 30s

  # User-Agent for origin requests
  # Required
  user_agent: "EdgeComet/1.0"

  cache:
    # Enable bypass response caching
    # Default: false
    enabled: false

    # TTL for bypass cache
    # Default: 30m
    ttl: 30m

    # Status codes to cache in bypass mode
    # Default: [200]
    status_codes: [200]

registry:
  # Render service selection strategy
  # Options: "least_loaded", "most_available"
  # Default: "least_loaded"
  selection_strategy: "least_loaded"

log:
  # Global log level
  # Options: "debug", "info", "warn", "error", "dpanic", "panic", "fatal"
  # Required
  level: "info"

  console:
    # Enable console output
    # Default: true (if no outputs enabled)
    enabled: true

    # Console format
    # Options: "console" (with colors), "json"
    # Default: "console"
    format: "console"

    # Override global level for console
    # Default: uses global level
    level: "debug"

  file:
    # Enable file output
    # Default: false
    enabled: false

    # Path to log file
    # Required if enabled
    path: "/var/log/edgecomet/edge-gateway.log"

    # File format
    # Options: "text", "json"
    # Default: "text"
    format: "json"

    # Override global level for file
    # Default: uses global level
    level: "info"

    rotation:
      # Max file size in MB
      # Required if file logging enabled
      max_size: 100

      # Max age in days
      # Required if file logging enabled
      max_age: 30

      # Max number of backup files
      # Required if file logging enabled
      max_backups: 5

      # Compress rotated files
      # Default: false
      compress: true

metrics:
  # Enable Prometheus metrics
  # Default: false
  enabled: true

  # Metrics server listen address (MUST differ from server.listen)
  # Required if enabled
  listen: ":10079"

  # Metrics endpoint path
  # Default: "/metrics"
  path: "/metrics"

  # Prometheus metric prefix
  # Default: "EdgeComet"
  namespace: "edgecomet"

tracking_params:
  # Enable parameter stripping
  # Default: true
  strip: true

  # Replace all default params with custom list
  # Use this to completely override defaults
  # Supports: exact, wildcard (*), regexp (~, ~*)
  # params:
  #   - "my_tracking_param"

  # Extend default params with additional patterns
  # Built-in: utm_*, gclid, fbclid, msclkid, _ga, _gl, mc_cid, mc_eid, _ke, ref, referrer
  # Supports: exact, wildcard (*), regexp (~, ~*)
  params_add:
    - "sid"
    - "session_*"

bothit_recache:
  # Enable automatic recache on bot visits
  # Default: false
  enabled: false

  # Recache interval (30m - 24h range)
  # Default: 24h
  interval: 24h

  # Bot User-Agent patterns
  # Supports: exact, wildcard (*), regexp (~, ~*)
  # Default: []
  match_ua:
    - "*Googlebot*"
    - "*Bingbot*"

# Per-host recache concurrency cap (origin protection)
# The cache daemon will hold at most this many in-flight recache requests
# per host at a time. Render and bypass entries both consume a slot.
# Distinct from the cluster-level rs_capacity_reserved knob in
# cache-daemon.yaml (which only paces render-mode dispatch).
# Override per host in hosts.d/*.yaml under `recache.max_concurrent`.
recache:
  # Default cap for hosts without an override; must be >= 1
  # Default: 5
  max_concurrent: 5

cache_sharding:
  # Enable cache sharding across multiple EG instances
  # Default: false
  enabled: false

  # Number of EG instances to replicate cache to
  # Default: 2
  replication_factor: 2

  # Distribution strategy (global only; hosts and URL patterns cannot override it)
  # Options: "hash_modulo", "random", "primary_only"
  # Default: "hash_modulo"
  distribution_strategy: "hash_modulo"

  # Push rendered cache to replicas immediately
  # Default: true
  push_on_render: true

  # Let a distribution target store pulled cache to restore a missing replica
  # Default: true
  replicate_on_pull: true

# HTTP header rules for requests to the origin and responses to the client.
# Every field below is available at global, host and url_rules[] level.
headers:
  # Client request headers forwarded to the origin (same-origin requests only).
  # Replaces the inherited list; mutually exclusive with safe_request_add.
  # Default: empty - forwarding is opt-in.
  # Always blocked: Host, Content-Length, Transfer-Encoding, Connection, Upgrade,
  #                 Keep-Alive, Proxy-*, TE, Trailer, Accept-Encoding, Range
  safe_request:
    - "Authorization"

  # Adds to the inherited request header list; mutually exclusive with safe_request,
  # so only one of the two may be uncommented at a level.
  # safe_request_add:
  #   - "X-Tenant-ID"

  # Response headers returned to the client. Replaces the inherited list;
  # mutually exclusive with safe_response_add.
  # Default: ["Content-Type", "Cache-Control", "Expires", "Last-Modified", "ETag", "Location", "X-Robots-Tag", "Link"]
  safe_response:
    - "Content-Type"
    - "Cache-Control"
    - "Expires"
    - "Last-Modified"
    - "ETag"
    - "Location"
    - "X-Robots-Tag"
    - "Link"

  # Adds to the inherited response header list; mutually exclusive with safe_response,
  # so only one of the two may be uncommented at a level.
  # safe_response_add:
  #   - "X-Custom-Response"

  # Headers set on requests to the origin with explicit values. See "Explicit request
  # headers" below. A global entry is sent to every host's origin, so configuration
  # validation warns about each one; prefer the host or url rule that needs it.
  # request_headers_set:
  #   X-Render-Origin: "edgecomet"

hosts:
  # Glob pattern to load host configurations
  # Required
  include: "hosts.d/*.yaml"
```

## Host configuration example

Example host file (hosts.d/example.com.yaml):

```yaml
hosts:
  - # Unique host identifier
    # Required
    id: 1

    # Domain name
    # Required
    domain: "example.com"

    # API key for client authentication (X-Render-Key header)
    # Required
    render_key: "your-api-key-here"

    # Enable/disable this host
    # Required
    enabled: true

    # Override unmatched User-Agent behavior
    # Options: "bypass" (default), "block", or dimension name
    unmatched_dimension: "bypass"

    # Override dimensions (replaces global map)
    # Omit to inherit global dimensions
    dimensions:
      desktop:
        id: 1
        action: "render"
        width: 1920
        height: 1080
        render_ua: "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"
        match_ua:
          - "*Googlebot*"
          - "*Bingbot*"

      # Block dimension example
      # scrapers:
      #   id: 3
      #   action: "block"
      #   match_ua:
      #     - "*SemrushBot*"

    render:
      # Chrome render timeout
      # Required
      timeout: 45s

      cache:
        # Override global cache TTL
        ttl: 2h

        # Override status codes to cache
        status_codes: [200, 301, 404]

        expired:
          strategy: "serve_stale"
          stale_ttl: 48h

      events:
        # Override page ready event
        wait_for: "networkIdle"
        additional_wait: 500ms

      # Override blocked resources (replaces global array)
      blocked_resource_types:
        - Image
        - Media

      # Override blocked patterns (replaces global array)
      blocked_patterns:
        - "*.facebook.com"
        - "*.twitter.com"

      # Override script stripping
      strip_scripts: true

      # Override scroll-before-capture
      scroll:
        enabled: true

    bypass:
      timeout: 15s
      user_agent: "EdgeComet/1.0 (example.com)"

      cache:
        enabled: true
        ttl: 1h
        status_codes: [200, 301]

    tracking_params:
      strip: true
      params_add:
        - "campaign_id"

    bothit_recache:
      enabled: true
      interval: 12h
      match_ua:
        - "*Googlebot*"

    # Override the global recache.max_concurrent for this host.
    # Useful for high-traffic origins that can absorb more parallel recache
    # requests, or for fragile origins that need a tighter cap.
    recache:
      max_concurrent: 50

    # Header rules for this host. Each field merges with the global block on its own:
    # safe_response replaces the global list, safe_response_add extends it.
    headers:
      safe_response:
        - "Content-Type"
        - "Cache-Control"
        - "X-Custom-Header"
      safe_request_add:
        - "X-Tenant-ID"
      # Sent on every request this host makes to the origin
      request_headers_set:
        X-Api-Key: "abc123"
        X-Tenant-ID: "acme"

    # URL pattern rules
    # See url-patterns.md for pattern syntax
    url_rules:
      # Render blog pages with custom TTL
      - match: "/blog/*"
        action: "render"
        render:
          cache:
            ttl: 4h

      # Bypass API endpoints
      - match: "~/api/v[0-9]+/.*"
        action: "bypass"
        bypass:
          timeout: 10s
          cache:
            enabled: true
            ttl: 5m

      # Block admin pages
      - match: "/admin/*"
        action: "block"

      # Return 404 for removed pages
      - match: "/old-section/*"
        action: "status_404"

      # Redirect with custom status
      - match: "/legacy"
        action: "status"
        status:
          code: 301
          headers:
            Location: "https://example.com/new-page"

      # Render search pages only when query param exists
      - match: "/search"
        match_query:
          q: "*"
        action: "render"

      # Bypass static assets
      - match: "~*\\.(css|js|woff2?)$"
        action: "bypass"
```

## Explicit request headers

`headers.safe_request` and `safe_request_add` are an allow-list applied to the incoming bot
request: they can forward a header the bot already sent, and nothing else. `request_headers_set`
sends a header with a value taken from configuration, whether or not the bot sent anything.

```yaml
headers:
  request_headers_set:
    X-Api-Key: "abc123"
    X-Tenant-ID: "acme"
```

Available at global, host and `url_rules[]` level. **Levels merge per key**, so a rule overrides
only the keys it names:

```yaml
# host level
headers:
  request_headers_set:
    X-Api-Key: "abc123"
    X-Tenant-ID: "acme"

url_rules:
  # Effective for a matching URL: X-Api-Key=def456, X-Tenant-ID=acme
  - match: "/api/*"
    action: "render"
    headers:
      request_headers_set:
        X-Api-Key: "def456"
```

Because a map merges unambiguously, there is no `request_headers_set_add` counterpart to
`safe_request_add`.

**Where they are sent.** Every request EdgeComet makes to the origin carries them: a live render,
a live bypass fetch, a precached render or bypass fetch, and a `/debug/har/render` debug render.
On the render path they reach the document and same-origin subresources, subdomains included, and
never a third-party request - the same scope the render key uses. Precache is the case a
`safe_request_add` workaround cannot reach at all: it has no incoming request to forward from.

**Precedence on the wire**, later winning:

1. the dimension's (or bypass configuration's) User-Agent
2. forwarded client headers (`safe_request` / `safe_request_add`)
3. `request_headers_set`
4. `X-Edge-Render` and `X-Render-Key`, which the engine always sets last

A set header replaces a forwarded header of the same name in any spelling, so the origin receives
one value, not two.

**Rejected at configuration load:**

| Rejected | Why |
|---|---|
| `User-Agent` | Owned by the dimension. The bypass path ignores it and the render path would honour it, so one config line would mean two things. |
| `X-Render-Key`, `X-Edge-Render` | The origin's proof that a request came from EdgeComet; engine-managed. |
| `Host`, `Content-Length`, `Transfer-Encoding`, `Connection`, `Upgrade`, `Keep-Alive`, `TE`, `Trailer`, `Proxy-*` | Hop-by-hop or transport-owned, the same deny-list `safe_request` uses. |
| `Accept-Encoding`, `Range` | They change the representation of the body the origin returns. A bypass fetch stores that body verbatim, so a compressed or partial response would be cached and served as unreadable HTML. |
| An empty value | Reserved as the future spelling of "remove this header". |
| A value with a control character, or over 2000 bytes | A CR or LF in a value would let it inject headers into the origin request. |
| More than 20 entries at one level | |
| Two keys differing only in case | HTTP header names are case-insensitive; there is no sane merge of a value with itself. |

**Limitations.**

- A deeper level can override an inherited value but cannot remove it. Set the header where it is
  needed rather than globally.
- A value set at global level is sent to **every** host's origin, and the realistic value is one
  customer's credential. The field stays allowed there for single-tenant deployments, and
  configuration validation warns about each globally set header.
- Values are plaintext in the host configuration file, like `render_key`, and cross the internal
  network to the render service in the render request, like `render_key`.
- The applied header names (never the values) are logged at Debug level. Nothing about the feature
  appears in a response to the bot, so the other way to confirm it is the origin's own log.

## TLS/HTTPS configuration

Edge Gateway can serve HTTPS alongside HTTP when TLS is enabled. Both servers run simultaneously, sharing the same request handler and configuration.

### Configuration options

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `enabled` | boolean | No | `false` | Enable HTTPS server |
| `listen` | string | Yes (if enabled) | - | HTTPS listen address (e.g., `:10073`) |
| `cert_file` | string | Yes (if enabled) | - | Path to PEM-formatted certificate |
| `key_file` | string | Yes (if enabled) | - | Path to PEM-formatted private key |

### Path resolution

Certificate and key file paths can be absolute or relative:

- **Absolute paths**: Used as-is (e.g., `/etc/ssl/certs/server.pem`)
- **Relative paths**: Resolved from the config file's directory

::: code-group
```yaml [Absolute paths]
server:
  tls:
    enabled: true
    listen: ":10073"
    cert_file: "/etc/ssl/certs/server.crt"
    key_file: "/etc/ssl/private/server.key"
```

```yaml [Relative paths]
# If config is at /opt/edgecomet/configs/edge-gateway.yaml
# cert resolves to /opt/edgecomet/configs/certs/server.crt
server:
  tls:
    enabled: true
    listen: ":10073"
    cert_file: "certs/server.crt"
    key_file: "certs/server.key"
```
:::

### Security notes

- **TLS 1.3 minimum**: Only TLS 1.3 connections are accepted. Clients using TLS 1.2 or earlier will fail to connect.
- **No HTTP/2**: FastHTTP does not support HTTP/2, so HTTPS connections use HTTP/1.1.
- **Certificate changes require restart**: Edge Gateway loads certificates at startup. To use new certificates, restart the service.

### Port conflict detection

The TLS listen port must not conflict with:

- HTTP server port (`server.listen`)
- Metrics server port (`metrics.listen`)
- Internal server port (`internal.listen`)

Configuration validation fails if any ports conflict.

### Error messages

| Error | Cause |
|-------|-------|
| `TLS enabled but tls.listen not specified` | Missing listen address |
| `TLS enabled but tls.cert_file not specified` | Missing certificate path |
| `TLS enabled but tls.key_file not specified` | Missing key path |
| `TLS listen address invalid: {address}` | Invalid address format or port |
| `TLS cert_file not found: {path}` | Certificate file doesn't exist |
| `TLS key_file not found: {path}` | Key file doesn't exist |
| `TLS cert_file not readable: {path}` | Certificate file permission denied |
| `TLS key_file not readable: {path}` | Key file permission denied |
| `TLS listen port conflicts with server.listen` | Same port as HTTP server |
| `TLS listen port conflicts with metrics.port` | Same port as metrics server |
| `TLS listen port conflicts with internal_server.listen` | Same port as internal server |
