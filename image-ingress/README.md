# Shared request image ingress

Canonical source: image-ingress/ in the Sub2API custom repository. Build once; deploy the
identical Linux amd64 binary to the router and Hong Kong host. Ports, origins,
spill directories and optional diagnostics are runtime flags, not source forks.

Pipeline: receive identity/gzip/zstd, decode incrementally, parse JSON by turn,
replace historical typed images with text markers, stream cleaned JSON to the
local API. The last user message's own images are retained. Only the latest
three typed tool images in the current turn are retained across all tool results;
earlier tool images are replaced with text markers. Anthropic tool_result images
inside the last user message share the same three-image allowance.
Responses, Chat Completions and Messages endpoints use this policy for all models.
Opaque reasoning, compaction, text, tool arguments and other fields are untouched.
WebSocket frames, management routes and uploads pass through without cleaning.

A later complete user message proves the preceding turn is historical. Safe
prefixes are forwarded at that boundary; the current turn waits until complete
JSON and compression checksums validate. Bad JSON, truncation and decoder errors
abort the outgoing request rather than producing successful EOF. This is not
byte-by-byte forwarding: a large individual turn may still require temporary
storage until its role and boundary are known.

Pending input and the optional diagnostic prefix share a 20 MiB body-block
budget in both deployed service configurations. Blocks are released/adopted without copying where possible. Overflow
uses immediately unlinked files in the configured spill directory. The limit
is per request and excludes Go runtime, compression decoder and network buffers.
Wire input and decoded JSON have no body-size cap in this filter. The memory
budget still applies, with overflow spilling to disk. Responses stream normally.

Hong Kong configuration enables diagnostics for cleaned bodies strictly above
10,000,000 bytes. Completed JSON is saved under
/var/lib/sub2-image-ingress/requests with mode 0600, max 1,000,000,000 bytes and
seven days retention. Invalid/incomplete streams are not published. Archive
failures do not reject inference. Router recording is disabled by default;
either host can enable the same feature with -archive-dir.

Deployment configuration:

| Host | Binary | Origin | Service |
| --- | --- | --- | --- |
| Router | /mnt/sda3/cpa-image-ingress/cpa-image-ingress | 127.0.0.1:8317 | /etc/init.d/cpa-image-ingress |
| Hong Kong | /opt/sub2-image-ingress/sub2-image-ingress | 127.0.0.1:8080 | sub2-image-ingress.service |

Both listen on loopback port 18319 behind their existing HTTP reverse proxy.
Source snapshots accompany each deployment. Health endpoint
/_image_ingress_health includes the embedded source identity; the router's
/_cpa_image_health is an alias. Health requires a direct loopback request.
Logs include sizes, buffer peaks and outcomes, never headers or body content.

Both deployed services persist one small metadata record per completed cleaning
request under -stats-dir. Daily JSONL files retain seven Asia/Shanghai calendar
days. Records contain the sanitized source IP, SHA256 key fingerprint (first
12 bytes), key mask (last six characters), counts/sizes, status and timing.
Raw API keys are never written. Missing credentials use the group "none".
IP identity trusts X-Real-IP only from a loopback reverse proxy; otherwise it
uses the socket peer. A remote proxy can still merge multiple actual clients.
Passthrough routes and WebSocket messages are outside these statistics.

Direct loopback GET /_image_ingress_stats?days=1 aggregates by IP plus key;
days accepts 1 through 7. Queries are local-only and blocked through the public
reverse proxy. wire_bytes is received encoded body data, before_bytes is decoded
JSON, and after_bytes is cleaned data accepted by the origin transport. Partial
requests keep partial byte counts and valid=false; status 200 alone is not proof
of model success. These are body sizes, not billable network-interface traffic.

filter_ms estimates the decode/scan/storage wall time, subtracting underlying
input read waits and blocking pipe writes from the transform interval. It also
includes scheduler pauses and is not CPU time. read_wait_ms and write_wait_ms
are recorded separately; total_ms includes waiting for the origin response.
Metadata appends do not retain body copies and failures do not reject inference.

Build in WSL, never on the router:

    go test -race -timeout 40s ./...
    go vet ./...
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.buildID=SOURCE_ID" -o request-image-ingress .

Verification uses synthetic requests and mock origins. Tests cover actual HTTP
streaming before upload EOF, SSE, early 401 cancellation, bad compression,
truncated JSON, archive consistency, memory budgets and shared block ownership.
