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

With `DEMO_SLOW_CONSUMER` set, it also returns
`"slow_consumer": {"delay": "2s", "received": N}`. That subscriber shares the
`file.added` topic with the counter and log consumers. After a burst of
uploads, `counter_consumer_total` keeps rising with every upload, `received`
rises by one per delay, and the bus `dropped` counter shows the events that
were dropped for the slow subscriber alone. Uploads still return 201 at once.

## Week 7: verified file storage

### Routes (plaintext loopback until Week 9)

| Method and path | Request | Success | Errors |
|---|---|---|---|
| `GET /v1/files` | none | 200, JSON list `{name,size,sha256,modified_unix}` sorted by name (the same data as gRPC `ListFiles`) | none |
| `PUT /v1/files/{name}` | body = content; `Content-Length` = expected size; `X-Content-SHA256` = expected digest (64 hex) | 201 `{"file":{...},"event":{id,kind,delivered,dropped}}` | 400 `invalid_name` / `invalid_size_or_digest` / `missing_X-Content-SHA256`, 411 no length, 413 `too_large`, 422 `integrity_mismatch`, 408 `cancelled` |
| `GET /v1/files/{name}` | none | 200, exact bytes; headers `Content-Length`, `X-Content-SHA256` | 400 `invalid_name`, 404 `not_found`, 422 if the on-disk bytes no longer match |
| `DELETE /v1/files/{name}` | none (a `writer` token in secure mode) | 204, no body. With Week 10 sync on, a versioned tombstone that replicates (below) | 400 `invalid_name`, 404 `not_found` (absent or already deleted), 405 if the store cannot delete |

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
| GET, HEAD | `reader` (or `writer`) | 401 + `WWW-Authenticate: Bearer realm="cw2-api"` for a missing, malformed, expired, not-yet-valid, wrong-issuer, wrong-audience, wrong-signature or wrong-algorithm token (ES256 in `compose.secure.yaml`; HS256 only in the teaching mode) |
| PUT, POST, DELETE, any other | `writer` | 403 `{"error":"forbidden"}` for a valid reader token |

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


## Week 10: membership, versioned catalogue and synchronisation

Active only with `SECURITY_MODE=required` and a peer listener. All peer
traffic below runs on the mTLS listener (9444). The sender is identified by
its **verified certificate URI** and must be on `ALLOWED_PEERS`. Diagnostic
routes `/v1/membership` and `/v1/sync` are on the client API (JWT `reader`).

### Peer identities and bounds

| Item | Rule |
|---|---|
| Enrolled identities | `ALLOWED_PEERS` (Compose: `node-a,node-b,node-c`); others get 403 on every peer route |
| Members / stored watermarks | at most 128 (`membership.ErrCapacity`) |
| Announce body | at most 64 KiB, unknown fields rejected, at most 32 candidates |
| Catalogue reply | at most 4 MiB and 4096 records (`syncstate.MaxPlanRecords`) |
| Per-file transfer | `Size` from the winning record (≤ `MAX_FILE_BYTES`), deadline 4 × `NODE_TIMEOUT` including the wait for the per-name lock |

### Membership (`POST /v1/peer/announce`)

```json
{"announcement": {"id": "node-a", "address": "https://node-a:9444", "incarnation": 3, "sequence": 41},
 "candidates": ["https://node-c:9444"]}
```

| Condition | Result |
|---|---|
| `announcement.id` ≠ certificate identity | 403 `identity_mismatch` |
| identity not enrolled | 403 |
| malformed, `http://` address, zero incarnation/sequence, too many candidates, oversize | 400, table unchanged |
| (incarnation, sequence) not newer than the stored watermark | 409 `stale_announcement`; `LastSeen` NOT refreshed |
| accepted | 200 with the receiver's own announcement, which the caller accepts under the receiver's verified identity |

State transitions for one identity:

```
unknown --accept--> live --(no accepted announcement for PEER_TTL, local clock)--> expired
expired --newer (inc, seq)--> live          expired --old (inc, seq)--> stays expired (409)
```

