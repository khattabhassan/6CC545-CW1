# Week 08 checkpoint evidence: configuration and a three-node Compose deployment

Student number: [STUDENT NUMBER]
Immutable tag: `week08`
Code commit under test: `bbd393012c43f693e6aceb4a93564ee9870c37d5` (the outputs' header). The run used the evidence script as committed in `dabf46f`, which changes only the script's temp-file path.
Environment: Windows 11 amd64 with Docker Desktop (Linux containers),
go1.27.3 linux/amd64 inside the build image. Images come from
`public.ecr.aws/docker/library` because Docker Hub is blocked on this network.
Reproduce: from the submission root, run `sh source/scripts/evidence/week08.sh`.

## Files

| File | Shows |
|---|---|
| `01-environment.txt` | Docker, Compose and Go versions; `docker compose config` |
| `02-docker-test-targets.txt` | `go test -race ./...` and the acceptance target in Linux: all packages pass |
| `03-three-nodes.txt` | build, three healthy containers, three distinct `node_id`s, the real environment of node-b, base-image digests |
| `04-remote-persistence-isolation.txt` | real gRPC call A→B and B→A by service name; a verified upload to A only; B and C stay empty; restart of A recovers the file from its volume |
| `05-stop-restart.txt` | node-b stopped: A and C stay healthy; A→B fails within `NODE_TIMEOUT` (504 in 2.0 s); node-b restarted: the call succeeds again; clean `down` |
| `before-fix/` | the first, failing run, kept unedited (see below) |

## Completion statement

**Implemented behaviour.**
* Configuration follows flag > environment > default.
* `NODE_MODE=container` permits wildcard listeners, but advertised and dialled
  addresses must be single-label service names.
* Storage is recovered before readiness.
* SIGTERM gives a bounded stop.
* A multi-stage image runs as non-root (uid 65532) with a read-only root, a
  separate volume per node, and loopback-only host ports.

**Integration with earlier weeks.**
* The same `cmd/node` runs in every container.
* The Week 6 notification crosses containers by service name.
* Week 7 storage persists in each node's volume.
* The CW1 gRPC `ListFiles` serves that store to peers.

**Failure found and repaired (kept in `before-fix/`).**
1. The Linux `-race` run failed with `TestFailedReplacementKeepsOldVersionThroughRoute ... HTTP shutdown: context deadline exceeded`.
   The cause was an unused keep-alive connection in the test client
   (net/http treats StateNew connections as active for 5 s).
   The fix was in the test helper.
2. Every remote call returned an empty reply after 4 s. The cause was that
   grpc-go's DNS resolver waits for a `_grpc_config` TXT lookup, which Docker
   DNS never answered. Fixed with the `passthrough` resolver.
   Details are in `source/docs/implementation-log.md`, entry 4.

**Known incomplete behaviour.**
* All traffic is plaintext with no authentication (Week 9).
* Peer IDs are taken from seed DNS names and are not verified (Weeks 9-10).
* No file synchronisation yet: B and C stay empty by design (Week 10).
* The race detector cannot run on the Windows host (no gcc), so it runs only in
  the Linux image.
