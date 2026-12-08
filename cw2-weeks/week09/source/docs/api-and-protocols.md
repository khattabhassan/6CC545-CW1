# API and protocol contracts (CW2)

The CW1 REST contract for Week 2 is kept in `docs/cw1/week02-api-and-protocols.md`.
This file covers the CW2 additions, one section per week.

## Week 6: local events

### Event contract (`internal/events.Event`)

| Field | Type | Meaning | Bound |
|---|---|---|---|
| `ID` | string | Unique within the origin node's history: `<origin>-<n>`, where n is a per-process counter. | 1-96 bytes |
| `Kind` | string | The **subscription topic**, e.g. `file.added`. | 1-64 of `a-z 0-9 . _ -` |
| `Origin` | string | Node ID that created the event. Kept unchanged when forwarded. | 1-32 bytes |
| `Name` | string | The affected file name only. | 1-128 bytes |

The event is a small **notification**. It never carries file content, the
catalogue, tokens or keys. It has no timestamp. When a consumer logs it, the log
line's time is the **receive** time on that node, not the time the fact occurred.

Topics used by the node:

| Topic | Published by | Consumers |
|---|---|---|
| `file.added` | the local node after accepting a file (Week 6: metadata registration `POST /v1/files`; from Week 7: successful `Store.Put` commit only) | counter, structured logger, peer forwarders |
| `peer.file.added` | the TCP inbound handler, for a notification received from a peer | structured logger only |

### Delivery policy

* **Fan-out:** each subscriber has its own bounded queue (capacity 64 in the node)
  and receives its own copy of each event. This is not a worker pool, where
  subscribers would share one channel and split the work.
* **Drop-newest on a full queue:** `Publish` never waits. If a subscriber's queue
  is full, the event being published is dropped *for that subscriber only*.
  `Publish` returns `Delivery{Delivered, Dropped}` and the bus keeps cumulative
  counters (`GET /v1/events`). A drop is not an error; it is reported.
* **At-most-once, in-memory:** events are lost on restart and on overflow. Nothing
  here is durable or exactly-once. Week 10 periodic reconciliation compares
  metadata and repairs missed notifications.
* **Cancellation:** `Subscription.Cancel` is idempotent and closes the queue at
  once. Events already buffered can still be drained; then the receive reports
  `ok == false`. `Close` is idempotent. `Publish` and `Subscribe` after `Close`
  return `ErrClosed`.
* **Invalid events** (missing field, bad topic, oversize) are rejected before
  any delivery (`ErrInvalidEvent`).

### Synchronisation argument (Go memory model)

Every channel send in `Publish` and every `close` (in `Cancel` and in `Close`)
runs while holding `Bus.mu`. A close also deletes the subscriber from the map
in the same critical section. In the Go memory model, an `Unlock` of a mutex
*happens before* the next `Lock` that returns. Any `Publish` that locks after
a close therefore sees the subscriber already removed, so it cannot send on the
closed channel. A close that locks after a `Publish` runs after that send has
completed. The sends are non-blocking (`select` with `default`), so holding the
lock never waits on a consumer. The counters are protected by the same mutex.
The `Forward` outcome counters are updated outside the mutex, so they are
`sync/atomic` values. Nothing relies on goroutine scheduling order.

### Ownership in the node

`app.Wire` calls `newEventHub` exactly once at startup, before any HTTP
handler is registered. The same `*events.Bus` is captured by the
`/v1/files` registration handler, the TCP inbound handler and the
`/v1/events` diagnostics. The hub owns the bus, the consumer goroutines and the
forwarder goroutines. Its `Stop`, called from the node's shutdown function after
the TCP/UDP/gRPC listeners are closed, closes the bus, cancels the forwarders
and waits on one `WaitGroup`.

### Peer notification path (Weeks 6-8: closed loopback lab only)

