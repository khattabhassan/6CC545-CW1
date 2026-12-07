# Components and deployment (Week 8)

## Components per node

Built **once per node** in `app.Wire` / `app.Run`, and shared by reference:

* `storage.Store`: one per `DATA_DIR`; `Recover` runs before any listener.
* `eventHub` (one `events.Bus`, a counter and a logger consumer, forwarders).
* `state.Registry` (CW1 peers, seeded from `PEER_SEEDS`).
* the HTTP server (`/healthz`, `/v1/files…`, `/v1/events`, CW1 routes), the gRPC
  server (`FileService` reading the store), and the TCP/UDP listeners.

**Created per request:** the request context, decoded values, `Store.Put`'s
temp file, `Open`'s detached copy, and outbound gRPC client connections
(`rpcfiles.Fetch` dials and closes per call).

```
            host 127.0.0.1:8081/8082/8083 (loopback publication only)
                 |                 |                 |
         +-------v------+  +-------v------+  +-------v------+
         | node-a       |  | node-b       |  | node-c       |
         | HTTP :8080   |  | HTTP :8080   |  | HTTP :8080   |
         | gRPC :9090   |<-+->gRPC :9090  |<-+->gRPC :9090  |   "peers" bridge network,
         | TCP  :7000 --+--+->TCP :7000 --+--+->TCP :7000   |   Docker DNS: node-a/b/c
         | Store /data  |  | Store /data  |  | Store /data  |
         +------+-------+  +------+-------+  +------+-------+
                |                 |                 |
            volume data-a     volume data-b     volume data-c   (never shared)
```

There is no central coordinator. Every node runs the same image with different
environment values. Docker DNS only resolves service names; it is not
membership or gossip. Week 10 adds authenticated membership.

## Readiness and `/healthz`

`/healthz` answers `{"node_id":…, "status":"ok"}` once **this node** is ready to
serve. The HTTP listener opens only after configuration validation, storage
recovery and wiring have succeeded. `/healthz` does **not** check peers, gRPC,
event forwarding or file transfer: peer failure is expected behaviour and must
not make a healthy node look unhealthy. Diagnostics are separate
(`/v1/events`, `/v1/files`). Compose uses `/app/probe` against `/healthz`.

## Shutdown

`docker compose stop` sends SIGTERM. `cmd/node` cancels the root context on
SIGINT or SIGTERM. `app.Run` stops accepting HTTP (`Shutdown` with a fresh
`NODE_TIMEOUT` context, then `Close`), then the gRPC server (graceful, forced
after the timeout), the TCP/UDP listeners, the event bus and its consumers, all
joined with WaitGroups. Compose waits up to 10 s (`stop_grace_period`) before
SIGKILL. Library code never calls `os.Exit`.

## Volumes and permissions

The runtime image runs as UID 65532 (non-root) with a read-only root
filesystem. `/data` is created in the image and owned by 65532, so a new named
volume mounted there inherits that ownership. No root and no host bind mount are
needed. `/tmp` is a tmpfs. `docker compose down` keeps the volumes;
`docker compose down -v` is the separate, **destructive** reset.

## Runbook (from the submission root)

```sh
docker compose config --quiet          # structure only; does not print values
docker compose build
docker compose up -d
docker compose ps
curl http://127.0.0.1:8081/healthz      # node-a; 8082 node-b; 8083 node-c
docker compose stop node-b && docker compose start node-b
docker compose logs --no-color
docker compose down                     # keeps volumes;  down -v deletes data
docker build --target test .            # race-enabled regression tests (Linux)
docker build --target acceptance .      # race-enabled acceptance tests
```

Base images come from `public.ecr.aws/docker/library/…`, the AWS mirror of the
Docker Official Images (Docker Hub is blocked on the development network).
Override `GO_IMAGE`/`RUNTIME_IMAGE` in `.env`.


## Week 9: secure deployment (`compose.secure.yaml`)

A standalone file. Never combine it with `compose.yaml`; stop one before
starting the other. Separate project (`cw2-secure`) and volumes.

