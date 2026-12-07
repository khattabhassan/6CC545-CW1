# Week 09 checkpoint evidence: secure transport, tokens and peer identity

Student number: 100854079
Immutable tag: `week09`
Code commit under test: `c96966c910340bd28b0b07d3f20b3f926e0e200d` (each output's header).
Environment: Windows 11 amd64 host, go1.27.1; go1.27.3 linux/amd64 in the image; Docker Desktop.
Reproduce: from the submission root, run `cd source && go run ./cmd/devcert -out ../secrets && cd ..`,
then `sh source/scripts/evidence/week09.sh`.

No token or private key appears in these files. Request lines show
`Bearer <token>` and label the role. Certificates are shown by public fields only.

## Files

| File | Shows |
|---|---|
| `01-credentials.txt` | `secrets/` ignored by Git, untracked, excluded from the image; CA and node SANs (DNS + URI identity), EKUs, validity (CA 7 d, nodes 48 h) |
| `02-tests.txt` | security contract tests and the Week 9 integration tests (verbose); full suite; `go mod verify`; `-race` in Linux |
| `03-secure-up.txt` | `compose.secure.yaml` build and start, three healthy nodes (healthcheck over verified TLS); only 8443 published |
| `04-api-authz.txt` | public `/healthz`; plain HTTP rejected; untrusted client refused; 401 for missing/malformed/expired/wrong-aud/wrong-iss tokens and unknown routes; reader 200 vs reader PUT 403; writer PUT 201; log lines with reason categories only |
| `05-peer-mtls.txt` | Week 6 event A→B over mTLS; gRPC metadata over mTLS in both directions; the real peer endpoint refusing a client without a certificate (`tls: certificate required`) and logging it; 9444 not reachable from the host; zero JWT/PRIVATE KEY strings in logs |
| `06-failures-and-shutdown.txt` | node-b stopped: A healthy, remote call 504 within `NODE_TIMEOUT`, recovered after restart; startup refused for a missing JWT key, for TCP enabled, and for a certificate whose identity ≠ `NODE_ID` |

## Completion statement

**Implemented behaviour.**
* The HTTPS client API requires a JWT for every route except `/healthz`:
  reader for GET/HEAD, writer for everything else.
* gRPC uses mutual TLS. `requester_id` is bound to the certificate's URI
  identity, and the client checks the server's identity.
* A private mTLS peer listener carries events (origin bound to the
  certificate) and read-only verified file content.
* Startup fails closed on incomplete or inconsistent material.
* Plaintext TCP/UDP are refused in secure mode.

**Integration with earlier weeks.**
* Week 6 notifications now travel over mTLS.
* Week 7 storage is behind JWT roles and is served to peers on 9444.
* The Week 8 container configuration is extended. The plaintext
  `compose.yaml` stays for regression and is never combined with the secure
  file.

**Main design choice.** The API policy wraps the whole mux, so unknown routes
are protected too. The peer identity is checked after the handshake, because
every lab certificate also lists `localhost`, so hostname verification alone
cannot tell nodes apart.

**Known limitations** (see `source/docs/threat-model.md`):
* The HS256 key is shared by all verifiers (R1). Closed later, at the final
  stage: nodes now hold only an ES256 public key
  (`evidence/final/live-security/03-secure-up.txt`, `04-api-authz.txt`).
* There is no revocation (R2). Windows `curl`/Schannel therefore needs
  `--ssl-no-revoke`, which skips only that lookup.
* Peer authorisation is coarse (R3).
* On the Windows host the `secrets/` modes show as 644 because NTFS ACLs, not
  Unix modes, protect the user profile directory.
