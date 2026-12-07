# CW2 runbook

Everything here runs from a fresh copy of this submission. Commands are shown
for a POSIX shell (Git Bash on Windows works); PowerShell equivalents are
noted where they differ. Only synthetic data is used.

## 0. Prerequisites

| Tool | Version used for the evidence | Notes |
|---|---|---|
| Go | 1.27.1 (host), 1.27.3 (image) | module directive `go 1.23.0` is source compatibility only |
| Docker Desktop / Engine | see `evidence/final/00-environment.txt` | Linux containers |
| Docker Compose | v2 | |
| curl | any | Windows Schannel curl needs `--ssl-no-revoke` for the lab CA (no CRL); never `-k` |

Images default to the official Go and Debian images through
`public.ecr.aws/docker/library/...` (Docker Hub was blocked on the
development network). Override them in `.env` (copy `.env.example`).

## 1. Build and test (from `source/`)

```sh
cd source
go mod verify
go build ./...
go vet ./...
go test ./... -count=1 -timeout 60s
go test -tags acceptance ./... -count=1 -timeout 60s
cd ..
docker build --target test .        # go test -race ./... in Linux (needs cgo)
docker build --target acceptance .  # go test -race -tags acceptance ./...
```

On Windows without gcc, `go test -race` fails before running anything. That is
not a race result; use the Docker targets.

## 2. CW1 regression mode (plaintext, loopback, two nodes)

```sh
cd source
sh scripts/run-node-a.sh     # PowerShell: ./scripts/run-node-a.ps1
sh scripts/run-node-b.sh     # second terminal
curl http://127.0.0.1:8081/healthz
go run ./cmd/ipcclient -network tcp -target 127.0.0.1:7002 -text hello
```

This mode has **no security** and is for regression only (`SECURITY_MODE=off`).

## 3. Plaintext three-node Compose lab (Week 8)

```sh
docker compose up --build -d
docker compose ps
curl http://127.0.0.1:8081/healthz      # node-a; 8082 node-b; 8083 node-c
docker compose down                     # keeps volumes; `down -v` deletes lab data
```

## 4. Secure three-node deployment (final system)

Never run it together with section 3. Run `docker compose down` first.

```sh
# 4.1 lab credentials (once; refuses to overwrite; never commit or zip ./secrets)
cd source && go run ./cmd/devcert -out ../secrets && cd ..

# 4.2 start
docker compose -f compose.secure.yaml up --build -d
docker compose -f compose.secure.yaml ps          # three (healthy)

# 4.3 tokens (max 15 min; keep them in variables, never in files or evidence)
# Signed ES256 on the host; the nodes hold only token-signing.pub.
R=$(cd source && go run ./cmd/devtoken -key ../secrets/token-signing.key -role reader -ttl 10m)
W=$(cd source && go run ./cmd/devtoken -key ../secrets/token-signing.key -role writer -ttl 10m)
CURL="curl -sS --ssl-no-revoke --cacert secrets/ca.crt"   # drop --ssl-no-revoke off Windows

# 4.4 membership, upload, verified transfer
$CURL -H "Authorization: Bearer $R" https://localhost:8441/v1/membership
printf 'demo\n' > demo.txt
$CURL -H "Authorization: Bearer $W" -H "X-Content-SHA256: $(sha256sum demo.txt | cut -d' ' -f1)" \
      -X PUT --data-binary @demo.txt https://localhost:8441/v1/files/demo.txt
sleep 6
$CURL -H "Authorization: Bearer $R" https://localhost:8443/v1/files/demo.txt     # node-c has it
$CURL -H "Authorization: Bearer $R" https://localhost:8442/v1/sync               # version, writer, sha256

# 4.5 delete (writer): a versioned tombstone that reaches every node
$CURL -w '%{http_code}\n' -H "Authorization: Bearer $W" -X DELETE https://localhost:8442/v1/files/demo.txt   # 204
sleep 6
$CURL -H "Authorization: Bearer $R" https://localhost:8443/v1/files/demo.txt     # 404 on node-c too

# 4.6 revoke node-c's certificate: node-a and node-b refuse it within ~2 s
openssl x509 -in secrets/node-c/server.crt -noout -serial >> secrets/revoked.txt
docker compose -f compose.secure.yaml logs node-a | grep -E 'revocation|certificate revoked' | tail -3
# un-revoke: comment the line out (#serial=...) rather than deleting it; Docker
# Desktop can serve a shrunk bind-mounted file late (the node then keeps its
# last good list). Restore the original file only while the nodes are stopped.

# 4.7 stop
docker compose -f compose.secure.yaml down        # `down -v` resets lab data
```

| Node | API (host) | Peer listeners (private bridge only) |
|---|---|---|
| node-a | https://localhost:8441 | node-a:9443 gRPC, node-a:9444 peer HTTPS |
| node-b | https://localhost:8442 | node-b:9443, node-b:9444 |
| node-c | https://localhost:8443 | node-c:9443, node-c:9444 |

## 5. Reproduce the evidence

From the submission root, with a clean working tree and `secrets/` present:

```sh
sh source/scripts/evidence/final.sh     # evidence/final/ (RT0, AT1-AT7)
sh source/scripts/evidence/week10.sh    # one week's checkpoint flow
sh source/scripts/evidence/slow-consumer.sh  # live slow subscriber (evidence/final/live-events/)
sh source/scripts/evidence/peer-attacks.sh   # live attacks on the peer listener (live-security/07)
sh source/scripts/evidence/race-linux-tag.sh week06 "./internal/events ./internal/app"   # Linux -race at a tag
sh source/scripts/evidence/race-linux-harnessfix.sh week06   # same tag, Week 8 test-helper fix only
```

The weekly scripts `week06.sh` and `week07.sh` run from `source/`. The others
run from the submission root.

Viva demo of the slow subscriber by hand (PowerShell):

```powershell
$env:DEMO_SLOW_CONSUMER='2s'; docker compose -f compose.secure.yaml up --build -d
```

Then upload 100 or more files to node-a and read `/v1/events`.
Remove the variable (`Remove-Item Env:DEMO_SLOW_CONSUMER`) for normal runs.

Lab node certificates last 48 hours. If they have expired, generate a new set
with `devcert` into a new directory (it refuses to overwrite) and update the
`secrets:` paths, or move the old `secrets/` aside first.

## 6. Troubleshooting

| Symptom | Cause / action |
|---|---|
| `configuration: SECURITY_MODE=required but ... not set` | a secret path or variable is missing; nothing listened |
| `certificate identity "node-a" does not match NODE_ID` | wrong certificate mounted for that service |
| `state: ... refusing to restart at incarnation 1` | `/data/state/identity.json` was deleted; restore it or reset the volume with `down -v` |
| curl `(60) schannel: revocation status is unknown` | Windows curl: add `--ssl-no-revoke` (chain + hostname still verified) |
| `/v1/remote-files` 504 `peer_timeout` | peer stopped or unreachable; bounded by `NODE_TIMEOUT` |
| `revocation reload failed, keeping the previous list` | `secrets/revoked.txt` was shortened while mounted (Docker Desktop); comment lines out instead, or restart the nodes |
| `this node's own certificate: certificate revoked` at startup | the node's serial is in `revoked.txt`; remove it while the node is stopped, or issue a new certificate |
| 401 with a token from `secrets/jwt.key` | the secure deployment accepts ES256 only; use `-key ../secrets/token-signing.key` |
| devcert `refusing to overwrite` | choose a new directory and update the `secrets:` paths in `compose.secure.yaml` |
