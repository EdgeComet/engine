---
title: Caching
description: How Edge Gateway stores and manages rendered content
---

# Caching

## Overview

Edge Gateway caches rendered HTML and bypass responses to reduce Chrome load and serve bots faster.
Two cache types exist: `render cache` for Chrome-rendered pages, and `bypass cache` for direct origin responses. Both use Redis for metadata and filesystem for content.
On each request, EG checks Redis for cache metadata. On hit, it serves content from disk. On miss, it renders or bypasses, then stores the result.

Cache settings can be configured at global, host, and URL pattern levels.

## Cache storage

### Redis metadata

Redis stores cache metadata for quick lookups without filesystem access. Each cache entry contains the URL and its hash, creation and expiration timestamps, dimension ID, and replication status across EG instances. Edge Gateway checks Redis first on every request to determine cache hits, verify expiration, and locate replicas in sharded deployments. The key format is `cache:{host_id}:{dimension_id}:{url_hash}`. The built-in bypass dimension uses ID `0`, so bypass cache entries use the key `cache:{host_id}:0:{url_hash}`.

### Filesystem content

Edge Gateway serves cached content directly from disk, enabling high request throughput with minimal system load.

You configure the base storage path in your edge-gateway.yaml:

```yaml
storage:
  base_path: "cache/"
```

The file path format includes the **expiration** date:

```
{host}/{Y}/{M}/{D}/{H}/{m}/{hash}_{dim}.html
```

This date-based structure allows you to delete expired cache directories with `rm -rf` instead of removing thousands of individual files.

The path uses the expiration date only, not the stale period. The cleanup worker handles stale TTL separately.

A compressed file gets its format's extension appended, for example `{hash}_{dim}.html.gz`.

### Compression

Edge Gateway compresses each cache file when it writes it. `storage.compression` selects the format of new files:

```yaml
storage:
  base_path: "cache/"
  compression: snappy
```

| Value | Extension | Trade-off |
|-------|-----------|-----------|
| `snappy` | `.snappy` | The default. Fast to encode and decode. |
| `lz4` | `.lz4` | Decodes faster than snappy; files are slightly larger. |
| `gzip` | `.gz` | Level 6. On large HTML pages (545 KB on average) the files were about a quarter smaller than snappy's, and encoding took 3.4 ms against snappy's 1.3 ms. The encode runs once per write, before the render or bypass response goes out. |
| `none` | none | Stores the page as it is. |

Content under 1024 bytes is stored uncompressed whatever the setting.

The extension, not the setting, tells Edge Gateway how to read a file. A new setting applies to new files only: existing entries keep their format and keep serving until they expire, so one cache can hold several formats at once. Hits serve decoded HTML unless `serve_encoded` is on (see below), and the `size` in an entry's metadata is the decoded size. The internal pull endpoint sends the stored file as it is, and the receiving Edge Gateway decodes it by its extension.

#### Upgrading

Versions without gzip support read a `.gz` file as uncompressed HTML and would serve the raw gzip bytes to bots. Before any configuration selects `gzip`, run a version with gzip support on every Edge Gateway of the cluster and on every other service that reads cache files or calls the internal pull endpoint. After that, do not roll a gateway back below that version until the last `.gz` entry has expired: the longest cache TTL plus stale TTL across your hosts, counted from the last gzip write.

Once every reader runs a version with gzip support, `gzip` is the recommended format: smaller files on disk for about 2 ms more per write on a large page.

#### Serving gzip entries as stored

`storage.serve_encoded` sends a `.gz` entry to bots without decoding it:

```yaml
storage:
  compression: gzip
  serve_encoded: true
```

When it is on, a hit on a `.gz` entry goes out as follows:

- A request whose `Accept-Encoding` accepts gzip (`gzip` or `*` with a q-value above 0) receives the stored file unchanged, with `Content-Encoding: gzip` and `Content-Length` set to the stored size.
- Any other request (no header, `identity`, `gzip;q=0`) receives the decoded HTML.
- Both responses carry `Vary: Accept-Encoding`. Edge Gateway appends it to a `Vary` value from the cached headers instead of replacing it.
- A gzip response turns a strong `ETag` weak (`W/` prefix). The decoded response keeps it as it is.
- `HEAD` returns the headers and `Content-Length` of the variant a `GET` would receive.

