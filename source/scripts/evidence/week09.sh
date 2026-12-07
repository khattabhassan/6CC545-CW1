#!/bin/sh
# Week 9 evidence: credentials hygiene, security tests, and a live secure
# three-node deployment (compose.secure.yaml).
# Usage (from the SUBMISSION ROOT, after `cd source && go run ./cmd/devcert -out ../secrets`):
#   sh source/scripts/evidence/week09.sh   -> evidence/week09/
# Tokens are minted into shell variables and NEVER written to the evidence:
# every request line shows "Bearer <reader>" or "Bearer <writer>" instead.
# Private keys are never printed; only public certificate fields are shown.
set -u
export MSYS_NO_PATHCONV=1
OUT=${OUT:-evidence/week09}; mkdir -p "$OUT"
F="-f compose.secure.yaml"
run() { echo "\$ $*"; "$@" 2>&1; echo "[exit $?]"; echo; }
hdr() { echo "commit: $(git rev-parse HEAD)"; echo "date:   $(date -u '+%Y-%m-%dT%H:%M:%SZ') (UTC)"; echo "cwd:    submission root"; echo; }
# Windows curl uses Schannel, which by default demands a revocation check
# that a closed-lab CA (no CRL/OCSP) cannot satisfy. --ssl-no-revoke skips
# ONLY that check; chain and hostname verification against --cacert remain.
CURL="curl -sS -m 10 --ssl-no-revoke --cacert secrets/ca.crt"
# req LABEL ARGS...: LABEL is what the evidence shows for the credential.
req() { label=$1; shift; echo "\$ curl $label $(echo "$*" | sed 's/Bearer [A-Za-z0-9._-]*/Bearer <token>/g')"; $CURL -w '\n[HTTP %{http_code}]\n' "$@" 2>&1; echo; }
tok() { (cd source && go run ./cmd/devtoken -key ../secrets/token-signing.key "$@"); }

[ -f secrets/ca.crt ] || { echo "run cmd/devcert first"; exit 1; }

{ hdr
  echo "# Credentials are ignored by Git and excluded from the image build context"
  run git check-ignore -v secrets/ca.crt secrets/node-a/server.key secrets/token-signing.key secrets/revoked.txt
  echo "\$ git ls-files | grep -E '\\.(key|pem|crt)\$|^secrets/' (expect nothing)"
  git ls-files | grep -E '\.(key|pem|crt)$|^secrets/' || echo "(none tracked)"; echo
  run grep -n secrets .dockerignore
  echo "# Public certificate fields only (no private keys)"
  for f in secrets/ca.crt secrets/node-a/server.crt secrets/node-b/server.crt; do
    run openssl x509 -in "$f" -noout -subject -issuer -dates -ext basicConstraints,subjectAltName,extendedKeyUsage
  done
  echo "\$ ls -l secrets (file names and modes only)"; ls -lR secrets | grep -v '^total'; echo
} > "$OUT/01-credentials.txt" 2>&1

{ hdr
  echo "# Security contract + extra tests (verbose), then the full suite (Windows host, no -race: no gcc)"
  run sh -c "cd source && go test -count=1 -v ./internal/security ./cmd/devcert 2>&1 | grep -E '^(=== RUN|--- |ok|FAIL|PASS)'"
  run sh -c "cd source && go test -count=1 -v -run 'Secure|PeerListener|SecurityMode' ./internal/app ./internal/config 2>&1 | grep -E '^(=== RUN|    --- |--- |ok|FAIL|PASS)'"
  run sh -c "cd source && go vet ./... && go test -count=1 ./... 2>&1 | grep -v 'no test files'"
  run sh -c "cd source && go mod verify"
  echo "# Race detector in the Linux build image"
  run sh -c "docker build --progress=plain --no-cache-filter test --target test . 2>&1 | grep -E 'go version|^#[0-9]+ [0-9.]+ (ok|FAIL|---|panic)|ERROR|WARNING: DATA RACE'"
} > "$OUT/02-tests.txt" 2>&1

