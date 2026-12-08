#!/bin/sh
# Evidence for the CW2 week snapshots. Each weekNN/ folder is the repository
# exactly as tagged at that weekly checkpoint (see README.md). For each week this
# script:
#   1. builds, vets and runs every test (normal and -tags acceptance) on this host;
#   2. runs every test under the race detector in the Linux Go image;
#   3. starts that week's real system and exercises its feature, then stops it.
# Output: weekNN/EVIDENCE.txt. Tokens stay in shell variables and are shown as
# <reader>/<writer>; private keys are never printed.
# Usage (from the submission root):  sh cw2-weeks/run-evidence.sh
set -u
export MSYS_NO_PATHCONV=1
ROOT=$(pwd)
GO_IMAGE=public.ecr.aws/docker/library/golang:1.27.3-bookworm
BIN=$(mktemp -d); command -v cygpath >/dev/null && BIN=$(cygpath -m "$BIN")   # Windows programs (go, curl) must open it
trap 'rm -rf "$BIN"' EXIT
run() { echo "\$ $*"; "$@" 2>&1; echo "[exit $?]"; echo; }
req() { echo "\$ curl $(echo "$*" | sed 's/Bearer [A-Za-z0-9._-]*/Bearer <token>/g')"; curl -sS -m 10 --ssl-no-revoke -w '\n[HTTP %{http_code}]\n' "$@" 2>&1; echo; }
wait_http() { for i in $(seq 1 60); do curl -s -m 1 --ssl-no-revoke ${2:-} "$1" >/dev/null 2>&1 && return 0; sleep 0.5; done; echo "not ready: $1"; }
wait_healthy() { # compose args...
  for i in $(seq 1 60); do n=$(docker compose "$@" ps --format '{{.Health}}' | grep -c '^healthy'); [ "$n" = 3 ] && return 0; sleep 2; done; echo "not all healthy"; }
start() { name=$1; shift; echo "\$ bin/node $*  (background, log below)"; "$BIN/node.exe" "$@" > "$BIN/$name.log" 2>&1 & eval "PID_$name=$!"; }
stop() { eval "pid=\$PID_$1"; kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; echo "--- $1 log ---"; cat "$BIN/$1.log"; echo; }
put() { # url file
  s=$(sha256sum "$2" | cut -d' ' -f1); shift 0
  echo "\$ curl -X PUT -H 'X-Content-SHA256: $s' --data-binary @$(basename "$2") $1"
  curl -sS -m 10 --ssl-no-revoke ${3:-} -w '\n[HTTP %{http_code}]\n' -X PUT -H "X-Content-SHA256: $s" --data-binary @"$2" "$1" 2>&1; echo; }

docker compose down >/dev/null 2>&1
docker compose -f compose.secure.yaml down >/dev/null 2>&1

