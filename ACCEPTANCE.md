# CW2 acceptance evidence matrix

Student number: 100854079

Repository: see `repository.txt` (it must be private, with teaching-team access).

Final commit and tag: every result below was produced from code commit `6b28d366e1e62b0d103a65b4f5bc54e7b0e8e90e`.
Tag `final-cw2` is the next commit: it adds only this matrix, `repository.txt`, the
`evidence/` outputs and their READMEs, the report's timing figure, and the
`cw2-weeks/` week snapshots (with one `.dockerignore` line keeping them out of the
image build context). It changes
no source, build or deployment file
(`git diff --stat 6b28d366e1e62b0d103a65b4f5bc54e7b0e8e90e final-cw2`).

Run date and environment: 2026-12-07 16:17-16:25 UTC (`final.sh`), then
`slow-consumer.sh` and `peer-attacks.sh` at the same commit.
* Host: Windows 11 amd64, go1.27.1, no gcc.
* Race runs: go1.27.3 linux/amd64 in `golang:1.27.3-bookworm`.
* Docker Desktop and Compose v2. Versions and image digests are in
  `evidence/final/00-environment.txt`.

Reproduce: `sh source/scripts/evidence/final.sh` from the submission root (see `RUNBOOK.md`).

| ID | What was demonstrated | Status | Evidence path |
|---|---|---|---|
| CW2-RT0 | CW1 build, REST/state (health, status, bounded JSON 400, registry 201/409/400), bounded TCP and UDP messaging (accepted acks, refused dial), gRPC `ListFiles` via `/v1/remote-files` (200, 404, 503 when the peer stopped) on the real `cmd/node`; every CW1 package test passes | Pass | `evidence/final/03-rt0-cw1-live.txt`, `01-release-checks-host.txt` |
| CW2-AT1 | Two subscribers both receive; a slow subscriber drops newest without blocking publication or the other subscriber; cancel/close are idempotent and concurrent-safe; bounded forwarding; two-node notification through the application | Pass | `01-release-checks-host.txt` and `02-race-linux.txt` (`internal/events`: TestTwoSubscribersAndTopics, TestSlowSubscriberDropsNewest, TestPublishCancelCloseConcurrent, TestForwardRetriesThenDrops; `internal/app`: TestEventsTwoNodesThroughApplication); live `live-security/05-peer-mtls.txt`; live slow subscriber on node-a (120 uploads all 201, the slowest in 0.41 s; counter consumer 120/120; 22 dropped for the slow subscriber only; both peers accepted 120; stop 1.04 s) in `live-events/01-slow-consumer.txt` |
| CW2-AT2 | Unsafe names and oversize rejected; concurrent readers and writers see complete versions; size and SHA-256 verified; a failed write keeps the old version; recovery removes temps; race-free in the executed paths | Pass | `internal/storage` tests in `01` and `02-race-linux.txt`; live 422 in `live-sync/04-conflicts.txt`; no `.tmp-*` file in `live-sync/05-failure-recovery.txt` |
| CW2-AT3 | `compose.secure.yaml` validates and starts three healthy, distinct real nodes on the private `peers` network; only the API port is published, on 127.0.0.1 | Pass | `live-security/03-secure-up.txt`, `live-sync/02-membership.txt` |
| CW2-AT4 | Writer PUT 201, reader GET 200; 401 for missing, malformed, expired, wrong-audience and wrong-issuer tokens, for unknown routes, and for forged writer tokens (HS256 with the old shared key; ES256 from a key the lab never issued); nodes hold only the ES256 public key; reader PUT 403; plain HTTP 400; untrusted client refused; peer listener refuses a client without a certificate; startup refused for incomplete security or a wrong certificate; a revoked node certificate refused by every peer within 2 s and accepted again after it is un-revoked. Verification stays on throughout (no `-k`) | Pass | `live-security/03-secure-up.txt`, `04-api-authz.txt`, `05-peer-mtls.txt`, `06-failures-and-shutdown.txt`; revocation live in `live-sync/04-conflicts.txt`; Secure*, ES256* and Revocation* tests in `live-security/02-tests.txt`; live attacks on the private peer listener of node-b and node-c, 9/9 refused each (no client certificate, rogue-CA certificate, non-enrolled lab identity 403, forged event origin 403) in `live-security/07-peer-attacks.txt` |
| CW2-AT5 | Full membership from a seed ring; the stopped node-b expires after the 4 s TTL on A and C; node-b restarts with incarnation 2 and is re-accepted; restored watermarks; replay, identity mismatch and oversize rejected (integration test) | Pass | `live-sync/02-membership.txt`, `05-failure-recovery.txt`; TestAnnounceReplayIdentityAndRestart in `live-sync/01-tests.txt`; live replay (409 stale), impersonating announcement (403) and oversize/unknown-field (400) against running nodes, with membership unchanged afterwards, in `live-security/07-peer-attacks.txt` |
| CW2-AT6 | mTLS fetch pinned to the peer identity; size and hash verified before commit; identical (version, writer, sha256) on all nodes; live equal-version conflict (node-b and node-c both version 1 while node-c was partitioned) resolved to node-c on every node, with node-b's write kept as `plan.txt.conflict-node-b`; repeated decision stable across rounds; a later write wins everywhere without a copy; DELETE replicated as a tombstone (reader 403, writer 204, 404 on every node); corrupt transfer and equivocation rejected | Pass | `live-sync/03-transfer.txt`, `04-conflicts.txt`; TestSyncRejectsCorruptTransferAndKeepsOldVersion, TestSyncQuarantinesEquivocation, TestSyncRacesLocalWriteAndReverseOrder, TestSyncConcurrentLoserKeptAsConflictCopy, TestSyncTombstoneDeletesAndBlocksOlderVersions, TestThreeNodesDeletePropagates |
| CW2-AT7 | Peer down: 504/503 within `NODE_TIMEOUT` and sync backoff; integrity 422; auth 401/403; malformed announcements 400; a stop under upload load took 1.32 s (bound 10 s, exit 0); no partial files; a cancelled transfer keeps the committed file; corrupt state fails closed | Pass | `live-sync/05-failure-recovery.txt`, `live-security/06-failures-and-shutdown.txt`; TestSyncCancelDuringTransferKeepsCommittedFile, TestDurableStateFailsClosed |