docker compose down >/dev/null 2>&1   # the plaintext Week 8 lab must not run alongside
docker compose $F down -v >/dev/null 2>&1
{ hdr
  run docker compose $F build
  run docker compose $F up -d
  for i in $(seq 1 30); do n=$(docker compose $F ps --format '{{.Health}}' | grep -c '^healthy'); [ "$n" = 3 ] && break; sleep 2; done
  run docker compose $F ps --format 'table {{.Service}}\t{{.State}}\t{{.Status}}\t{{.Ports}}'
  echo "# Only the HTTPS API is published (127.0.0.1:8441-8443); 9443/9444 stay on the private bridge:"
  run docker port cw2-secure-node-a-1
  echo "# Startup lines (no secrets logged):"
  docker compose $F logs --no-color | grep -E 'ready|storage|revocation' ; echo
  echo "# What a node holds: the token PUBLIC key only (no signing key, no CA key):"
  run docker compose $F exec -T node-a ls /run/secrets
} > "$OUT/03-secure-up.txt" 2>&1

R=$(tok -role reader -sub evidence-reader -ttl 5m)
W=$(tok -role writer -sub evidence-writer -ttl 5m)
EXP=$(tok -role writer -sub evidence-expired -ttl 1s)
AUD=$(tok -role writer -sub evidence-aud -aud other-api -ttl 5m)
ISS=$(tok -role writer -sub evidence-iss -iss other-issuer -ttl 5m)
# Forgeries: the old shared HS256 key, and a P-256 key the lab never issued.
HS=$(cd source && go run ./cmd/devtoken -key ../secrets/jwt.key -role writer -sub evidence-hs256 -ttl 5m)
RK=$(mktemp -d); command -v cygpath >/dev/null && RK=$(cygpath -m "$RK")
openssl ecparam -name prime256v1 -genkey -noout -out "$RK/rogue.key" 2>/dev/null
ROGUE=$( (cd source && go run ./cmd/devtoken -key "$RK/rogue.key" -role writer -sub evidence-rogue -ttl 5m) )
rm -f "$RK/rogue.key"
printf 'week09 secure file from node-a\n' > .w9-upload.tmp
SUM=$(sha256sum .w9-upload.tmp | cut -d' ' -f1)
{ hdr
  echo "# Health is the only public route (TLS, verified against the lab CA):"
  req "(none)" https://localhost:8441/healthz
  echo "# Plain HTTP on the HTTPS port carries no data:"
  echo "\$ curl http://127.0.0.1:8441/v1/files"; curl -sS -m 5 -w '\n[HTTP %{http_code}]\n' http://127.0.0.1:8441/v1/files 2>&1; echo
  echo "# A client that does not trust the lab CA cannot connect (no -k used anywhere):"
  echo "\$ curl https://localhost:8441/healthz (system trust store only)"; curl -sS -m 5 https://localhost:8441/healthz 2>&1 | head -1; echo
  echo "# 401: missing / malformed / expired / wrong audience / wrong issuer"
  req "(no token)" -i https://localhost:8441/v1/files
  req "(malformed)" -H "Authorization: Bearer not.a.jwt" https://localhost:8441/v1/files
  sleep 2
  req "(expired 1s token)" -H "Authorization: Bearer $EXP" https://localhost:8441/v1/files
  req "(aud=other-api)" -H "Authorization: Bearer $AUD" https://localhost:8441/v1/files
  req "(iss=other-issuer)" -H "Authorization: Bearer $ISS" https://localhost:8441/v1/files
  req "(no token, unknown route: protected too)" https://localhost:8441/v1/anything
  echo "# 401: forged writer tokens. HS256 with the old shared key (nodes accept ES256 only),"
  echo "# and ES256 signed by a key that is not the lab token key:"
  req "(HS256 writer token)" -H "Authorization: Bearer $HS" https://localhost:8441/v1/files
  req "(ES256, rogue key)" -H "Authorization: Bearer $ROGUE" https://localhost:8441/v1/files
  echo "# 403: reader may read but not write"
  req "<reader>" -H "Authorization: Bearer $R" https://localhost:8441/v1/files
  req "<reader>" -X PUT -H "Authorization: Bearer $R" -H "X-Content-SHA256: $SUM" --data-binary @.w9-upload.tmp https://localhost:8441/v1/files/week09.txt
  echo "# 201: writer upload on node-a (verified digest)"
  req "<writer>" -X PUT -H "Authorization: Bearer $W" -H "X-Content-SHA256: $SUM" --data-binary @.w9-upload.tmp https://localhost:8441/v1/files/week09.txt
  req "<reader>" -H "Authorization: Bearer $R" https://localhost:8441/v1/files/week09.txt
  echo "# Auth rejections in node-a's log (reason category only, never the token):"
  docker compose $F logs --no-color node-a | grep 'auth reject' | tail -8; echo
} > "$OUT/04-api-authz.txt" 2>&1
rm -f .w9-upload.tmp