```
POST /v1/files (A) -> Catalog.Add -> hub.Publish(file.added)
   -> [counter consumer] [logger consumer] [Forward worker per peer]
        Forward worker: ipc.SendTCP(peerTCP, Message{Text:"cw2-event {json}"})  2 s deadline, 3 attempts
           -> B: ipc.ServeTCP -> hub.HandleInbound -> drop if own origin or seen (window 256)
                 -> publish peer.file.added -> B logger (never forwarded again)
```

The forwarder makes 3 attempts per event with a 2 s deadline each, backing off
100 ms and then 200 ms. On the last failure the event is **dropped and counted**
(`forward_dropped`) and the worker moves on. The worst case per event is about
6.3 s. Event ID and Origin are preserved end to end. The CW1 transport is
plaintext; it is replaced by the mTLS peer channel in Week 9.

### Repairing missed notifications

A notification is only a prompt to compare metadata. Week 10 adds periodic
reconciliation (anti-entropy): each node regularly fetches peers' metadata and
plans downloads. A lost notification is therefore repaired at the next
reconciliation round, as long as the two nodes can eventually talk. This
recovers from loss because the authoritative state is the metadata itself,
which is fetched again, not the stream of events. It does not establish global
consensus: nodes can disagree until the next round, a node that never
reconnects is never repaired, and there is no agreement protocol on one
order of operations, only a deterministic tie-break between versions.

### `/v1/events` (diagnostics, GET)

Returns the bus counters (`published`, `delivered`, `dropped`, `subscribers`),
the counter consumer's total, the forwarder's `forward_sent` and
`forward_dropped`, inbound `accepted` and `duplicates_ignored`, and the last 32
structured log lines. It contains metadata only.

## Week 7: verified file storage

### Routes (plaintext loopback until Week 9)

| Method and path | Request | Success | Errors |
|---|---|---|---|
| `GET /v1/files` | none | 200, JSON list `{name,size,sha256,modified_unix}` sorted by name (the same data as gRPC `ListFiles`) | none |
| `PUT /v1/files/{name}` | body = content; `Content-Length` = expected size; `X-Content-SHA256` = expected digest (64 hex) | 201 `{"file":{...},"event":{id,kind,delivered,dropped}}` | 400 `invalid_name` / `invalid_size_or_digest` / `missing_X-Content-SHA256`, 411 no length, 413 `too_large`, 422 `integrity_mismatch`, 408 `cancelled` |
| `GET /v1/files/{name}` | none | 200, exact bytes; headers `Content-Length`, `X-Content-SHA256` | 400 `invalid_name`, 404 `not_found`, 422 if the on-disk bytes no longer match |

Name rule (`storage.ValidateName`, applied by Put, Open and Recover): 1-128
ASCII characters from `A-Z a-z 0-9 . _ -`, starting with a letter or digit; no
`..`, no trailing dot, no Windows device names (`CON`, `NUL`, `COM1`, ...). The
file name is **not** part of the hash. The hash authenticates content only. Who
may bind a name to content is decided by authorisation (Week 9 writer role) and,
between nodes, by the authenticated version record (Week 10).

### Storage invariant (Task 7.1)

1. A successful `Open` returns the bytes and metadata of exactly one committed version.
2. Incomplete or unverified writes are never visible under a final name and never listed.
3. A failed `Put` (bad claim, short, extra or corrupt body, reader error,
   cancellation) leaves the previous committed version unchanged and no
   temporary file behind.
4. Each storage root is owned by exactly one node process.

**Store owns:** the root directory, the metadata map, the RWMutex and the
cleanup of `.tmp-*` files. **Caller owns:** the request context, the source
reader (Put never closes it; `net/http` closes the request body) and the
`io.ReadCloser` returned by `Open`, which the caller must close.

**Lock scope:** streaming, hashing and fsync of the temp file run without the
lock, so a slow upload never blocks readers. Only rename plus map update takes
the write lock. `Open` takes the read lock while it copies the committed bytes
(at most `max-file-bytes`) into memory. The returned reader therefore does not
depend on later writes, and no file handle stays open (which would block
rename on Windows). Cost: one memory copy per read, and writers wait for any
in-progress read copy. That is acceptable for small teaching files.