## Detailed notes and limits

* **Race detector.**
  * `go test -race` cannot run on the Windows host. `01` records the
    error, and it is **not** counted as a race result.
  * `02-race-linux.txt` runs `-race` with and without `-tags acceptance`
    over the whole module.
  * "No race detected" covers only the interleavings that ran.
* **Working tree.** `git status` in `00` shows only
  `evidence/final/00-environment.txt`, the file the script is writing at that
  moment.
* **Conflicts (AT6).** Two near-simultaneous writes on a connected cluster
  do not give equal versions, because the notification makes one node see the
  other first. The live run therefore partitions node-c by revoking its
  certificate. node-c still serves clients, but its peers refuse it, so the
  writes on node-b and node-c are both version 1. After the line is commented
  out, every node picks node-c (the larger writer ID) and keeps node-b's bytes
  as `plan.txt.conflict-node-b`.
* **Revocation (AT4).** `secrets/revoked.txt` is bind-mounted and re-read
  every 2 s. During the run it only grows: un-revoking comments the line out,
  because Docker Desktop can serve a shrunk bind-mounted file late. The
  original file is restored after the deployment is down.
* **Live replay (AT5).** `cmd/peercheck` runs in a container on the private
  peer network with a copy of node-a's genuine credentials (a stolen peer
  certificate) and sends the hand-crafted requests: every one is refused, and
  the real node-a stays a live member. Recorded right after `final.sh`, at
  the same code commit (`live-security/07-peer-attacks.txt`).
* **Slow consumer (AT1, AT7).** The normal deployment's queues never fill.
  The live demonstration therefore turns on a demo-only slow subscriber
  (`DEMO_SLOW_CONSUMER=2s`, off by default) on node-a. It was recorded right
  after `final.sh`, at the same code commit (see the header of
  `live-events/01-slow-consumer.txt`).
* **Windows curl.** It needs `--ssl-no-revoke` (Schannel; the lab CA
  publishes no CRL distribution point). Chain and hostname verification
  remain on. Node-to-node revocation is enforced by the nodes themselves
  (`REVOKED_FILE`).
* **Earlier fixes.** Weekly failures and their repairs are kept in
  `evidence/week08/before-fix/` and `evidence/week10/before-fix/`, and
  explained in `source/docs/implementation-log.md`.

## Coverage checks

- [x] Results refer to the recorded final commit.
- [x] Ordinary, acceptance-tag and race results are separate files.
- [x] Live three-node behaviour is evidenced separately from package tests.
- [x] Negative cases include an interpretation of the rejection.
- [x] No private key or bearer token is exposed. Paths are repository-relative, except the Docker mount line in `02`, which shows the host checkout path.
- [x] No check is blocked, except host `-race`, which is replaced by the Linux run.
