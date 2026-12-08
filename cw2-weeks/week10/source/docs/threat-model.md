# Week 9 threat model and trust matrix

Scope: the three-node lab started with `compose.secure.yaml` and
`SECURITY_MODE=required`. The plaintext `compose.yaml` and
`SECURITY_MODE=off` are a closed loopback/regression lab only. They make no
security claim.

## Assets

| Asset | Where | Why it matters |
|---|---|---|
| Stored file content and its SHA-256 | each node's `/data` volume | integrity and confidentiality of user files |
| Catalogue metadata | same store, via REST and gRPC | wrong metadata leads peers to fetch or trust the wrong data |
| Node private keys (`server.key`) | host `secrets/node-*/`, mounted read-only as a Docker secret | whoever holds one can act as that node |
| CA private key (`ca.key`) | host `secrets/` only, 0600, **never mounted** | can enrol any identity |
| JWT HS256 key (`jwt.key`) | host `secrets/`, mounted in every node | verifies tokens **and can mint them** (see R1) |
| Bearer tokens | client memory, request headers | grant reader/writer access for at most 15 min |

## Trust boundaries

1. **Host → client API** (`127.0.0.1:8441-8443` → container `:8443`). This
   is the only published port. Callers are untrusted until a JWT is verified.
2. **Container ↔ container** on the private `peers` bridge (`:9443`
   gRPC, `:9444` peer HTTPS). Only callers with a lab-CA certificate get
   past the TLS handshake.
3. **Host filesystem → container**: Docker secrets (read-only) and one
   named volume per node. No node can see another node's volume.
4. **Process → image**: non-root uid 65532, read-only root, writable `/data` and
   `/tmp` only. `.dockerignore` excludes `secrets/` and `*.key`.

## Roles

| Principal | Authenticated by | May |
|---|---|---|
| anonymous | none | `GET /healthz` only |
| `reader` | JWT (HS256, `iss=cw2-lab`, `aud=cw2-api`, `exp`+`nbf` required, `sub` non-empty) | GET/HEAD any client API route |
| `writer` | same JWT, `role=writer` | everything `reader` may do, plus PUT/POST |
| peer node `node-x` | mTLS certificate chained to the lab CA with URI SAN `spiffe://cw2.local/node-x` | gRPC `ListFiles` as itself only; post events whose origin is itself; GET verified file content |

## Trust matrix (what each listener accepts)

| Listener | Plaintext | TLS, no client cert | TLS + JWT | mTLS, wrong CA | mTLS, no URI identity | mTLS, enrolled peer |
|---|---|---|---|---|---|---|
| API `:8443` `/healthz` | no data (400) | 200 | 200 | n/a | n/a | n/a |
| API `:8443` other routes | no data (400) | 401 | reader: GET; writer: all; bad/expired/wrong aud or iss: 401; reader writing: 403 | n/a | n/a | n/a (a certificate is not a token) |
| gRPC `:9443` | handshake fails | handshake fails | handshake fails (tokens not used) | handshake fails | `Unauthenticated` | `requester_id` must equal identity, else `PermissionDenied` |
| peer HTTPS `:9444` | handshake fails | handshake fails (`certificate required`) | handshake fails | handshake fails | 401 | events: origin must equal identity, else 403; files: GET only |
| CW1 TCP/UDP | **disabled**: the node refuses to start if `TCP_ADDR`/`UDP_ADDR` is set | | | | | |

Each cell is covered by a test in `internal/app/secure_integration_test.go`,
`internal/security/*_test.go` or `internal/config/config_env_test.go`. The
live rows are in `evidence/week09/04-*.txt` and `05-*.txt`.

## Threats and controls

