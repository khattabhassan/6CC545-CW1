# CW1 weeks 1-5, fixed

Student number: 100854079

Each `weekNN/` folder is a complete, standalone Go module. It builds, passes
its own tests, and its node starts and serves that week's feature. In CW1,
weeks 2-5 were separate starter snapshots, Week 5 did not compile, and no node
could start. These folders replace those snapshots.

**How they were made.** The CW1 feedback asked for one cumulative tree, so the
weeks were merged one at a time into `source/` in week order. Each merge was
committed only after `go build`, `go vet` and `go test ./...` passed (see
`source/docs/implementation-log.md`, Entry 1). Each folder here is an export
of `source/` at the commit where that week was merged. A week therefore
includes every earlier week, as the module requires:

| Folder | Exported from | Adds |
|---|---|---|
| `week01/` | `final-cw1` (the Week 1 tree) | configuration, `/healthz`, node lifecycle |
| `week02/` | `71216e7` | REST `/v1/status` (GET/POST), bounded JSON, 400/405/415 |
| `week03/` | `ec6a141` | models, peer registry (201/409/400), file catalogue, `-seed` |
| `week04/` | `f4e9d57` | TCP/UDP framed messaging, `cmd/ipcclient`, `/v1/messages` |
| `week05/` | `35e6c7c` | gRPC `ListFiles` (generated bindings), `/v1/remote-files` (200/404/503) |

The old snapshot folders (`source/week02`-`week05` at `final-cw1`) are not
copied, because they are the broken versions.

Weeks 6-10 build on `week05/` and live in `../source/`. That is the final
system: it still passes the CW1 regression run RT0
(`../evidence/final/03-rt0-cw1-live.txt`).

## Evidence

`weekNN/EVIDENCE.txt` holds a recorded run for each week:
1. build, vet and the full test suite;
2. the real node started, with that week's feature exercised over the network
   (status codes and responses), then stopped.

Reproduce from the submission root:

```sh
sh cw1-weeks/run-evidence.sh
```

Or run any week by hand:

```sh
cd cw1-weeks/week05
go test ./...
go run ./cmd/node -id node-a -http 127.0.0.1:8081
```
