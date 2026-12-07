#!/bin/sh
# Live attacks on the private mTLS peer listener of the secure deployment.
# A Go container joins the private "peers" bridge (where 9444 lives; it is not
# published on the host) and runs cmd/peercheck against node-b and node-c:
# no client certificate, a rogue-CA certificate, a non-enrolled identity, a
# replayed announcement, an impersonating announcement, a forged event origin,
# and oversized/malformed bodies. Every request must be refused, and the
# cluster's real membership must be unchanged afterwards.
# Usage (from the SUBMISSION ROOT, with secrets/ from cmd/devcert):
#   sh source/scripts/evidence/peer-attacks.sh  -> evidence/final/live-security/07-peer-attacks.txt
# No token or private key is printed.
set -u
export MSYS_NO_PATHCONV=1
OUT=${OUT:-evidence/final/live-security}; mkdir -p "$OUT"
F="-f compose.secure.yaml"
GO_IMAGE=${GO_IMAGE:-public.ecr.aws/docker/library/golang:1.27.3-bookworm}
ROOT_W=$(pwd -W 2>/dev/null || pwd)
MODCACHE=$(go env GOMODCACHE | sed 's#\\#/#g')
CURL="curl -sS -m 10 --ssl-no-revoke --cacert secrets/ca.crt"
hdr() { echo "commit: $(git rev-parse HEAD)"; echo "date:   $(date -u '+%Y-%m-%dT%H:%M:%SZ') (UTC)"; echo "cwd:    submission root"; echo; }
tok() { (cd source && go run ./cmd/devtoken -key ../secrets/token-signing.key "$@"); }
members() {
  $CURL -H "Authorization: Bearer $R" "https://localhost:$1/v1/membership" | python -c '
import json, sys
d = json.load(sys.stdin)
live = sorted(p["id"] for p in d.get("live", []))
print("live members:", live, "| gossip stats:", json.dumps(d.get("stats", d.get("gossip", {}))))'
}
attack() { # attack TARGET-NODE
  echo "\$ docker run --rm --network cw2-secure_peers -v <root>:/w $GO_IMAGE go run ./cmd/peercheck -target https://$1:9444 -expect $1 -cert node-a ..."
  docker run --rm --network cw2-secure_peers -e GOFLAGS=-mod=mod -e GOPROXY=off -e GOTOOLCHAIN=local \
    -v "$ROOT_W:/w:ro" -v "$MODCACHE:/go/pkg/mod:ro" -w /w/source "$GO_IMAGE" \
    go run ./cmd/peercheck -target "https://$1:9444" -expect "$1" \
      -ca /w/secrets/ca.crt -ca-key /w/secrets/ca.key \
      -cert /w/secrets/node-a/server.crt -key /w/secrets/node-a/server.key -id node-a 2>&1
  echo "[exit $?]"; echo
}

[ -f secrets/ca.crt ] || { echo "run cmd/devcert first"; exit 1; }
docker compose down >/dev/null 2>&1
docker compose $F down -v >/dev/null 2>&1
docker compose $F up --build -d >/dev/null 2>&1
for i in $(seq 1 30); do n=$(docker compose $F ps --format '{{.Health}}' | grep -c '^healthy'); [ "$n" = 3 ] && break; sleep 2; done
sleep 5   # a few gossip rounds, so node-a's real sequence is well past 1
R=$(tok -role reader -sub evidence-reader -ttl 10m)

{ hdr
  echo "# Attacker position: a container on the private peers bridge, holding a copy of"
  echo "# node-a's genuine certificate and key (a stolen peer credential), plus the lab CA"
  echo "# certificate. Port 9444 is not published on the host."
  docker compose $F ps --format 'table {{.Service}}\t{{.Status}}\t{{.Ports}}'; echo
  echo "# Membership before (node-b view):"; members 8442; echo
  echo "## Against node-b"; attack node-b
  echo "## Against node-c"; attack node-c
  echo "# Membership after: node-a is still a live member everywhere, so the refused"
  echo "# replay and impersonation did not disturb the real node-a (node-b and node-c views):"
  sleep 2; members 8442; members 8443; echo
  echo "# node-b log lines for the refused requests (TLS handshake failures appear as http: TLS lines):"
  docker compose $F logs --no-color node-b | grep -E 'reject|TLS handshake|announce' | grep -v 'incarnation=' | tail -15; echo
  echo "\$ docker compose $F down -v"; docker compose $F down -v 2>&1 | tail -1
} > "$OUT/07-peer-attacks.txt" 2>&1
echo "wrote $OUT/07-peer-attacks.txt"