for w in ${WEEKS:-week06 week07 week08 week09 week10}; do
  W="$ROOT/cw2-weeks/$w"; cd "$W/source" || exit 1
  {
    echo "CW2 $w snapshot, run end to end. Repository HEAD when run: $(git rev-parse HEAD)"
    echo "Source of this folder: $(head -1 ../ORIGIN.txt 2>/dev/null)"
    echo "date: $(date -u '+%Y-%m-%dT%H:%M:%SZ') (UTC); host $(go version)"
    echo
    echo "# 1. Build, vet and every test on this host (Windows; -race needs gcc, see 2)"
    run go build ./...
    run go vet ./...
    run go vet -tags acceptance ./...
    run sh -c "go test -count=1 ./... 2>&1 | grep -v 'no test files'"
    run sh -c "go test -count=1 -tags acceptance ./... 2>&1 | grep -v 'no test files'"

    echo "# 2. Every test under the race detector, Linux ($GO_IMAGE)"
    echo "\$ docker run ... go test -race ./... && go test -race -tags acceptance ./..."
    docker run --rm -v "$W/source:/src" -w /src -e GOFLAGS=-buildvcs=false "$GO_IMAGE" sh -c \
      'go version && go mod download && CGO_ENABLED=1 go test -race -count=1 ./... 2>&1 | grep -v "no test files" && echo "-- with -tags acceptance:" && CGO_ENABLED=1 go test -race -count=1 -tags acceptance ./... 2>&1 | grep -v "no test files"' 2>&1
    echo "[exit $?]"; echo

    echo "# 3. The real system runs"
    case $w in
    week06)
      go build -o "$BIN/node.exe" ./cmd/node
      start a -id node-a -http 127.0.0.1:18081 -tcp 127.0.0.1:17001 -event-peers 127.0.0.1:17002
      start b -id node-b -http 127.0.0.1:18082 -tcp 127.0.0.1:17002 -event-peers 127.0.0.1:17001
      wait_http http://127.0.0.1:18081/healthz; wait_http http://127.0.0.1:18082/healthz
      echo "# Register a file on node-a: the event reaches A's subscribers and is forwarded to B"
      req -X POST -H 'Content-Type: application/json' --data '{"name":"week06-demo.txt","size":12,"sha256":"8293db63637957643abb559a59c1122ef387e21f61b60e8b0b3b2dfda73bae36","modified_unix":0}' http://127.0.0.1:18081/v1/files
      sleep 1
      req http://127.0.0.1:18081/v1/events
      req http://127.0.0.1:18082/v1/events
      echo "# Same name again: 409, no second event"
      req -X POST -H 'Content-Type: application/json' --data '{"name":"week06-demo.txt","size":12,"sha256":"8293db63637957643abb559a59c1122ef387e21f61b60e8b0b3b2dfda73bae36","modified_unix":0}' http://127.0.0.1:18081/v1/files
      echo "# node-b stopped: A's forwarder retries a bounded number of times, then drops"
      stop b
      req -X POST -H 'Content-Type: application/json' --data '{"name":"after-b-stopped.txt","size":1,"sha256":"ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb","modified_unix":0}' http://127.0.0.1:18081/v1/files
      sleep 3
      req http://127.0.0.1:18081/v1/events
      stop a ;;
    week07)
      go build -o "$BIN/node.exe" ./cmd/node
      D=$(mktemp -d); command -v cygpath >/dev/null && D=$(cygpath -m "$D")
      printf 'week07 stored content\n' > "$D/in.txt"; printf 'tampered\n' > "$D/bad.txt"
      start a -id node-a -http 127.0.0.1:18081 -data-dir "$D/data"
      wait_http http://127.0.0.1:18081/healthz
      echo "# Verified upload, exact read-back"
      put http://127.0.0.1:18081/v1/files/reading.txt "$D/in.txt" ""
      req -i http://127.0.0.1:18081/v1/files/reading.txt
      echo "# Unsafe name: 400"
      put 'http://127.0.0.1:18081/v1/files/..%2Fescape.txt' "$D/in.txt" ""
      echo "# Bytes that do not match the declared digest: 422, old version kept"
      s=$(sha256sum "$D/in.txt" | cut -d' ' -f1)
      echo "\$ curl -X PUT -H 'X-Content-SHA256: <digest of in.txt>' --data-binary @bad.txt .../reading.txt"
      curl -sS -m 10 -w '\n[HTTP %{http_code}]\n' -X PUT -H "X-Content-SHA256: $s" --data-binary @"$D/bad.txt" http://127.0.0.1:18081/v1/files/reading.txt; echo
      req http://127.0.0.1:18081/v1/files/reading.txt
      echo "# Restart. Week 7 limit (see evidence/week07/README.md): Store.Recover exists and is tested, but the"
      echo "# node calls it at startup only from Week 8. So the bytes stay on disk but are not listed yet;"
      echo "# week08/EVIDENCE.txt shows the restart recovery working."
      stop a
      start a -id node-a -http 127.0.0.1:18081 -data-dir "$D/data"
      wait_http http://127.0.0.1:18081/healthz
      req http://127.0.0.1:18081/v1/files
      echo "\$ ls -A <data-dir>/files   (committed file still on disk, no temporary files)"; ls -A "$D/data/files"; echo
      stop a ;;
    week08)
      cd "$W"
      run docker compose up --build -d
      wait_healthy
      run docker compose ps --format 'table {{.Service}}\t{{.State}}\t{{.Status}}\t{{.Ports}}'
      req http://127.0.0.1:8081/healthz
      req http://127.0.0.1:8082/healthz
      req http://127.0.0.1:8083/healthz
      printf 'week08 file on node-a\n' > "$BIN/w8.txt"
      put http://127.0.0.1:8081/v1/files/week08.txt "$BIN/w8.txt" ""
      echo "# node-a lists node-b's files over gRPC inside the Compose network:"
      req "http://127.0.0.1:8081/v1/remote-files?peer_id=node-b"
      echo "# Each node has its own volume (B does not see A's file):"
      req http://127.0.0.1:8082/v1/files
      echo "# Restart node-a: Recover runs at startup, so the committed file is listed again (re-hashed)"
      run docker compose restart node-a
      wait_http http://127.0.0.1:8081/healthz
      req http://127.0.0.1:8081/v1/files
      run docker compose down -v ;;
    week09|week10)
      cd "$W"
      if [ ! -f secrets/ca.crt ]; then
        echo "\$ (cd source && go run ./cmd/devcert -out ../secrets)   # this week's own devcert; git-ignored"
        (cd source && go run ./cmd/devcert -out ../secrets) 2>&1; echo
      fi
      run git check-ignore -v secrets/ca.crt
      F="-f compose.secure.yaml"
      run docker compose $F up --build -d
      wait_healthy $F
      run docker compose $F ps --format 'table {{.Service}}\t{{.State}}\t{{.Status}}\t{{.Ports}}'
      R=$(cd source && go run ./cmd/devtoken -key ../secrets/jwt.key -role reader -ttl 5m)
      WT=$(cd source && go run ./cmd/devtoken -key ../secrets/jwt.key -role writer -ttl 5m)
      CA="--cacert secrets/ca.crt"
      req $CA https://localhost:8441/healthz
      req $CA https://localhost:8441/v1/files
      req $CA -H "Authorization: Bearer $R" https://localhost:8441/v1/files
      printf '%s file on node-a\n' $w > "$BIN/w.txt"
      echo "# reader may not write (403); writer may (201):"
      s=$(sha256sum "$BIN/w.txt" | cut -d' ' -f1)
      echo "\$ curl -H 'Authorization: Bearer <reader>' -X PUT ... /v1/files/$w.txt"
      curl -sS -m 10 --ssl-no-revoke $CA -w '\n[HTTP %{http_code}]\n' -H "Authorization: Bearer $R" -X PUT -H "X-Content-SHA256: $s" --data-binary @"$BIN/w.txt" https://localhost:8441/v1/files/$w.txt; echo
      echo "\$ curl -H 'Authorization: Bearer <writer>' -X PUT ... /v1/files/$w.txt"
      curl -sS -m 10 --ssl-no-revoke $CA -w '\n[HTTP %{http_code}]\n' -H "Authorization: Bearer $WT" -X PUT -H "X-Content-SHA256: $s" --data-binary @"$BIN/w.txt" https://localhost:8441/v1/files/$w.txt; echo
      echo "# gRPC between nodes over mutual TLS:"
      req $CA -H "Authorization: Bearer $R" "https://localhost:8442/v1/remote-files?peer_id=node-a"
      if [ $w = week10 ]; then
        sleep 7
        echo "# Membership and verified transfer: node-c fetched the file from its peers"
        for p in 8441 8442 8443; do req $CA -H "Authorization: Bearer $R" https://localhost:$p/v1/membership; done
        req $CA -H "Authorization: Bearer $R" https://localhost:8443/v1/files/$w.txt
        req $CA -H "Authorization: Bearer $R" https://localhost:8443/v1/sync
      fi
      run docker compose $F down -v ;;
    esac
  } > "$W/EVIDENCE.txt" 2>&1
  echo "wrote cw2-weeks/$w/EVIDENCE.txt"
done
