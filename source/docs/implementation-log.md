# CW2 Implementation Log

Student number: 100854079

Repository and working branch: github.com/khattabhassan/6CC545-CW1, branch `main`

CW1 baseline commit: `8db568f` (tag `final-cw1`, unchanged)

The CW1 version of this file (an empty table) is kept in git history at `final-cw1`.

Supplied teaching scaffolds are listed in `NOTICE_CW2.md`; files marked
"Supplied scaffold" in their package comment come from the module team.

**How the work was checked.** No change was accepted on the strength of a
description of it. Each one had to pass checks that run the real code:

* `go build`, `go vet` and `go test -count=1 ./...` after every step, so every
  commit and every weekly tag is green;
* the race detector (`go test -race`, with and without `-tags acceptance`) in
  the Linux build image, because it cannot run on this Windows host;
* the supplied contract and acceptance tests left unchanged, so the code is
  measured against the module's own tests, not tests written to fit it;
* live runs of the three real containers for every week, recorded by scripts
  (`scripts/evidence/`) with the commit in each file's header, including the
  failure cases (wrong tokens, wrong certificates, stopped peers, corrupt
  transfers, stops under load);
* when a check failed, the failing output was kept (`before-fix/`) and the
  cause was diagnosed before changing code. Twice the test, not the code, was
  wrong (entries 4 and 6), and the test was corrected rather than weakened;
* the final zip was unpacked into an empty directory, built and tested there,
  and searched for keys, tokens and `secrets/` before submission.

I ran the demonstrations, read the evidence files against the acceptance
table, and rehearsed the explanations in `viva-rehearsal.md` so that I can
explain each design without notes.

---

## Entry 1: CW1 feedback repair (single source tree)

Date: 2026-12-07. Week and task: CW1 feedback, before Week 6.

Starting commit: `8db568f` (`final-cw1`). Resulting commit: `35e6c7c`.

Goal: one module where weeks 1-5 are merged cumulatively, gRPC compiles, and
`go test ./...` passes from `source/`.

Feedback received (CW1, 40/100): weeks 2-5 were separate starter snapshots;
week03's peer API failed because DecodeOne was a TODO there; week05 did not
compile (no generated bindings); no node could start in week02-05; evidence
and docs were missing. Advice: "keep one source/ tree, merge each week into the
last, and run the full suite before tagging."

Files or components changed: merged `week02`..`week05` into `source/` one week
per commit (`71216e7`, `ec6a141`, `f4e9d57`, `35e6c7c`); deleted the
snapshot folders; kept their docs in `docs/cw1/`.

