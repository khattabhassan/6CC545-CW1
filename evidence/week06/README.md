# Week 06 checkpoint evidence: indirect communication

Student number: 100854079
Immutable tag: `week06`
Code commit under test: `dfd774da96c1f5091e013ff7070572a8b741a232` (recorded at the top of every file)
Evidence captured on: 2026-12-07, Windows 11 amd64, go1.27.1, CGO_ENABLED=0, no C compiler
Reproduce: from `source/`, run `sh scripts/evidence/week06.sh`

## Completion statement

**Implemented behaviour.** `internal/events` Subscribe/Publish/Close/Forward.
The node builds one bus in `app.Wire`. `POST /v1/files` (metadata
registration) publishes `file.added`. Two consumers (a counter and a structured
logger) observe it. A Forward worker per `-event-peers` address notifies the
peer over the CW1 TCP transport. The peer logs it on `peer.file.added` and never
re-forwards it.

**Integration with earlier weeks.** It uses the Week 2 `DecodeOne`, the
Week 3 catalogue (new `Add`) and the Week 4 `ipc.SendTCP`/`ServeTCP`. The
shutdown order is listeners first, then the bus.

**Known incomplete behaviour.** The event is a **metadata** event: it does
not prove file content exists (Week 7 moves `file.added` to the storage
commit). The transport is plaintext (loopback lab only, until Week 9). Events
are in memory, at-most-once.

**Main design choice.** Sends and closes happen under one mutex, and the sends
are non-blocking. This rules out "send on closed channel" without ever waiting
on a consumer while holding the lock (argument in
`docs/api-and-protocols.md#synchronisation-argument-go-memory-model`).

**One failure case.** A peer that is down: the forwarder makes 3 attempts with
a 2 s deadline each, then drops and counts the event. The local write and local
consumers are unaffected (`TestEventForwardToStoppedPeerIsBoundedDrop`).

## Evidence inventory

| File | Requirement | Command | Result |
|---|---|---|---|
| `01-tests.txt` | 6.2-6.4, 6.6, 6.7 (CW2-AT1) | `go test ./internal/events -v`; `go test -tags acceptance ./internal/events -v`; `go test -run Event ./internal/app -v` | **Pass**: all supplied contract tests and my own tests, 0 FAIL |
| `02-race-windows.txt` | 6.6 race run | `go test -race -tags acceptance ./internal/events` | **Blocked**: `cgo: C compiler "gcc" not found`. This is a toolchain error, not a race pass and not a race report. The race run is repeated in the Linux Docker `test`/`acceptance` targets from Week 8. |
| `05-race-linux.txt` | 6.6 race run (added after the checkpoint) | `go test -race` at tag `week06` in the Linux Go image (whole module, acceptance tag, concurrency tests x20) | **No data race reported.** `internal/events` passes every run. One `internal/app` test failed with "HTTP shutdown: context deadline exceeded": the test-harness flake found and fixed in Week 8 (implementation log, entry 4). With only that one-line test-helper fix applied to the `week06` export, `go test -race -count=10 ./internal/app` passes. |
| `03-regression.txt` | CW1 regression (RT0) | `go build ./...`, `go vet ./...`, `go test ./...` | **Pass**: every package ok |
| `04-live-two-nodes.txt`, `04-node-*.log` | 6.5, 6.7 live | two `node.exe` processes, `POST /v1/files` on A | **Pass**: A `counter_consumer_total=1`, A logger line, `forward_sent=1`; B `inbound_accepted=1`, B log `source=peer ... id=node-a-1 origin=node-a`, B `forward_sent=0` (no rebroadcast); duplicate gives 409 with no new event |

Two-subscriber fan-out, slow consumer, cancellation and shutdown:

* Two subscribers, one event: `TestTwoSubscribersAndTopics`, `TestFanOutIsNotWorkSharing`.
* Slow consumer: `TestSlowSubscriberDropsNewest` (supplied) and
  `TestSlowSubscriberDoesNotAffectActiveOne` (the full queue drops only for the
  slow one; the active subscriber still gets the event; stats
  published=2 delivered=3 dropped=1).
* Cancellation and closure: `TestCancelBeforePublication`,
  `TestBufferedEventsDrainAfterCancel`, `TestPublishCancelCloseConcurrent`,
  `TestPublishAfterCloseAndRepeatedClose`,
  `TestPublishWhileSubscribersJoinAndLeave` (20 rounds of 4 publishers and
  4 join/leave goroutines).
* Node shutdown: `startNode` in `internal/app/events_integration_test.go`
  cancels the node and fails if `Run` does not return `nil` within 10 s.

## Delivery policy

Bounded queue of 64 per subscriber, drop-newest, exact Delivered/Dropped
counts, in-memory at-most-once. Forwarding makes 3 attempts with a 2 s deadline
each, then drops. Missed notifications are repaired by Week 10 reconciliation.
Details are in `source/docs/api-and-protocols.md`.

## What this establishes, and what it does not

It establishes that fan-out, bounded overflow, cancellation and closure safety
hold in the executed tests, and that the running node's HTTP handler is wired to
the bus and to a second process. It does **not** establish race freedom: the
race detector could not run at the checkpoint; the later Linux run
(`05-race-linux.txt`) found no data race in the executed paths, which is still not proof. Nor does it
establish durability, or delivery under every failure.
The live run on Windows ended by killing the processes; clean shutdown is shown
by the tests.
