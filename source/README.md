# 6CC545 distributed file-sharing node (CW1 foundation + CW2)

One Go module (`example.edu/6cc545/cw1`) in this `source/` folder. Every week's
work is merged into this single tree; there are no per-week snapshot folders.

## CW1 foundation (tag `final-cw1` = the CW1 submission, unchanged)

| Week | Package(s) | Feature |
|---|---|---|
| 1 | `internal/config`, `internal/httpapi/health.go`, `internal/app` | validated config, `/healthz`, lifecycle |
| 2 | `internal/httpapi/rest.go`, `internal/state/status.go` | bounded JSON decode, `/v1/status` |
| 3 | `internal/model`, `internal/state`, `internal/httpapi/peers.go` | models, registry, catalogue, `/v1/peers`, `/v1/files` |
| 4 | `internal/ipc`, `cmd/ipcclient` | framed TCP and bounded UDP messaging |
| 5 | `api/files/v1`, `internal/rpcfiles`, `internal/httpapi/remote.go` | gRPC `ListFiles`, `/v1/remote-files` |

The CW1 submission kept weeks 2-5 as separate starter snapshots. The commits
after `final-cw1` merge them here one week at a time (see `git log`).

## Build and test

```sh
go build ./...
go test ./... -count=1 -timeout 60s
go vet ./...
```

gRPC bindings (`api/files/v1/*.pb.go`) are generated and committed. To
regenerate them: `scripts/generate-buf.ps1` (or `.sh`). This uses `buf` as the
protobuf compiler, installed through the Go module proxy, with the pinned
plugins protoc-gen-go v1.36.6 and protoc-gen-go-grpc v1.5.1.

## Run two local nodes

PowerShell: `./scripts/run-node-a.ps1` and `./scripts/run-node-b.ps1`
(Bash: `sh scripts/run-node-a.sh`, `sh scripts/run-node-b.sh`). Loopback only.

## CW2 additions (tags `week06` ... `week10`, `final-cw2`)

| Week | Package(s) | Feature | Docs |
|---|---|---|---|
| 6 | `internal/events`, `internal/app/events.go` | bounded in-process event bus, two consumers, peer notifications | `docs/api-and-protocols.md` |
| 7 | `internal/storage`, `internal/httpapi/storage.go` | verified atomic file store, upload and download | idem |
| 8 | `internal/config`, `cmd/probe`, `../Dockerfile`, `../compose.yaml` | env configuration, three containers, restart recovery | `docs/configuration.md`, `docs/deployment.md` |
| 9 | `internal/security`, `internal/app/secure.go`, `cmd/devcert`, `cmd/devtoken`, `../compose.secure.yaml` | TLS API with JWT roles, mTLS gRPC and peer listener, identity binding | `docs/threat-model.md` |
| 10 | `internal/membership`, `internal/syncstate`, `internal/transfer`, `internal/app/{gossip,sync,versions,nodestate}.go` | authenticated gossip, versioned catalogue, verified anti-entropy sync | `docs/api-and-protocols.md` |

One process (`cmd/node`) runs all of it. The run modes, the commands and the
evidence reproduction are in `../RUNBOOK.md`. The decisions, problems and
AI-assistance statement are in `docs/implementation-log.md`.