* Watermarks are kept after expiry and persisted on every acceptance
  (`DATA_DIR/state/watermarks.json`), so they also survive a restart.
* A node durably increments its own incarnation (`state/identity.json`) at
  startup, before it can announce. The sequence restarts at 1 within the new
  incarnation.
* Candidates are third-party addresses. They are kept (at most 32) and
  contacted **directly**. They become members only after their own mTLS
  exchange.
* Seeds are bootstrap hints. The Compose ring (a→b, b→c, c→a) reaches full
  membership through candidates, and keeps working when a seed stops.
* With a 1 s heartbeat and a 4 s TTL, a stopped peer expires 4-5 s after its
  last accepted announcement (TTL plus up to one gossip tick of scheduling).
  This is a detection delay, not a real-time guarantee.

### Versioned catalogue (`GET /v1/peer/catalog`)

The reply is a JSON array of `{"name", "size", "sha256", "version", "writer_id"}`,
plus `"deleted": true` for a tombstone (`syncstate.Versioned`), persisted in
`DATA_DIR/state/catalog.json`.

* A local write gets `NextVersion(max(observed, current))`: one above every
  version seen for that name, with a uint64 overflow check. `writer_id` is
  this node.
* Order: higher `version` wins; at equal versions the lexicographically larger
  `writer_id` wins. Wall-clock time is never used.
* The same (version, writer_id) with a different size or digest is
  **equivocation**. That name is quarantined (reported in `/v1/sync`, never
  transferred), and the other names continue.
* **Conflict copies.** Two different writes with the SAME version were made
  without seeing each other. The winner takes the name; the loser's bytes are
  not discarded but committed locally as `<name>.conflict-<loser writer_id>`
  (a normal versioned file, so it replicates like any other). A strictly
  higher version is a later write that saw the earlier one: no copy. A copy
  with the same digest is not made twice, and a copy name that would break
  the file-name rule (at most 128 characters) is logged instead of kept.
* **Deletion is a tombstone.** `DELETE /v1/files/{name}` (writer) records
  version `max+1` with `deleted: true`, size 0 and the SHA-256 of empty input,
  then removes the bytes: 204, or 404 if the name is absent or already
  deleted. Because the tombstone is a higher version, a peer that still has
  the old file cannot bring it back; a later PUT gets a version above the
  tombstone and restores the name. A crash between the tombstone and the
  removal is finished by `repair` at startup. Tombstones are kept (no
  garbage collection), so a catalogue only grows by deleted names.

### Reconciliation (anti-entropy)

The reconciler runs every `SYNC_INTERVAL`, and immediately after an accepted
peer notification. One round:

1. Snapshot the live members; at most `SYNC_WORKERS` peers at a time.
   Peers that keep failing are backed off (doubling, capped at 30 s).
2. Fetch the member's catalogue: mTLS client **pinned to that member's
   certificate identity**, finite deadline, bounded body.
3. Run `syncstate.Plan` against a stable local snapshot.
4. For each winner:
   * take the per-name lock (`versionBook.lock`, cancellable);
   * **re-read the current version** and drop the proposal if it no longer
     wins;
   * call `transfer.Fetch` (https only, exact member host, no redirects,
     digest and size checked in `Store.Put`);
   * install the version only after the bytes are committed;
   * release the lock and publish `file.synced` locally.
5. A failed, stale or cancelled proposal leaves both the content and the
   version unchanged.

Every local write (API PUT, import) takes the same per-name lock through
`Store.Put` and its version update (`versionedStore`). No global lock is held
across network I/O.

Trade-off: same-name requests wait for one another, and the deadline bounds
that wait. A slow peer can therefore delay a local write to the same name by
up to 4 × `NODE_TIMEOUT`, but never forever and never other names.

### Startup repair

Before networking starts, the version book is aligned with the recovered
store:
* files without a version are adopted as local writes;
* a digest mismatch (a crash between `Put` and the catalogue write) becomes
  a new local version of the bytes actually on disk;
* entries without content are dropped.

A missing `identity.json` in an existing `state/` directory, a corrupt state
file, or another node's state stops startup (fail closed).