| Threat | Control | Where |
|---|---|---|
| Eavesdropping or tampering on any link | TLS 1.2+ on every listener; no plaintext route to data in secure mode | `security.ServerTLS`, `app.Run`, `servePeerHTTP`, gRPC `grpc.Creds` |
| Client forges a role or identity | HS256 only (algorithm allow-list), key chosen by the server, iss/aud/exp/nbf required, zero leeway, input bounded to 8 KiB before parsing | `security.TokenValidator` |
| `alg=none` / RS-HS confusion | `jwt.WithValidMethods([]string{"HS256"})` | idem |
| Reader escalates to writing | role policy per method; unknown routes default to protected | `protectAPI` |
| Rogue container joins the peer network | `RequireAndVerifyClientCert` against the lab CA only | `ServerTLS(..., true)` |
| Enrolled node impersonates another node | URI identity from the **verified** chain; gRPC `requester_id` and event origin are bound to it | `PeerIdentity`, `RequirePeerIdentity`, `BindRequester`, `/v1/peer/events` |
| Client talks to the wrong node (DNS/registry poisoning; every cert lists `localhost`) | after the handshake the client checks the server's URI identity equals the expected peer ID and the reply's `node_id` | `rpcfiles.FetchSecure`, `expectPeer` |
| Node started with someone else's certificate | startup verifies its own chain and requires identity == `NODE_ID` | `loadSecurity` |
| Misconfiguration silently downgrades to plaintext | `SECURITY_MODE=required` with any missing setting, or with TCP/UDP enabled, stops startup before any listener opens | `config.validateSecurity`, `loadSecurity` |
| Secrets leak through logs or evidence | tokens never logged (only a reason category); keys never printed; evidence redacts tokens | `security.Require`, `scripts/evidence/week09.sh` |
| Secrets committed or baked into the image | `/secrets/`, `**/*.key` in `.gitignore`; `secrets`, `**/*.key`, `**/*.pem` in `.dockerignore` | repo root |
| Resource exhaustion by large headers or bodies | bearer ≤ 8 KiB; event body ≤ 16 KiB; file size bound (Week 7); server read/write timeouts | `security`, `peerMux`, `storage` |

## Week 10 additions

| Threat | Control | Where |
|---|---|---|
| A node announces itself as another node | `announcement.id` must equal the certificate URI identity (403) | `membership.Table.Accept`, `gossiper.handleAnnounce` |
| Replay of a captured old announcement revives a dead peer | durable (incarnation, sequence) watermarks, kept after expiry and across restarts; own incarnation bumped durably before announcing | `membership`, `nodestate.go` |
| Hearsay membership (A claims C exists at an address) | third-party addresses are only candidates until a direct mTLS exchange with that identity | `gossiper.addCandidates` |
| Gossip floods or oversized lists | 64 KiB body, 32 candidates, 128 members, allow-list | `gossip.go` |
| An arbitrary URL triggers a fetch | transfer URLs come only from authenticated live members; https only, exact host, no redirects, client pinned to the member's identity | `transfer.Fetch`, `syncer.clientFor` |
| A peer serves bytes that differ from its catalogue | size + SHA-256 verified inside `Store.Put` before commit; the old version stays | `transfer`, `storage` |
| Inconsistent records (same writer/version, different content) | quarantined and reported, never resolved by hash | `syncstate`, `versionBook.quarantine` |
| Stale proposal overwrites a newer write | per-name ownership held through fetch and version update, with a re-check under the lock | `syncer.apply`, `versionedStore` |

Still out of scope: Byzantine behaviour by an enrolled node. It can advertise
a higher version and win every conflict. Authentication tells us *who* wrote
a record, not whether its content is honest.

## Residual risks and limitations (stated, not solved)

* **R1 Shared HS256 key.** Every node holds `jwt.key`, so a compromised
  node can mint writer tokens for every node. Asymmetric signing (an issuer
  with a private key; verifiers with only the public key) would separate
  these privileges. It is optional in the brief and not done here.
* **R2 No revocation.** There is no CRL/OCSP for the lab CA. A stolen
  node key stays valid until the certificate expires (48 h; CA 7 days). Tokens
  cannot be revoked and live at most 15 min (`devtoken` limit). Windows
  `curl` (Schannel) must therefore use `--ssl-no-revoke`, which skips only
  this missing check.
* **R3 Peer authorisation is coarse.** Any enrolled node may read metadata and
  file content from any other. The lab has no per-file ACLs.
* **R4 devtoken is not a login service.** Anyone with `jwt.key` on the host
  can issue tokens. This is acceptable only in a closed teaching lab.
* **R5 Secrets inside containers.** Node keys are readable by the
  process (uid 65532) in its secret mount. Host protection relies on the
  private `secrets/` directory (0700 on Unix; the user profile ACL on
  Windows).
* **R6 Plaintext lab still exists.** `compose.yaml` (Week 8) and
  `SECURITY_MODE=off` keep the CW1 regression behaviour. They must never
  carry real data. The two Compose files are never combined.
