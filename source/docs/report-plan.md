# CW2 technical report plan

Student number: 100854079

Final commit: see `../../repository.txt`

Working report title: From separate snapshots to a secure, leaderless file-sharing cluster: design and evaluation of a three-node Go system

This plan points each section of the report to the code and evidence it can
draw on. The report (about 2,000 words ± 10 %) is in `report/` at the
submission root.

| Section | Planned words | Central point and evidence |
|---|---:|---|
| Executive summary and evolution from CW1 | 175 | CW1 lost marks because weeks 2-5 were separate snapshots and Week 5 did not build. CW2 merges them into one `source/` tree with one `cmd/node`. Evidence: `git log final-cw1..week06`, `evidence/final/03-rt0-cw1-live.txt` |
| Components and distributed architecture | 275 | One process owns one store, one bus and one versioned catalogue. Three listeners with three policies (API 8443, gRPC 9443, peer 9444). Configuration is flag > env > default, in two modes. Lifecycle: prepare → listen → loops; stop in reverse order. Evidence: `docs/deployment.md`, `internal/app/stage.go` (`wire`), `evidence/week08` |
| Indirect communication, concurrency and storage | 325 | Bus: per-subscriber bounded queues, drop-newest, counted, at-most-once. The forwarder has bounded retries. Store: private temp file, size+1 bound, hash, fsync, rename under the lock; `Open` returns a verified copy; `file.added` is published only after commit. Evidence: `internal/events`, `internal/storage`, AT1/AT2 |
| Security and threat model | 375 | TLS everywhere in secure mode; JWT HS256 with strict claims; reader/writer per method; mTLS with the URI identity bound to `requester_id` and event origin; post-handshake check of the server identity; fail-closed startup. Residual risks R1-R6. Evidence: `docs/threat-model.md`, `evidence/week09`, AT4 |
| Peer discovery, transfer and synchronisation | 375 | Gossip from a seed ring; candidates are not members; durable (incarnation, sequence) watermarks; local-clock TTL; (version, writer_id) order; equivocation quarantine; per-name ownership held through the verified fetch with a re-check under the lock. Evidence: `evidence/week10`, AT5/AT6 |
| Testing, resilience and evidence | 275 | Ordinary vs acceptance vs race vs live runs kept apart. The race detector runs only in Linux (no gcc on the host). What each failure test establishes and what it does not. Failures found and fixed: the gRPC DNS TXT stall, the Shutdown StateNew flake, the evidence-script temp-file race. Evidence: `evidence/final`, `docs/implementation-log.md` |
| Critical evaluation and future work | 200 | See the prompts below |
| Total | 2000 | |

## Architecture argument

The final system solves: a small closed group of nodes that each store
verified files, notify one another, and converge on the same content for each
name over authenticated, encrypted links.

Each node owns: its store directory and volume; its event bus; its versioned
catalogue and durable state (`state/`); its certificate identity.

Components communicate through:
* the client HTTPS API (JWT);
* mTLS gRPC `ListFiles` (CW1 metadata);
* the mTLS peer HTTPS routes: `/v1/peer/events`, `/announce`, `/catalog`
  and `/files/{name}`.

No node is a permanent coordinator after bootstrap: each node knows one seed
(a ring); membership spreads through authenticated gossip; any member
reconciles with any other. Evidence: `evidence/week10/05-failure-recovery.txt`
shows node-a's only seed stopped while A and C keep synchronising.

## Mechanism notes

| Mechanism | Choice and rationale | Evidence | Limitation or alternative |
|---|---|---|---|
| Events and back-pressure | bounded queue, drop-newest, counted; publish never blocks | AT1, `internal/events/*_test.go` | in-memory, at-most-once; anti-entropy repairs lost notices |
| Storage and concurrency | temp file + hash + rename under an RWMutex; verified in-memory read copy | AT2, `internal/storage/*_test.go` | the read copy limits file size (8 MiB); rename is not proof of power-loss durability |
| Containers and isolation | non-root, read-only root, one volume per node, loopback host ports | AT3, `evidence/week08` | single host; Docker DNS names are not authentication |
| Authentication and TLS | HS256 JWT for clients, mTLS URI identity for peers | AT4, `evidence/week09` | shared HS256 key (R1); no revocation (R2) |
| Discovery and membership | direct authenticated announcements with durable watermarks | AT5 | TTL detection cannot prove a peer is dead |
| Transfer and conflicts | `(version, writer_id)`; verified fetch under per-name ownership | AT6 | the losing concurrent write is discarded; no tombstones |
| Failure and shutdown | deadlines on every network call, backoff, ordered stop | AT7 | lock waits delay same-name writes (bounded) |

## Critical evaluation prompts

* **Strength:**
  * after any single node is stopped, the other two still converge;
  * the restarted node catches up through anti-entropy (`05-failure-recovery.txt`).
* **Trade-off:**
  * holding the per-name lock through the download is simple and prevents
    stale overwrites;
  * but a slow peer delays a same-name local write (bounded to
    4 × `NODE_TIMEOUT`).
* **Alternative:**
  * a staged verified download followed by a short conditional commit;
  * this needs a new storage API, so it was not selected for this scope.
* **Consistency limit:**
  * last-writer-wins by logical version is deterministic but loses one
    concurrent update;
  * an enrolled dishonest node can always win.
* **Next change:**
  * asymmetric token signing (removes R1);
  * or keeping losing versions as conflict copies.

## Referencing and disclosure

* Libraries:
  * google.golang.org/grpc v1.75.1;
  * google.golang.org/protobuf v1.36.6;
  * github.com/golang-jwt/jwt/v5 v5.3.1.
* Generated bindings: buf v1.76.0, protoc-gen-go v1.36.6, protoc-gen-go-grpc v1.5.1.
* Supplied teaching material: the module wireframe packs (scaffolds,
  contract tests, `cmd/devcert`, `cmd/devtoken`, `cmd/probe`,
  `cmd/deploycheck`).
* Sources [R1]-[R6] of the CW2 guide.
* AI-use statement: see `docs/implementation-log.md`.
