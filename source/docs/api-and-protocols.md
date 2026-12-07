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
