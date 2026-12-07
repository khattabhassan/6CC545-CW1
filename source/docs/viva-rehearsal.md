# CW2 viva rehearsal

Student number: 100854079

Final commit and tag: `final-cw2` (see `../../repository.txt`)

| Activity | Time | Command or evidence |
|---|---:|---|
| Final commit and architecture | 2 min | `git show --stat final-cw2`; `README.md`; `docs/deployment.md` (three listeners) |
| Three nodes, membership, authorised request | 2 min | `RUNBOOK.md` 4.1-4.4; `GET /v1/membership` on 8441 |
| Transfer a file, verify size and hash | 2 min | `RUNBOOK.md` 4.4; compare `sha256sum demo.txt` with `/v1/sync` on node-c |
| One rejection or failure and recovery | 1 min | reader PUT → 403; or `docker compose -f compose.secure.yaml stop node-b`, watch expiry, start it, see incarnation 2; or `RUNBOOK.md` 4.6 (revoke node-c live) |
| Trace code and tests | 4 min | see the code map below |
| Alternatives, limits, a safe change | 3 min | `docs/threat-model.md` R1-R6; `docs/report-plan.md` evaluation |

## Code map for the twelve questions

1. **Identity and permission.**
   * Client: `security.Require` via `app.protectAPI` (`internal/app/secure.go`).
   * Peer: `requirePeer` reads `security.PeerIdentity(r.TLS)` and checks the
     allow-list.
   * gRPC: `rpcfiles.RequirePeerIdentity` plus `Service.BindRequester`.
2. **Slow subscriber.** `events.Bus.Publish` makes a non-blocking send under
   `mu` and counts drops (`internal/events/bus.go`).
3. **Channel closure.**
   * The bus owns every subscriber channel.
   * `Cancel` and `Close` are idempotent and close under the same mutex as
     `Publish`.
4. **Visibility.**
   * A file is visible after the rename and map update in `Store.Put`.
   * `file.added` is published by `publishCommitted` only after `Put`
     returns.
5. **What the race run shows.** No race was detected in the paths the tests
   executed, under Linux `-race`; that is not proof for other interleavings.
6. **Why separate identities and storage.** These give independent failure,
   ownership and replay state per node. A shared directory would break the
   per-process locks.
7. **JWT checks.** `TokenValidator.Validate` accepts exactly one algorithm:
   ES256 with only the public key in the secure deployment (HS256 only in the
   teaching mode). It checks issuer, audience, required exp/nbf with zero
   leeway, subject and role. A node cannot mint tokens: it has no private key.
8. **Certificate to identity.**
   * The chain is verified to the lab CA.
   * The URI SAN `spiffe://cw2.local/<id>` gives the identity.
   * The client pins it (`VerifyConnection` in `sync.go`, the check after the
     call in `rpcfiles.FetchSecure`).
9. **Old announcements.**
   * A durable watermark per identity rejects (incarnation, sequence) that are
     not newer, even after expiry or a restart.
   * A rejected announcement never refreshes `LastSeen`.
10. **Conflicting metadata in different orders.**
    * `syncstate.Compare` is a total order on (version, writer_id).
    * `apply` re-checks under the per-name lock, so the arrival order does not
      matter.
    * An equal-version loser is kept as `<name>.conflict-<writer>`
      (`applyLocked` captures the bytes, `apply` writes the copy after the
      lock is released). Live: `evidence/final/live-sync/04-conflicts.txt`.
    * A delete is a tombstone with a higher version (`versionedStore.Delete`),
      so an old copy on another node cannot bring the file back.
11. **Corrupt, truncated or oversized transfers.**
    * `Store.Put` reads at most size+1 bytes and checks the hash before the
      rename.
    * The temp file is removed and the old version and content stay.
12. **What stops at shutdown.**
    * In order: gossip and sync loops (fetches cancelled); IPC listeners; the
      peer HTTPS server; the bus and forwarders; idle client connections.
    * HTTP and gRPC each get a fresh `NODE_TIMEOUT`.

13. **Revoking a stolen node key.** `security.RevocationList`: the serial is
    checked in `VerifyConnection` (every handshake, also resumed sessions), in
    `requirePeer` and in the gRPC interceptor `rejectRevoked`.
    `watchRevocations` re-reads the file every 2 s and closes idle
    connections, so the change applies within seconds without a restart.

## Safe change exercise (suggested)

Change `eventQueue` in `internal/app/events.go` from 64 to 1. Prediction:
`TestEventsTwoNodesThroughApplication` still passes (one event per test),
while burst tests in `internal/events` count more drops. Run
`go test ./internal/events ./internal/app`, compare the results, then restore
the value.
