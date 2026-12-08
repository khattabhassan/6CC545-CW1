# Node configuration contract (Week 8)

Precedence: **explicit command-line flag > environment variable > default**.
`config.ParseEnv` validates everything at startup. An invalid or missing value
stops the node with exit code 2 and a message naming the field. Nothing starts
half-configured.

| Flag | Environment | Default | Format and rule |
|---|---|---|---|
| `-id` | `NODE_ID` | `node-a` | 1-32 of `A-Z a-z 0-9 _ -`. The identity reported by `/healthz` and gRPC. |
| `-mode` | `NODE_MODE` | `local` | `local` or `container` (see below). |
| `-http` | `HTTP_ADDR` | `127.0.0.1:8081` | Listen address. |
| `-grpc` | `GRPC_ADDR` | empty (off) | Listen address. |
| `-tcp` / `-udp` | `TCP_ADDR` / `UDP_ADDR` | empty (off) | CW1 IPC listen addresses. |
| `-http-advertise` | `HTTP_ADVERTISE` | empty | URL others use, e.g. `http://node-a:8080`; never `0.0.0.0`. |
| `-grpc-advertise` | `GRPC_ADVERTISE` | empty | `host:port` others dial, e.g. `node-a:9090`. Required in container mode when gRPC is on. |
| `-peer-seeds` | `PEER_SEEDS` | empty | Comma list of up to 16 **candidate** peers: `node-b:9090` (gRPC, Week 8) or `https://node-b:9444` (peer HTTPS, Week 10). A seed is not an authenticated peer list. |
| `-event-peers` | `EVENT_PEERS` | empty | Comma list (up to 8) of peer TCP addresses for Week 6 notifications. |
| `-data-dir` | `DATA_DIR` | empty | Directory owned by this node only. Files live in `<DATA_DIR>/files`. Required in container mode. Empty in local mode means an ephemeral temp dir, deleted at exit. |
| `-max-file-bytes` | `MAX_FILE_BYTES` | 8388608 | 1 to 1 GiB. |
| `-import-dir` | `IMPORT_DIR` | empty | Synthetic files imported through the verified `Put` path at startup. |
| `-timeout` | `NODE_TIMEOUT` | `2s` | Per network operation, 0 < t <= 30s. Also the HTTP and gRPC shutdown bound. |
| `-seed` | none | | Rejected since Week 7 (metadata without content). |

## Modes

* **local** (default): the CW1 policy is unchanged. Every listen and peer address
  must be loopback (`127.0.0.1`, `[::1]`, `localhost`). Safe on a laptop.
* **container**: listeners may bind `0.0.0.0:port` *inside* the container.
  Advertised addresses, seeds and event peers must be a lab service name (a
  single lower-case DNS label like `node-b`) or loopback, with a port. IPs other
  than loopback and multi-label names are rejected. `DATA_DIR` is required.

**Listen vs advertised:** `HTTP_ADDR=0.0.0.0:8080` is where the process binds.
`HTTP_ADVERTISE=http://node-a:8080` is what other nodes use. `0.0.0.0` is never
reachable, so it is never advertised. **Host publication** (Compose `ports`) is
separate again: `127.0.0.1:8081:8080` exposes node-a's 8080 on the host's
loopback only.

## The three Compose nodes

| Value | node-a | node-b | node-c | Same or different |
|---|---|---|---|---|
| `NODE_ID` | node-a | node-b | node-c | different |
| `HTTP_ADDR` / `GRPC_ADDR` / `TCP_ADDR` | 0.0.0.0:8080 / :9090 / :7000 | same | same | same (each container has its own network namespace) |
| `HTTP_ADVERTISE` | http://node-a:8080 | http://node-b:8080 | http://node-c:8080 | different |
| `PEER_SEEDS` | node-b:9090,node-c:9090 | node-a:9090,node-c:9090 | node-a:9090,node-b:9090 | different |
| `DATA_DIR` | /data | /data | /data | same path, **different named volume** (`data-a`, `data-b`, `data-c`) |
| host port | 127.0.0.1:8081 | 127.0.0.1:8082 | 127.0.0.1:8083 | different |

All three use `/data` without sharing content, because each container mounts a
different named volume at that path. A shared volume would make files appear
everywhere without any transfer and would break the one-owner-per-root rule.
That is why it is forbidden.

## `.env`

`.env.example` (copy it to the git-ignored `.env`) selects the base images and
`APP_PACKAGE`. It contains no secrets. The default `APP_PACKAGE` is the real
`./cmd/node`. `./cmd/deploycheck` is the supplied setup probe only.