The same rules apply to a render or bypass response that the request itself writes to the cache as a `.gz` file: it goes out as the gzip bytes just written, without a second encode. A response that is not written as `.gz` (an uncacheable status, a TTL of 0, a redirect, a body under 1024 bytes, another format, or a failed write) is sent as it came from the origin or the renderer.

Entries in another format, and entries under 1024 bytes, have one representation: they are sent decoded and without `Vary`. The `size` in the metadata and `page_size` in events stay the decoded size whatever goes on the wire.

Before sending gzip, Edge Gateway checks that the file's length equals the entry's `disk_size`. A file of another length is treated as a miss and counted in `cache_decompression_errors_total{algorithm="gzip"}`; its metadata is deleted unless a newer write has replaced it since the read, so the next request renders or fetches the page again. `eg_cache_served_encoding_total{path, stored, sent}` counts every body served from the cache (`path="hit"`) and every fresh render or bypass body (`path="fresh"`, `stored="none"` when nothing was written compressed) by stored format and sent encoding.

The default is `false`: every response is decoded HTML without `Vary`. Turn it on after checking the CDN or proxy in front of Edge Gateway with `Accept-Encoding: gzip` and with `identity`. Two relay faults stay invisible while it is off and break pages once it is on:

- the relay forwards the bot's `Accept-Encoding` but drops `Content-Encoding`, so the bot receives gzip bytes labelled as HTML;
- the relay's HTTP client decodes the body itself and then copies `Content-Encoding` and `Content-Length` onto the decoded bytes.

To turn it off, set `serve_encoded: false` and restart. Nothing in the cache changes.

Every loader of `edge-gateway.yaml`, the cache daemon included, rejects unknown keys. Run a version that knows `serve_encoded` everywhere before adding the key, and remove it before rolling a service back below that version.

### Storage cleanup

The cleanup worker periodically removes expired directories:

```yaml
storage:
  base_path: "cache/"
  cleanup:
    enabled: true
    interval: 1h
    safety_margin: 2h
```

| Parameter | Description |
|-----------|-------------|
| `enabled` | Enable or disable the cleanup worker. |
| `interval` | How often the worker runs. |
| `safety_margin` | Extra time beyond stale TTL before deletion. |

The worker checks directories against cache expiration and stale TTL before removing them.

## Emergency cache deletion

If your disk becomes full or corrupted, you can safely delete the filesystem cache. Edge Gateway attempts to pull cache files from other replicas. If no replicas exist, it sends requests for new renders.

The same applies to Redis. If you encounter OOM errors or other problems, you can clear the Redis database. Edge Gateway switches to bypass mode for a few seconds. Once all service heartbeats renew, it resumes normal rendering and caching.

## Cache configuration

### TTL and status codes

Configure cache duration and which HTTP status codes to cache:

```yaml
render:
  cache:
    ttl: 1h                           # Duration: 30m, 1h, 24h, 7d
    status_codes: [200, 301, 302]     # Default: [200, 301, 302, 307, 308, 404]
```

You can override these settings at host or pattern level.

### Bypass cache

For bypass cache, specify which HTTP status codes to cache:

```yaml
bypass:
  cache:
    enabled: true                     # Default: false
    ttl: 30m                          # Default: 30m
    status_codes: [200]               # Default: [200]
```

Common configurations:

| Use case | Status codes |
|----------|-------------|
| Success only | `[200]` |
| With redirects | `[200, 301, 302]` |
| With not found | `[200, 301, 302, 404]` |

### Binary content types

Responses with a binary download Content-Type are never cached, whatever the configuration says: `application/pdf`, `application/octet-stream`, `application/zip`, and every `image/*`, `video/*` and `audio/*` type. The check applies to both caches, on live requests and on recache:

- **Bypass:** the response is served to the client and not stored. A recache of the URL is skipped.
- **Render:** Chrome renders a PDF to an empty viewer page, not the document. When a render returns one of these types, the edge gateway discards it and serves the origin's file through bypass, which stores nothing. A recache of the URL is skipped.

Other non-HTML types, such as JSON, JavaScript, RSS feeds and XML sitemaps, are cached as configured.