```sh
cd source && go run ./cmd/devcert -out ../secrets && cd ..   # once; refuses to overwrite
docker compose down                                         # stop the plaintext lab
docker compose -f compose.secure.yaml up --build -d
curl --cacert secrets/ca.crt https://localhost:8441/healthz  # Windows curl: add --ssl-no-revoke
TOKEN=$(cd source && go run ./cmd/devtoken -key ../secrets/token-signing.key -role reader -ttl 5m)
curl --cacert secrets/ca.crt -H "Authorization: Bearer $TOKEN" https://localhost:8441/v1/files
docker compose -f compose.secure.yaml down
```

| Port | Published | Purpose | Authentication |
|---|---|---|---|
| 8443 | `127.0.0.1:8441/8442/8443` | client API | TLS + JWT |
| 9443 | no | gRPC metadata | mutual TLS + identity binding |
| 9444 | no | peer events and file content | mutual TLS + identity |

### Final deployment diagram (Weeks 9 and 10)

```
  host (developer / marker)                 curl --cacert secrets/ca.crt + JWT
       |                  |                  |
  127.0.0.1:8441     127.0.0.1:8442     127.0.0.1:8443    <- the only published ports
       |                  |                  |
+------v---------+ +------v---------+ +------v---------+
| node-a         | | node-b         | | node-c         |   same image, user 65532,
| 8443 HTTPS API | | 8443 HTTPS API | | 8443 HTTPS API |   read-only root, tmpfs /tmp
|  TLS + JWT     | |  TLS + JWT     | |  TLS + JWT     |
| 9443 gRPC mTLS | | 9443 gRPC mTLS | | 9443 gRPC mTLS |
| 9444 peer mTLS | | 9444 peer mTLS | | 9444 peer mTLS |
|  events        | |  events        | |  events        |
|  gossip        | |  gossip        | |  gossip        |
|  catalog/files | |  catalog/files | |  catalog/files |
| event bus      | | event bus      | | event bus      |
| store /data    | | store /data    | | store /data    |
+---+---------+--+ +---+---------+--+ +---+---------+--+
    |         |        |         |        |         |
    |  ===== private "peers" bridge (9443, 9444 only, mTLS both ways) =====
    |                  |                  |
 volume data-a     volume data-b     volume data-c          (never shared)
 files/ + state/   files/ + state/   files/ + state/        (state = incarnation,
                                                             watermarks, versions)

 /run/secrets (read-only, per node): ca.crt, jwt.pub (ES256 public key),
 revoked.txt (re-read every 2 s), own server.crt/.key.
 The CA private key and the token signing key stay on the host, never mounted.

 Bootstrap seeds only (a ring): node-a -> node-b -> node-c -> node-a.
 After the first gossip rounds every node knows both others, authenticated by
 certificate identity and ALLOWED_PEERS. There is no coordinator or leader.
```

Data paths across the bridge:

* **Events:** `file.added` on one node's bus -> forwarder -> `POST /v1/peer/events`
  (9444, mTLS) -> the peer's bus as `peer.file.added`.
* **Membership:** every `GOSSIP_INTERVAL` each node sends its membership view (over mTLS) to
  `POST /v1/peer/announce`; a member not heard from for `PEER_TTL` expires.
* **Sync:** every `SYNC_INTERVAL` (or at once after a notice) a bounded worker
  pool reads each peer's `/v1/peer/catalog`, fetches newer versions with an
  identity-pinned client, checks size and SHA-256, then commits by rename.
* **Metadata:** `/v1/remote-files` asks a peer over gRPC 9443 (mTLS; the
  requester ID must match the client certificate).

Secrets are Docker file secrets mounted read-only at `/run/secrets/`. The CA
private key is never mounted. The healthcheck is
`/app/probe -url https://localhost:8443/healthz -ca /run/secrets/ca.crt`
(verified TLS, no `-k`).

Rotation: run `devcert` into a **new** directory, point the `secrets:` paths at
it, and recreate the containers. Tokens expire within 15 minutes.
