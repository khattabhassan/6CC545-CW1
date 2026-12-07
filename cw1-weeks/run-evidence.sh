#!/bin/sh
# Live evidence for the fixed CW1 weeks 1-5. Each weekNN/ folder is a complete,
# standalone Go module: the single source tree as it stood when that week was
# merged (see README.md). For each week this script builds it, runs its tests,
# starts the real node(s), exercises that week's feature over the network and
# stops them. Output: weekNN/EVIDENCE.txt.
# Usage (from the submission root):  sh cw1-weeks/run-evidence.sh
set -u
ROOT=$(pwd)
BIN=$(mktemp -d)
trap 'rm -rf "$BIN"' EXIT
C="curl -sS -m 5 -w \n[HTTP\ %{http_code}]\n"
run() { echo "\$ $*"; "$@" 2>&1; echo "[exit $?]"; echo; }
req() { echo "\$ curl $*"; curl -sS -m 5 -w '\n[HTTP %{http_code}]\n' "$@" 2>&1; echo; }
wait_up() { for i in $(seq 1 50); do curl -s -m 1 "http://$1/healthz" >/dev/null 2>&1 && return 0; sleep 0.2; done; echo "node at $1 did not start"; }
start() { # start NAME ARGS...: runs bin/node in the background, logs to $BIN/NAME.log
  name=$1; shift
  echo "\$ bin/node $*  (background, log below)"
  "$BIN/node" "$@" > "$BIN/$name.log" 2>&1 &
  eval "PID_$name=$!"
}
stop() { eval "pid=\$PID_$1"; kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; echo "--- $1 log ---"; cat "$BIN/$1.log"; echo; }

for w in week01 week02 week03 week04 week05; do
  cd "$ROOT/cw1-weeks/$w" || exit 1
  {
    echo "CW1 $w, fixed and runnable. Repository HEAD when run (before this folder was committed): $(git rev-parse HEAD)"
    echo "Source of this folder: $(cat ORIGIN.txt 2>/dev/null | head -1)"
    echo "date: $(date -u '+%Y-%m-%dT%H:%M:%SZ') (UTC); $(go version)"
    echo
    echo "# 1. Build, vet and the full test suite of this week"
    run go build ./...
    run go vet ./...
    run sh -c "go test -count=1 ./... 2>&1 | grep -v 'no test files'"
    go build -o "$BIN/node" ./cmd/node
    [ -d cmd/ipcclient ] && go build -o "$BIN/ipcclient" ./cmd/ipcclient

    echo "# 2. The real node starts and answers"
    case $w in
    week01)
      start a -id node-a -http 127.0.0.1:18081; wait_up 127.0.0.1:18081
      req http://127.0.0.1:18081/healthz
      req http://127.0.0.1:18081/no-such-route
      stop a ;;
    week02)
      start a -id node-a -http 127.0.0.1:18081; wait_up 127.0.0.1:18081
      req http://127.0.0.1:18081/healthz
      req http://127.0.0.1:18081/v1/status
      req -X POST -H 'Content-Type: application/json' --data @testdata/status-degraded.json http://127.0.0.1:18081/v1/status
      req http://127.0.0.1:18081/v1/status
      req -X POST -H 'Content-Type: application/json' --data @testdata/status-invalid.json http://127.0.0.1:18081/v1/status
      req -X POST -H 'Content-Type: application/json' --data @testdata/status-unknown-field.json http://127.0.0.1:18081/v1/status
      req -X POST --data @testdata/status-healthy.json http://127.0.0.1:18081/v1/status
      req -X DELETE http://127.0.0.1:18081/v1/status
      stop a ;;
    week03)
      start a -id node-a -http 127.0.0.1:18081 -seed testdata/node-a-files.json; wait_up 127.0.0.1:18081
      req http://127.0.0.1:18081/v1/files
      req -X POST -H 'Content-Type: application/json' --data '{"id":"node-b","http_address":"127.0.0.1:18082","grpc_address":"127.0.0.1:19092","status":"unknown"}' http://127.0.0.1:18081/v1/peers
      req -X POST -H 'Content-Type: application/json' --data '{"id":"node-b","http_address":"127.0.0.1:18082","grpc_address":"127.0.0.1:19092","status":"unknown"}' http://127.0.0.1:18081/v1/peers
      req -X POST -H 'Content-Type: application/json' --data '{"bad json' http://127.0.0.1:18081/v1/peers
      req http://127.0.0.1:18081/v1/peers
      stop a ;;
    week04)
      start b -id node-b -http 127.0.0.1:18082 -tcp 127.0.0.1:17002 -udp 127.0.0.1:17102; wait_up 127.0.0.1:18082
      run "$BIN/ipcclient" -network tcp -target 127.0.0.1:17002 -id node-a -request w4-tcp -text "hello over tcp"
      run "$BIN/ipcclient" -network udp -target 127.0.0.1:17102 -id node-a -request w4-udp -text "hello over udp"
      echo "# Refused dial (nothing listens on 17999) is a bounded error, not a hang:"
      run "$BIN/ipcclient" -network tcp -target 127.0.0.1:17999 -id node-a -request w4-down -text "nobody" -timeout 1s
      req http://127.0.0.1:18082/v1/messages
      stop b ;;
    week05)
      start b -id node-b -http 127.0.0.1:18082 -grpc 127.0.0.1:19092 -seed testdata/node-b-files.json; wait_up 127.0.0.1:18082
      start a -id node-a -http 127.0.0.1:18081; wait_up 127.0.0.1:18081
      req -X POST -H 'Content-Type: application/json' --data '{"id":"node-b","http_address":"127.0.0.1:18082","grpc_address":"127.0.0.1:19092","status":"unknown"}' http://127.0.0.1:18081/v1/peers
      echo "# node-a asks node-b over gRPC ListFiles:"
      req "http://127.0.0.1:18081/v1/remote-files?peer_id=node-b"
      req "http://127.0.0.1:18081/v1/remote-files?peer_id=node-z"
      stop b
      echo "# node-b stopped: the call fails within the timeout with 503:"
      req "http://127.0.0.1:18081/v1/remote-files?peer_id=node-b"
      stop a ;;
    esac
  } > EVIDENCE.txt 2>&1
  echo "wrote cw1-weeks/$w/EVIDENCE.txt"
done