{ hdr
  echo "# Week 6 notification A->B over mutual TLS (peer listener 9444), seen on B:"
  sleep 1
  req "<reader>" -H "Authorization: Bearer $R" https://localhost:8442/v1/events
  echo "# Week 5 gRPC metadata over mutual TLS, both directions, identity-checked:"
  req "<reader>" -H "Authorization: Bearer $R" "https://localhost:8442/v1/remote-files?peer_id=node-a"
  req "<reader>" -H "Authorization: Bearer $R" "https://localhost:8441/v1/remote-files?peer_id=node-b"
  echo "# The real peer endpoint refuses a client WITHOUT a certificate (probe trusts the CA but has no client cert):"
  run docker compose $F exec -T node-a /app/probe -url https://node-b:9444/v1/peer/files/week09.txt -ca /run/secrets/ca.crt
  echo "# ...and records the refused handshake:"
  docker compose $F logs --no-color node-b | grep 'TLS handshake error' | tail -3; echo
  echo "# A JWT does not open the peer listener either (it is not published to the host):"
  echo "\$ curl https://localhost:9444/ (host)"; $CURL -m 3 https://localhost:9444/ 2>&1 | head -1; echo
  echo "# No token or private key material in any node log (count of JWT-shaped strings):"
  echo "\$ docker compose logs | grep -c 'eyJ'"; docker compose $F logs --no-color | grep -c 'eyJ'; echo
  echo "\$ docker compose logs | grep -c 'PRIVATE KEY'"; docker compose $F logs --no-color | grep -c 'PRIVATE KEY'; echo
} > "$OUT/05-peer-mtls.txt" 2>&1

{ hdr
  echo "# Secure stop of node-b: A stays healthy, the remote call fails within NODE_TIMEOUT"
  run docker compose $F stop node-b
  req "(none)" https://localhost:8441/healthz
  req "<reader>" -H "Authorization: Bearer $R" "https://localhost:8441/v1/remote-files?peer_id=node-b"
  run docker compose $F start node-b
  for i in $(seq 1 30); do $CURL -m 2 https://localhost:8442/healthz >/dev/null 2>&1 && break; sleep 1; done
  req "<reader>" -H "Authorization: Bearer $R" "https://localhost:8441/v1/remote-files?peer_id=node-b"
  echo "# Fail-closed startup: the same image with an incomplete security configuration refuses to start"
  run docker compose $F run --rm --no-deps -e JWT_PUBLIC_KEY_FILE= node-a
  run docker compose $F run --rm --no-deps -e TCP_ADDR=0.0.0.0:7000 node-a
  echo "# node-a certificate mounted as node-b: identity != NODE_ID"
  run docker compose $F run --rm --no-deps -e NODE_ID=node-b node-a
  run docker compose $F down
} > "$OUT/06-failures-and-shutdown.txt" 2>&1
echo "done: $OUT"
