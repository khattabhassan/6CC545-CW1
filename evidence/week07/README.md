# Week 07 checkpoint evidence: concurrent verified storage

Student number: 100854079
Immutable tag: `week07`
Code commit under test: `6ce5b2f5afed117cb9976b83376552fdd6f21dfb`
Environment: Windows 11 amd64, go1.27.1, CGO_ENABLED=0, no C compiler (see `02`)
Reproduce: from `source/`, run `sh scripts/evidence/week07.sh`

## Completion statement

**Implemented behaviour.**
* `internal/storage`: ValidateName, Put, Open, Snapshot and Recover.
* The node has one store per data directory, used for uploads, downloads,
  REST `GET /v1/files` and gRPC `ListFiles`.
* `file.added` is published only after a successful commit.

**Integration with earlier weeks.** The Week 6 bus now receives the event from
the storage commit. The CW1 gRPC service reads the store through an adapter, so
REST and gRPC cannot disagree.

**Known incomplete behaviour.**
* Recover exists, but the node only calls it at startup from Week 8.
* Plaintext loopback until Week 9.

**Main design choice.** A coarse RWMutex held only for the commit
(rename plus map update) and while copying a read. Streaming and hashing happen
outside the lock. `Open` returns a verified in-memory copy, so a read is one
version and never blocks a later rename (needed on Windows).

**One failure case.** A corrupted replacement upload gets 422
`integrity_mismatch`. The previous bytes are still served, only the committed
file is in the directory, and no event was published (`04`).

## Evidence inventory

| File | Requirement | Result |
|---|---|---|
| `01-tests.txt` | 7.2-7.6 (CW2-AT2) | **Pass**, 0 FAIL. Supplied contract tests (names, round trip, rejected-write preservation, cancellation, missing file, same-name concurrency, recovery). My tests: short, extra, corrupt, reader-error, cancelled-mid-stream, oversize, bad digests, traversal (each checks the directory as well as the error); zero-byte file with its real digest; 4 writers and 4 readers where every read must be one complete written version with matching size and digest; cancellation does not hold the lock; recovery removes temp files and skips symlinks, dirs and unsafe names; on-disk corruption detected. Application tests via the real HTTP route: one valid and four invalid uploads give exactly one event; REST, gRPC and the directory agree. |
| `02-race-windows.txt` | 7.7 race | **Blocked**: `cgo: C compiler "gcc" not found`. A toolchain limitation, not an implementation result. Repeated under Linux in the Docker test targets (Week 8). |
| `05-race-linux.txt` | 7.7 race (added after the checkpoint) | **No data race reported.** `internal/storage` passes every run, including the concurrency tests x20. Two `internal/app` tests hit the Week 8 test-harness shutdown flake; with only that one-line test-helper fix applied to the `week07` export, `go test -race -count=10 ./internal/app` passes. |
| `03-regression.txt` | RT0 and AT1 | **Pass**: `go test ./...` and both acceptance suites |
| `04-live-storage.txt`, `04-node-a.log` | 7.8 live | **Pass**: positive write then read (17 bytes, sha256 `62f1…9c06`); rejected names `../escape.txt` and `NUL.txt` (400); integrity failure (422) with the original bytes still served; oversize (413, limit 1024); catalogue and directory contain only `reading.txt`; one `file.added` |

## Lock scope, temp files, event timing, restart

See `source/docs/api-and-protocols.md#week-7-verified-file-storage`.
Atomic visibility was tested on **Windows 11 (NTFS)** in this evidence. The
Linux (ext4/overlay in Docker) run is in Week 8. Race testing, atomic visibility
and crash durability are separate claims. None of them is proven for all
executions by these runs.
