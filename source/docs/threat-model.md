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
| Token signing key (`token-signing.key`, ES256 P-256) | host `secrets/` only, 0600, **never mounted** | can mint reader/writer tokens |
| Token public key (`token-signing.pub`) | mounted in every node as `jwt.pub` | verifies tokens only; cannot mint them (R1 closed) |
| Revocation list (`revoked.txt`) | host `secrets/`, bind-mounted read-only in every node | a serial listed here is refused by every node within about 2 s |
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
| `reader` | JWT (ES256 in the secure deployment; HS256 only in the Week 9 teaching mode; `iss=cw2-lab`, `aud=cw2-api`, `exp`+`nbf` required, `sub` non-empty) | GET/HEAD any client API route |
| `writer` | same JWT, `role=writer` | everything `reader` may do, plus PUT/POST/DELETE |
| peer node `node-x` | mTLS certificate chained to the lab CA with URI SAN `spiffe://cw2.local/node-x`, serial not in `revoked.txt` | gRPC `ListFiles` as itself only; post events whose origin is itself; GET verified file content |

## Trust matrix (what each listener accepts)

| Listener | Plaintext | TLS, no client cert | TLS + JWT | mTLS, wrong CA | mTLS, no URI identity | mTLS, enrolled peer |
|---|---|---|---|---|---|---|
| API `:8443` `/healthz` | no data (400) | 200 | 200 | n/a | n/a | n/a |
| API `:8443` other routes | no data (400) | 401 | reader: GET; writer: all; bad/expired/wrong aud or iss: 401; reader writing: 403 | n/a | n/a | n/a (a certificate is not a token) |
| gRPC `:9443` | handshake fails | handshake fails | handshake fails (tokens not used) | handshake fails | `Unauthenticated` | `requester_id` must equal identity, else `PermissionDenied` |
| peer HTTPS `:9444` | handshake fails | handshake fails (`certificate required`) | handshake fails | handshake fails | 401 | events: origin must equal identity, else 403; files: GET only |
| CW1 TCP/UDP | **disabled**: the node refuses to start if `TCP_ADDR`/`UDP_ADDR` is set | | | | | |

A peer whose certificate serial is in `REVOKED_FILE` is refused like the
"wrong CA" column on `:9443` and `:9444`: in the handshake, or with 403
`certificate_revoked` / `PermissionDenied` on a connection opened before the
list changed (`internal/app/revocation_integration_test.go`).

Each cell is covered by a test in `internal/app/secure_integration_test.go`,
`internal/security/*_test.go` or `internal/config/config_env_test.go`. The
live rows are in `evidence/week09/04-*.txt` and `05-*.txt`.

## Threats and controls

| Threat | Control | Where |
|---|---|---|
| Eavesdropping or tampering on any link | TLS 1.2+ on every listener; no plaintext route to data in secure mode | `security.ServerTLS`, `app.Run`, `servePeerHTTP`, gRPC `grpc.Creds` |
| Client forges a role or identity | one algorithm per node (ES256 with only the public key, or HS256 in teaching mode), key chosen by the server, iss/aud/exp/nbf required, zero leeway, input bounded to 8 KiB before parsing | `security.TokenValidator` |
| `alg=none` / algorithm confusion (an HS256 token "signed" with the public key) | `jwt.WithValidMethods` holds exactly the one configured algorithm; the key function returns only that key type | idem; `TestES256ValidatorNeedsNoSecret` |
| A compromised node mints writer tokens | nodes hold only the ES256 public key; the private key never leaves the host | `compose.secure.yaml`, `loadSecurity` |
| A stolen node key keeps working | serial listed in `REVOKED_FILE`: refused in every TLS handshake (`VerifyConnection`, also on resumed sessions), on each peer HTTP request and each gRPC call; the file is re-read every 2 s and open idle connections are closed; a node refuses to start with its own certificate revoked | `security.RevocationList`, `requirePeer`, `rejectRevoked`, `watchRevocations` |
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
| A concurrent write is silently lost | an equal-version loser's bytes are kept as `<name>.conflict-<writer>`, a normal versioned file that replicates everywhere | `syncer.apply`, `conflictName` |
| A deleted file comes back from a peer that missed the delete | deletion is a versioned tombstone (`deleted`, size 0, empty-input SHA-256) that outranks every older version; a crash between tombstone and removal is finished by `repair` | `versionedStore.Delete`, `applyLocked`, `versionBook.repair` |
| A peer sends a malformed tombstone | `Validate` requires size 0 and the empty SHA-256; same (version, writer) with a different `deleted` flag is equivocation and is quarantined | `syncstate` |

Still out of scope: Byzantine behaviour by an enrolled node. It can advertise
a higher version and win every conflict. Authentication tells us *who* wrote
a record, not whether its content is honest.

## Residual risks and limitations (stated, not solved)

* **R1 Shared HS256 key: closed.** The secure deployment uses ES256. Only the
  host holds `token-signing.key`; each node gets `token-signing.pub` and can
  verify tokens but not create them. An HS256 token, or an ES256 token from
  any other key, gets 401 (live: `evidence/final/live-security/04-api-authz.txt`).
  HS256 remains only for the Week 9 teaching mode (`JWT_KEY_FILE`); setting
  both key files is a startup error.
* **R2 No revocation: mostly closed.** `REVOKED_FILE` lists revoked
  certificate serials. Every node re-reads it every 2 s and then refuses that
  certificate in the TLS handshake, per peer request and per gRPC call (live:
  `evidence/final/live-sync/04-conflicts.txt`). What remains: the list is a
  file the operator copies to each node, not a CRL/OCSP service, so a node
  that never receives the new file keeps trusting the old certificate. Tokens
  still cannot be revoked; they live at most 15 min. Windows `curl`
  (Schannel) still needs `--ssl-no-revoke`, because the lab CA publishes no
  CRL distribution point. On Docker Desktop a bind-mounted file that shrinks can be
  served late, so un-revoke by commenting the line out; while the file cannot
  be read, the node keeps its last good list (fail safe, logged).
* **R3 Peer authorisation is coarse.** Any enrolled node may read metadata and
  file content from any other. The lab has no per-file ACLs.
* **R4 devtoken is not a login service.** Anyone with `token-signing.key` on
  the host can issue tokens. This is acceptable only in a closed teaching lab.
* **R5 Secrets inside containers.** Node keys are readable by the
  process (uid 65532) in its secret mount. Host protection relies on the
  private `secrets/` directory (0700 on Unix; the user profile ACL on
  Windows).
* **R6 Plaintext lab still exists.** `compose.yaml` (Week 8) and
  `SECURITY_MODE=off` keep the CW1 regression behaviour. They must never
  carry real data. The two Compose files are never combined.