**Temp files:** `os.CreateTemp(root, ".tmp-*")` in the same directory as the
final name, so rename never crosses filesystems. Every error path closes and
removes the temp file (deferred until `committed=true`). `Recover` removes
leftovers after a crash.

**Event timing:** `file.added` is published by the HTTP adapter only after
`Put` returned success. If the notification is dropped, the response reports
`dropped`, but the committed file stays. Reconciliation (Week 10) repairs the
missed notification.

**Cancellation boundary:** `Put` checks `ctx` between 32 KiB reads, but a
generic `io.Reader` can block inside `Read` without seeing `ctx`. The HTTP
server's request body is cancellation-aware, and network adapters must set
read deadlines. Checking `ctx.Err()` alone cannot interrupt a blocked read.

### Restart behaviour (implemented in Week 8, `Store.Recover`)

The files in the root are the only content state. No separate content index
exists that could disagree with them after a crash. At startup, before
readiness, `Recover`:

* removes `.tmp-*` leftovers;
* re-hashes every regular file with a valid name;
* skips symlinks (never followed), directories, unsafe names and oversize files.

A crash between temp write and rename loses only the uncommitted upload; the
old version is intact. Durability: the temp file is fsynced before rename and
the directory is fsynced after it (best effort; Windows cannot fsync a
directory). Rename is not proof of power-loss durability on every filesystem.
Atomic visibility is designed for Linux (the Docker deployment), where rename
within one directory is atomic. On Windows Go uses `MoveFileEx` with replace,
and the concurrent tests also pass there.


## Week 9: secure transport and authorisation

Trust matrix, threats and residual risks: [threat-model.md](threat-model.md).

### Client HTTPS API (`HTTP_ADDR`, 8443 in Compose)

TLS 1.2+ with the node certificate. No client certificate is requested. Every
route except `GET /healthz` requires `Authorization: Bearer <JWT>`:

| Method | Required role | Failure |
|---|---|---|
| GET, HEAD | `reader` (or `writer`) | 401 + `WWW-Authenticate: Bearer realm="cw2-api"` for a missing, malformed, expired, not-yet-valid, wrong-issuer, wrong-audience, wrong-signature or non-HS256 token |
| PUT, POST, any other | `writer` | 403 `{"error":"forbidden"}` for a valid reader token |

Unknown paths go through the same policy, so they return 401 before 404. A
token is never logged. Rejections log `auth reject method= path= status=
reason=` with a category such as `expired` or `wrong audience`.

`GET /v1/remote-files?peer_id=X` additionally maps peer identity failures to
`502 {"error":"peer_identity_rejected"}`.

### gRPC (`GRPC_ADDR`, 9443)

`grpc.Creds` with `RequireAndVerifyClientCert` against the lab CA. The
interceptor `rpcfiles.RequirePeerIdentity` returns `Unauthenticated` when there
is no URI identity. `ListFiles` returns `PermissionDenied` unless
`requester_id` equals that identity. The client (`rpcfiles.FetchSecure`):
* presents its own certificate;
* verifies the server chain and DNS name;
* then requires that the server's URI identity and the reply's `node_id`
  equal the expected peer ID.

### Peer HTTPS (`PEER_HTTP_ADDR`, 9444; private bridge only)

Mutual TLS is required: a handshake without a lab-CA client certificate fails.
A trusted certificate without a node URI gets 401.

| Route | Method | Contract |
|---|---|---|
| `/v1/peer/events` | POST | JSON `ipc.Message` (≤ 16 KiB, unknown fields rejected) carrying a `file.added` event. `node_id` and the event `origin` must equal the certificate identity (else 403). 202 on acceptance; deduplicated as in Week 6. |
| `/v1/peer/files/{name}` | GET | Verified content from the node's store, with `Content-Length` and `X-Content-SHA256`. Read-only (405 otherwise). Used by Week 10 transfer. |

The Week 6 TCP notification path is replaced by `POST /v1/peer/events` in
secure mode. The CW1 TCP/UDP listeners cannot be enabled there.