### Cache-only rules

A URL rule with `action: "bypass"` and `bypass.cache.enabled: false` is cache-only. It reads one kind of entry: a fresh render in the request's slot (host, dimension and URL), which it serves. It never reads a bypass entry, fresh or stale, and never serves a stale render. Every other request goes to the origin: the response is served without being stored, no render lock is taken, no render starts, and an unreachable origin returns 502 with no stale fallback. A served render still schedules a [bot hit recache](#bot-hit-recache) when bot hit recache is enabled and its `match_ua` lists the client; set `bothit_recache.enabled: false` on the rule to prevent it. Add `match_ua` to apply cache-only to chosen bots only, see [URL rules](./url-rules.md#cache-only).

## Expiration strategies

### Delete strategy

Removes cache immediately when TTL expires:

```yaml
render:
  cache:
    ttl: 1h
    expired:
      strategy: "delete"
```

Use this strategy when content changes frequently and stale responses are unacceptable.

### Serve stale strategy

Serves expired content while Edge Gateway requests a fresh render:

```yaml
render:
  cache:
    ttl: 1h
    expired:
      strategy: "serve_stale"
      stale_ttl: 24h
```

The `stale_ttl` defines how long expired content remains available. After this period, the cache entry is removed.

Use this strategy for high-availability scenarios where serving outdated content is preferable to waiting for a new render.

## Bot hit recache

Bot hit recache keeps your cache fresh by automatically re-rendering pages when bots access them.

When a bot hits cached content, Edge Gateway checks the User-Agent against configured patterns. If matched, EG adds the URL to the autorecache queue in Redis with a scheduled time (current time + interval). The bot receives the cached content immediately. Cache Daemon scans the queue and processes URLs when their scheduled time arrives, sending them for re-rendering.

```yaml
bothit_recache:
  enabled: true
  interval: "24h"
  match_ua:
    - $GooglebotSearchDesktop
    - $GooglebotSearchMobile
    - $BingbotDesktop
    - "*Slurp*"
    - "*DuckDuckBot*"
```

| Parameter | Description |
|-----------|-------------|
| `enabled` | Enable or disable bot hit recache. |
| `interval` | Minimum time between recache triggers per URL. |
| `match_ua` | Bot User-Agent patterns that trigger recache. Supports wildcards, regexp, and [aliases](./dimensions.md#available-aliases). |

This ensures bots find reasonably fresh content without manual cache invalidation.

This feature requires Cache Daemon to be running. Edge Gateway only adds URLs to the queue; Cache Daemon processes the queue and triggers re-renders.

## Cache invalidation

Delete cache metadata to force fresh renders on next request.

The API removes cache metadata from Redis immediately. Edge Gateway renders fresh content on the next bot request. Filesystem cleanup runs separately via EG's cleanup worker.

**Endpoint:** `POST /internal/cache/invalidate`

**Headers:** `X-Internal-Auth`, `Content-Type: application/json`

| Parameter | Type | Required | Description |
|-----------|------|----------|-------------|
| `host_id` | integer | Yes | Host identifier from configuration. |
| `urls` | array | Yes | URLs to invalidate. |
| `dimension_ids` | array | No | Dimension IDs to invalidate. Empty = all dimensions. |

**Example:**

```bash
curl -X POST http://localhost:10090/internal/cache/invalidate \
  -H "X-Internal-Auth: your-key" \
  -H "Content-Type: application/json" \
  -d '{
    "host_id": 1,
    "urls": ["https://example.com/old-page"],
    "dimension_ids": []
  }'
```

## Configuration example

Complete cache configuration with all settings:

```yaml
storage:
  base_path: "cache/"
  compression: snappy
  cleanup:
    enabled: true
    interval: 1h
    safety_margin: 2h

render:
  cache:
    ttl: 1h
    status_codes: [200, 301, 302, 307, 308, 404]
    expired:
      strategy: "serve_stale"
      stale_ttl: 24h

bypass:
  cache:
    enabled: true
    ttl: 30m
    status_codes: [200]

bothit_recache:
  enabled: true
  interval: "24h"
  match_ua:
    - $GooglebotSearchDesktop
    - $GooglebotSearchMobile
    - $BingbotDesktop
```