Decision and reason: merge in week order, keeping the *completed* file from the
week that owned it (for example Week 1 `config.go` and Week 2 `rest.go`, never a
later week's TODO copy). After each step I ran `go build`, `go vet` and
`go test ./...` so every commit is green.

Problem encountered: `protoc` was not installed, and downloading the binary was
blocked in my environment.

Change made: I used `buf` v1.76.0 (a pure-Go protobuf compiler, installed
through the Go module proxy) with the pinned plugins `protoc-gen-go` v1.36.6 and
`protoc-gen-go-grpc` v1.5.1 (`buf.gen.yaml`, `scripts/generate-buf.*`). The
generated `files.pb.go`, `files_grpc.pb.go` and `go.sum` are committed.

Tests and results: `go test ./... -count=1` passes for all packages at
`35e6c7c`, including the 7 `rpcfiles` tests, 4 of which failed in the CW1
week05 snapshot.

Remaining limitation: the race detector cannot run on this Windows machine (no C
compiler); see the Week 6 evidence.

## Entry 2: Week 6, local events

Date: 2026-12-07. Week and task: Week 6, tasks 6.1-6.7.

Starting commit: `35e6c7c`. Resulting commit: see `evidence/week06/README.md`.

Goal: an in-process broadcast bus with bounded queues, two consumers of a real
application event, and notification of a second node over the CW1 transport.

Files or components changed: `internal/events/bus.go`, `bridge.go` (the
TODOs), `bus_extra_test.go`; `internal/app/events.go` (hub: one bus, counter and
logger consumers, forwarders, inbound dedupe); `internal/app/stage.go` (wiring,
shutdown order); `internal/state/catalog.go` (`Add`);
`internal/httpapi/peers.go` (`POST /v1/files` metadata registration);
`internal/config/config.go` (`-event-peers`); `docs/api-and-protocols.md`.

Decision and reason: sends and closes happen under one mutex, and the sends are
non-blocking. This makes "send on closed channel" impossible without ever
holding the lock while waiting for a consumer. A full queue drops the newest
event and counts it, because the teaching policy forbids blocking the publisher;
missed events are repaired later by reconciliation. Inbound peer notifications
use a separate topic that no forwarder subscribes to, so a notification can
never bounce between nodes.

Ownership statement: the bus is constructed once in `app.Wire`, outside every
request path, and passed by closure to the handlers. The hub owns all event
goroutines and stops them after the listeners close.

Tests and results: see `evidence/week06/`. The supplied acceptance tests pass;
my tests cover fan-out vs work-sharing, a slow subscriber next to an active one,
the cancel/close cases, publishing while subscribers join and leave, Forward
retry-then-drop against a peer that never answers, and two real node processes.

Remaining limitation: events are in memory only and at-most-once; the Week 6
event is a *metadata* event (registering a record does not prove content
exists); the TCP transport is plaintext (closed loopback lab only).

Sources: Go memory model (https://go.dev/ref/mem); Go blog "Pipelines and
cancellation".

## Entry 3: Week 7, verified storage

Date: 2026-12-07. Week and task: Week 7, tasks 7.1-7.7.

Starting commit: tag `week06`. Resulting commit: see `evidence/week07/README.md`.

Invariant written before implementation (Task 7.1): see
`docs/api-and-protocols.md#storage-invariant-task-71` and the package comment
of `internal/storage/store.go`.

Goal: one authoritative store per node; uploads verified by exact size and
SHA-256 before an atomic commit; `file.added` only after the commit; REST and
gRPC listing the same committed data.

Files or components changed: `internal/storage/store.go` (the TODOs:
ValidateName, Put, Open, Snapshot, plus Recover), `store_extra_test.go`;
`internal/httpapi/storage.go` (PUT/GET `/v1/files/{name}`, GET `/v1/files`);
`internal/app/files.go` (store creation, gRPC catalogue adapter, `-import-dir`);
`internal/app/stage.go` (wiring; the Week 6 metadata-only POST is removed);
`internal/config/config.go` (`-data-dir`, `-max-file-bytes`, `-import-dir`;
`-seed` now gives a clear error); run scripts updated.

Decision and reason: one coarse RWMutex held only for the commit (rename plus
map) and for copying a read. Streaming and hashing happen outside the lock.
`Open` returns an in-memory copy, which keeps reads coherent and lets rename
succeed on Windows, where an open handle can block replacement. The CW1
catalogue (`state.Catalog`) is no longer used by the node: a second mutable list
could disagree with the stored bytes.

Problem encountered: the Week 6 integration tests failed with 405 after the
change, because they used the removed metadata POST. Diagnosis: expected; Week 7
moves `file.added` to the storage commit. Change made: the tests now upload real
content and also check that a rejected upload publishes nothing.

Tests and results: see `evidence/week07/`.

Remaining limitation: the race detector is not available on this Windows
machine (the run is repeated in Docker in Week 8). Atomic visibility is tested
on Windows here and on Linux in the Week 8 containers. The mutex does not
protect a directory shared by two processes.

## Entry 4: Week 8, configuration and three-node deployment

Date: 2026-12-07. Week and task: Week 8, tasks 8.1-8.7.

Starting commit: tag `week07`. Resulting commit: see `evidence/week08/README.md`.

Goal: the real `cmd/node` configured from the environment, running as three
independent containers with separate volumes, recovering its catalogue after a
restart and stopping within a bound.

Files or components changed: `internal/config/config.go` (env mapping,
precedence, local and container modes, advertise and seed validation),
`config_env_test.go`; `internal/model/model.go` and
`internal/rpcfiles/client.go` (accept lab service names, not just loopback);
`internal/app/files.go` (`Store.Recover` before listeners);
`internal/app/stage.go` (gRPC seeds into the registry); `cmd/node/main.go`
(SIGTERM); `cmd/probe`, `cmd/deploycheck` (supplied); root `Dockerfile`,
`compose.yaml`, `.env.example`, `.dockerignore`, `.gitignore`,
`.gitattributes`; `docs/configuration.md`, `docs/deployment.md`.

Decision and reason: I kept the CW1 loopback policy as the default (`local`)
and added an explicit `container` mode instead of deleting validation. In
container mode a listener may bind `0.0.0.0`, but anything that is *advertised*
or *dialled* must be a single-label service name. A typo can therefore not make
a node advertise `0.0.0.0` or dial an arbitrary internet host.

Problem encountered: Docker Hub is blocked on my network, so
`golang:1.27.3-bookworm` cannot be pulled. Change made: the Dockerfile defaults
to the same official images through `public.ecr.aws/docker/library/...`
(overridable in `.env`).

Problem encountered: the race detector could not run on Windows (Weeks 6-7).
Change made: `docker build --target test .` runs `go test -race ./...` in the
Linux build image (cgo + gcc). Result in `evidence/week08`.

Remaining limitation: the peer ID registered from a seed comes from the DNS name
and is not authenticated (Week 9 adds certificates; Week 10 membership). Traffic
is still plaintext on the bridge.

Problem encountered (1): the first evidence run of the Linux `-race` targets
failed, while every package passed on Windows:

    --- FAIL: TestFailedReplacementKeepsOldVersionThroughRoute (1.03s)
        events_integration_test.go:53: node node-a stopped with HTTP shutdown: context deadline exceeded

There was no `DATA RACE` report. Diagnosis: `net/http`'s `Server.Shutdown`
treats a connection that has been accepted but never carried a request
(`StateNew`) as active for up to 5 s (Go issue 22682). The shared test client
had dialled a spare keep-alive connection, and the test node's 1 s `Timeout`
expired first. The node itself was correct: it force-closed the connection and
reported the missed deadline, as `Run` is designed to. Change made: the test
helper now calls `http.DefaultClient.CloseIdleConnections()` before stopping
a node. I left the deadline check in `Run` unchanged, so a real stuck request
is still reported. Check: `go test -race -count=15 ./internal/app` passes in
`golang:1.27.3-bookworm`. The failing output is kept in
`evidence/week08/before-fix/02-docker-test-targets*.txt`.

Problem encountered (2): in the first live run, every
`/v1/remote-files?peer_id=…` returned no reply after 4 s, the HTTP
`WriteTimeout`. gRPC debug logging (`GRPC_GO_LOG_SEVERITY_LEVEL=info`) showed
the channel never received a resolver update. grpc-go's default `dns`
resolver also queries the TXT record `_grpc_config.node-b` and waits for it.
Docker's embedded DNS forwards that query upstream, where it never answers.
Week 6 TCP forwarding to the same names worked, because it uses a plain A
lookup. Change made: `rpcfiles.Fetch` dials `passthrough:///host:port` with
`WithDisableServiceConfig()`. Name resolution is then the ordinary OS/Docker
lookup. Check: the rerun of `scripts/evidence/week08.sh` (files `03`-`05`).
The failing run is in `evidence/week08/before-fix/04-*.txt`. A secondary bug
followed: the failed call was not bounded by `NODE_TIMEOUT` (2 s) but by the
HTTP write timeout. Closing the channel also waited about 2 s for the stuck
resolver.

## Entry 5: Week 9, secure transport, tokens and identity

Date: 2026-12-07. Week and task: Week 9, tasks 9.1-9.9.

Starting commit: tag `week08`. Resulting commit: see `evidence/week09/README.md`.

Goal: no plaintext path to data in the secure deployment. Clients are
authorised by JWT role. Peers are authenticated by mutual TLS, and their
certificate identity is bound to what they claim.

Files changed:
* `internal/security` (TLS, JWT and identity; contract tests pass).
* `cmd/devcert`, `cmd/devtoken` (supplied).
* `internal/config/config.go` (nine settings, fail-closed validation).
* `internal/app/secure.go`: `loadSecurity` (own-identity check),
  `protectAPI`, `requirePeer`, `peerMux`, events over HTTPS.
* `internal/app/app.go` (HTTPS listener and policy).
* `internal/app/stage.go` (gRPC `grpc.Creds` + interceptor, peer listener,
  https seeds).
* `internal/rpcfiles/{client,identity,service}.go`: `FetchSecure`,
  `RequirePeerIdentity`, `BindRequester`.
* `internal/httpapi/remote.go`: injectable fetch.
* `compose.secure.yaml`, `docs/threat-model.md`, plus the docs above.
* `go.mod`: `github.com/golang-jwt/jwt/v5 v5.3.1`, then `go mod tidy` and
  `go mod verify`.

Decisions and reasons:
* Unknown API routes are protected too: `protectAPI` wraps the whole mux, and
  only `/healthz` is exempt. A route added later cannot be public by accident.
* Hostname verification alone does not identify a peer. `devcert` puts
  `localhost` in every certificate, so after the handshake the client also
  compares the server's URI identity with the peer it meant to call. A
  registry entry pointing at the wrong node is rejected (tested with
  `node-x`).
* In secure mode the plaintext CW1 TCP/UDP transports are refused at
  configuration time, not merely left unused. Week 6 notifications move to
  `POST /v1/peer/events` on the mTLS listener. The event origin must equal
  the sender's certificate identity, so a node cannot inject another node's
  events.
* A node verifies its own certificate at startup: it must chain to `CA_FILE`
  and carry identity `NODE_ID`. A wrongly mounted certificate is a startup
  error, not a stream of handshake failures later.

Problems encountered:
* Windows `curl` (Schannel) refused the lab certificate with "revocation
  status is unknown". The lab CA has no CRL or OCSP. The evidence uses
  `--ssl-no-revoke`, which skips only the revocation lookup; chain and
  hostname verification against `--cacert` remain. This is listed as residual
  risk R2. I did not use `-k`.

Tests: `TestSecureStartupFailsClosed`, `TestSecureAPIRolesAndTLS`,
`TestSecureTwoNodesEventsAndRemoteFiles`, `TestPeerListenerRequiresMutualTLS`,
`TestSecureGRPCBindsRequesterToCertificate`, `TestSecurityModeFailsClosed`.
They also pass under `-race` in the Linux image.

Remaining limitations: see `docs/threat-model.md` R1-R6. The most important
one is that HS256 shares one key with every verifier.

## Entry 6: Week 10, membership and verified synchronisation

Date: 2026-12-07. Week and task: Week 10, tasks 10.1-10.8.

Starting commit: tag `week09`. Resulting commit: see `evidence/week10/README.md`.

Goal: three nodes that find each other through authenticated gossip from a
single seed each, and converge on the same bytes and the same deterministic
conflict decision. No node is a permanent coordinator.

Files changed:
* `internal/membership`, `internal/syncstate`, `internal/transfer` (contract
  tests pass).
* New `internal/app` files:
  * `nodestate.go`: durable incarnation and watermarks, fail closed;
  * `versions.go`: versioned catalogue, per-name cancellable locks, startup
    repair, `versionedStore`;
  * `gossip.go`: announce route and loop, candidates, expiry;
  * `sync.go`: reconciler with identity-pinned clients, worker bound, backoff;
  * `week10.go`: lifecycle.
* Changes to `stage.go`, `secure.go` (allow-list, peer routes), `events.go`
  (notice signal, `file.synced` consumer), `files.go` and `config.go` (five
  settings).
* `compose.secure.yaml`: seed ring and allow-list.

Decisions and reasons:
* Metadata exchange uses a new mTLS route, `GET /v1/peer/catalog`, instead of
  extending the CW1 protobuf. The versions belong to Week 10. Changing
  `ListFiles` would have meant regenerating CW1 bindings and changing their
  regression tests.
* The per-name lock is a 1-slot channel rather than a `sync.Mutex`, so a
  waiter can give up when its deadline passes. Holding it through
  `transfer.Fetch` is simple and correct: a stale proposal is discarded before
  any bytes change. The cost is that same-name requests wait (bounded by
  4 x `NODE_TIMEOUT`).
* Sync clients are pinned to the member's certificate identity with
  `tls.Config.VerifyConnection`. Hostname verification alone would accept any
  node's certificate for `localhost` in local runs.
* The watermark file is written on every accepted announcement. This is about
  four small fsynced writes per second in the lab, accepted in exchange for
  replay protection that survives a crash.

Problems encountered:
* My first race test failed, and the test was wrong, not the code. A local
  write v1 by `node-a` correctly *loses* to a remote v1 by `node-b`: the
  writer tie-break makes the larger ID win. In the real flow the remote
  version is observed when planned, so the local write becomes v2. The test
  now models that. This confirmed that `NextVersion` must use the highest
  *observed* version, not only the current local one.
* A stray Windows-1252 byte (an ellipsis) in entry 4 of this log made it
  invalid UTF-8. I replaced it with `...`.

Tests:
* `TestThreeNodesMembershipTransferAndConflict`
* `TestAnnounceReplayIdentityAndRestart`
* `TestDurableStateFailsClosed`
* `TestSyncRejectsCorruptTransferAndKeepsOldVersion`
* `TestSyncQuarantinesEquivocation`
* `TestSyncRacesLocalWriteAndReverseOrder`
* `TestSyncCancelDuringTransferKeepsCommittedFile`

`go test -race -count=5` passes in the Linux image.

Remaining limitations:
* There are no deletions or tombstones.
* The losing concurrent write is discarded, not kept.
* An enrolled but dishonest node can win every conflict by advertising a
  high version.
* Detection is time-based (TTL), not a failure-detector guarantee.

## Entry 7: Final acceptance gaps (live slow subscriber, deployment diagram)

Date: 2026-12-07. Week and task: final acceptance rehearsal.

Starting commit: `38d3131`. Resulting commits: `6524f01` to `02f8aa9`.

Goal: close two gaps found by checking the submission against the module
briefing. The briefing asks to *watch* two subscribers and a slow one, but the
slow subscriber was shown only in tests: the live queues never filled. The
deployment diagram showed only the Week 8 plaintext layout.

Files changed: `internal/config/config.go` (`DEMO_SLOW_CONSUMER`, 0 to 5 s,
off by default); `internal/app/events.go` (`AddSlowConsumer`, the
`slow_consumer` field in `/v1/events`); `internal/app/stage.go` (wiring);
`slow_consumer_test.go`, `config_env_test.go`; `compose.secure.yaml` (node-a
only, from the host environment); `scripts/evidence/slow-consumer.sh`;
`docs/deployment.md` (final secure diagram), `configuration.md`,
`api-and-protocols.md`, `ACCEPTANCE.md`, `RUNBOOK.md`.

Decision and reason: the slow subscriber is a third ordinary subscriber on
the same bus, not a special code path, so the demonstration exercises the real
drop-newest rule. It waits on a timer that also ends when the hub stops, so it
cannot make shutdown slow. It is off unless set, and bounded to 5 s.

Problem encountered: the first unit test published 128 events in a tight
loop, and the *fast* counter consumer also dropped events (97 of 128). That is
the correct policy, since every subscriber has the same 64-slot queue, but it
is not what the test meant to show. The test now paces publication the way real
uploads are paced, so only the slow subscriber's queue fills.

Tests and results: `TestDemoSlowConsumerDropsWithoutBlocking`,
`TestDemoSlowConsumerOffByDefault`, `TestDemoSlowConsumerBounds`; full suite
green. Live (`evidence/final/live-events/01-slow-consumer.txt`): 120 uploads
all 201 (slowest 0.51 s), counter consumer 120 of 120, slow subscriber took 33,
25 dropped for it alone, node-b and node-c each accepted 120 notifications,
node-a stopped in 1.38 s with exit code 0.

Remaining limitation: `/v1/events` reports bus totals, not per-subscriber
drop counts; the slow subscriber's share follows from the counter total minus
what it received and what is still queued.

## Entry 8: Closing the remaining evidence gaps

Date: 2026-12-07. Week and task: final acceptance, after a self-review against
the module briefing.

Starting commit: `0459cb0`. Resulting commits: from `8b457a3` onward.

Goal: two gaps remained. The Week 6 and Week 7 race runs were blocked on the
Windows host and never repeated for those tags. Peer-protocol attacks (replay,
impersonation, rogue certificates) were shown only by integration tests, not
against the running deployment.

Files changed: `cmd/peercheck` (new evidence tool),
`scripts/evidence/peer-attacks.sh`, `race-linux-tag.sh`,
`race-linux-harnessfix.sh`; evidence READMEs for Weeks 6, 7 and 10;
`ACCEPTANCE.md`, `RUNBOOK.md`.

Decision and reason: `peercheck` runs in a container on the private bridge,
because port 9444 is deliberately not published. It uses a copy of node-a's
genuine credentials, standing for a stolen peer certificate, and sends only
requests that must be refused, so the evidence run cannot change the
cluster's membership or files. It checks the server's identity too.

Problem encountered (1): in the first run the "rogue CA" case was refused,
but for the wrong reason. Go's TLS client sends no certificate when none
matches the CA names in the server's request, so the server only saw "no
certificate". Change made: the tool now always presents its certificate
(`GetClientCertificate`), and the server rejects it with "unknown certificate
authority".

Problem encountered (2): the Linux `-race` run at tags `week06` and `week07`
reported no data race, but `internal/app` failed with "HTTP shutdown: context
deadline exceeded". This is the test-harness flake found and fixed in Week 8
(entry 4), which was already present in those tags. To show that it is
nothing else, the same exports were rerun with only the one-line test-helper
change from `bbd3930` applied. `go test -race -count=10 ./internal/app`
passed for both. The tags themselves are not changed.

Tests and results:
* `evidence/final/live-security/07-peer-attacks.txt`: 9 of 9 attacks refused
  on node-b and on node-c. The real node-a stayed a live member.
* `evidence/week06/05-race-linux.txt` and `evidence/week07/05-race-linux.txt`.

Remaining limitation: the equal-version tie-break between two writers is still
shown by integration tests rather than live, because forcing two exactly
simultaneous first writes on a running cluster needs a network partition
that the lab does not provide.

## Entry 9: Removing the stated design limits (R1, R2, deletes, lost writes)

Date: 2026-12-07. Week and task: final system, after a self-review against
the Week 9 and Week 10 assessment criteria.

Starting commit: `88544eb`. Resulting commits: the next commits on `main`.

Goal: four limits were stated rather than solved:
* R1: every node held the shared HS256 key, so it could mint tokens;
* R2: a stolen node key could not be revoked;
* files could not be deleted;
* the losing concurrent write was discarded.

The equal-version tie-break had also been shown only by tests, not live.

Files changed:
* `internal/security/jwt.go`, `revocation.go` (new);
* `internal/config/config.go`;
* `internal/app/secure.go`, `stage.go`, `sync.go`, `versions.go`;
* `internal/storage/store.go` (`Delete`);
* `internal/syncstate/conflict.go` (`Deleted`, `EmptySHA256`);
* `internal/httpapi/storage.go` (DELETE);
* `cmd/devcert`, `cmd/devtoken`;
* `compose.secure.yaml`;
* the Week 9 and Week 10 evidence scripts, and the docs.

Decisions and reasons:
* **ES256 tokens (R1).** A token signed by a P-256 key on the host is
  verified with the public key only, so a compromised node can no longer
  mint tokens. The validator accepts exactly one algorithm per node. An
  HS256 token "signed" with the public key bytes is therefore refused, not
  accepted (algorithm confusion). HS256 stays only for the Week 9 teaching
  mode, and setting both key files is a startup error.
* **Revocation list (R2).** I chose a file of serial numbers that each node
  re-reads every 2 s. A CRL or OCSP responder would need a service the lab
  does not have. The check is in `VerifyConnection`, which also runs on
  resumed TLS sessions, so a cached session cannot bypass it. It is repeated
  per peer HTTP request and per gRPC call, so a connection opened before the
  change is cut off at its next request. A node refuses to start with its own
  certificate revoked. On a bad or unreadable file it keeps the last good
  list and logs this (fail safe), instead of trusting everyone.
* **Tombstones.** A delete is a new version (`max+1`, `deleted`, size 0,
  empty-input digest), committed *before* the bytes are removed. A crash in
  between is finished by `repair`, never undone. Because the tombstone is a
  higher version, a node that missed the delete cannot bring the file back.
  A later write simply gets a higher version again.
* **Conflict copies.** Only an *equal*-version loser is a real concurrent
  write; a lower version is an older state that the winner had seen. The
  loser's bytes are read while the name's lock is held, and written as
  `<name>.conflict-<writer>` after it is released. Taking a second name's
  lock while holding the first could deadlock two nodes' workers. The copy
  is an ordinary local write, so it replicates like any file. If two nodes
  both make it, the copies have the same bytes and converge by the usual
  rule; a copy with the same digest is not made twice.

Problems encountered:
* **Shrinking `revoked.txt` live.** Appending a serial on the host reached the
  containers within 2 s. Removing it again (the file got shorter) made Go's
  read fail with "no data available" for about 25 s. Docker Desktop's bind
  mount served the old, longer size. `cat` in the container hid this, because
  by then the cache had refreshed. The node behaved as designed and kept its
  last good list. The fix is operational: un-revoke by commenting the line
  out, so the file only grows while the nodes run (RUNBOOK 4.6).
* **Live tie-break.** Two near-simultaneous writes on a running cluster do
  not give equal versions: the Week 6 notification makes one node see the
  other first (Entry 8). Revoking node-c's certificate partitions it from its
  peers while it still serves clients. A write on node-b and one on node-c
  are then both version 1, and the tie-break and conflict copy appear live
  once the line is commented out.
* **Editing scripts with Python on Windows.** Several edits turned `\n`
  escapes into real line breaks, because of quoting through the shell. I
  checked each script with `sh -n` and with the exact bytes, and wrote those
  escapes with `chr(92)`.

Tests:
* `TestES256ValidatorNeedsNoSecret`, `TestRevocationListLoadCheckReload`,
  `TestTokenKeyChoice`;
* `TestES256NodeAcceptsOnlyIssuerTokens` (forged and HS256 tokens get 401);
* `TestRevocationCutsOffPeerLive` (an open connection gets 403
  `certificate_revoked`; a new handshake fails);
* `TestRevokedOwnCertificateFailsStartup`;
* `TestSyncConcurrentLoserKeptAsConflictCopy` (copy made once; none for a
  later version);
* `TestSyncTombstoneDeletesAndBlocksOlderVersions`;
* `TestLocalDeleteAndInterruptedDeleteRepair`;
* `TestThreeNodesDeletePropagates` (reader 403, writer 204, 404 on every
  node, second delete 404).

Results: `go vet` and `go test ./...`, with and without `-tags acceptance`,
pass on Windows. Under `-race` in the Linux image no data race was reported.
The live runs are in `evidence/final/live-security/04-api-authz.txt` and
`evidence/final/live-sync/04-conflicts.txt`.

Remaining limitations:
* Tombstones are never garbage-collected.
* The revocation list is copied to each node by the operator; it is not a
  CRL/OCSP service.
* Bearer tokens still cannot be revoked; they live at most 15 minutes.
* An enrolled but dishonest node can still win every conflict by advertising
  a high version. No conflict copy is made then, because the versions are
  not equal, so the honest write is replaced.
