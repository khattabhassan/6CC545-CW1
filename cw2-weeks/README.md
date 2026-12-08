# CW2 weeks 6-10, one folder per week

Student number: 100854079

CW2 is one program built cumulatively: each week added a layer to the same
code. The finished system is in `../source/` (with `../compose.secure.yaml`).
These folders show the same code **as it stood at each weekly checkpoint**, in
order, so each week can be built, tested and run on its own.

Each `weekNN/` is an export of the Git tag `weekNN` (the whole repository at
that checkpoint, without its `evidence/` folder, which is in
`../evidence/weekNN/`). `weekNN/ORIGIN.txt` gives the exact commit.

| Folder | Tag | Adds | How it runs |
|---|---|---|---|
| `week06/` | `week06` | events: bounded subscriber queues, drop-newest slow subscriber, peer notifications over TCP | two local nodes |
| `week07/` | `week07` | verified storage: safe names, size and SHA-256 checked before an atomic commit, recovery | one local node with a data directory |
| `week08/` | `week08` | configuration from flags/env, Dockerfile, three-node Compose lab (`compose.yaml`) | `docker compose up` |
| `week09/` | `week09` | TLS everywhere, JWT reader/writer, mutual TLS between nodes (`compose.secure.yaml`) | `docker compose -f compose.secure.yaml up` |
| `week10/` | `week10` | authenticated membership (gossip), verified file transfer, deterministic conflicts | `docker compose -f compose.secure.yaml up` |

Changes against the tags: only `week06/` and `week07/` carry the one-line
test-helper fix that Week 8 made (`bbd3930`, see `ORIGIN.txt`). Without it
their test harness can fail with "HTTP shutdown: context deadline exceeded"
(implementation log, entry 4). The application code is as tagged. Later
improvements (ES256 tokens, revocation, deletes, conflict copies) are only in
`../source/`.

## Evidence

`weekNN/EVIDENCE.txt` holds one recorded run per week:
1. build, vet and every test (normal and `-tags acceptance`) on Windows;
2. every test again under the race detector in the Linux Go image;
3. the real system started, that week's feature used over the network, then
   stopped.

Reproduce from the submission root (Docker Desktop running):

```sh
sh cw2-weeks/run-evidence.sh
```

Weeks 9 and 10 need lab certificates. The script makes them with that week's
own `cmd/devcert` into `weekNN/secrets/`, which is git-ignored and never
included in the submission.

Run one week by hand, for example:

```sh
cd cw2-weeks/week07/source
go test ./...
go run ./cmd/node -id node-a -http 127.0.0.1:8081 -data-dir ./data
```
