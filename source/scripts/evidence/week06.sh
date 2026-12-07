#!/bin/sh
# Week 6 evidence: tests, race attempt and a two-process live demonstration.
# Usage (from source/): sh scripts/evidence/week06.sh   -> ../evidence/week06/
. "$(dirname "$0")/common.sh"
OUT=../evidence/week06; mkdir -p "$OUT"

{ header; envinfo
  run go test ./internal/events -count=1 -v
  run go test -tags acceptance ./internal/events -count=1 -timeout 30s -v
  run go test -run 'Event' ./internal/app -count=1 -v
} > "$OUT/01-tests.txt"

{ header; envinfo
  echo "# Race detector attempt on the Windows dev machine (expected to need cgo + a C compiler)."
  CGO_ENABLED=1 run go test -race -tags acceptance ./internal/events -count=1 -timeout 30s
} > "$OUT/02-race-windows.txt"

{ header; run go build ./...; run go vet ./...; run go test ./... -count=1 -timeout 60s; } > "$OUT/03-regression.txt"

# Live: two separate node processes on loopback.
go build -o bin/node.exe ./cmd/node
./bin/node.exe -id node-b -http 127.0.0.1:8082 -tcp 127.0.0.1:7002 -event-peers 127.0.0.1:7001 > "$OUT/04-node-b.log" 2>&1 &
PB=$!
./bin/node.exe -id node-a -http 127.0.0.1:8081 -tcp 127.0.0.1:7001 -event-peers 127.0.0.1:7002 > "$OUT/04-node-a.log" 2>&1 &
PA=$!
sleep 1
{ header
  echo "# node-a: -tcp 127.0.0.1:7001 -event-peers 127.0.0.1:7002 ; node-b: -tcp 127.0.0.1:7002 -event-peers 127.0.0.1:7001"
  run go run ./cmd/request -url http://127.0.0.1:8081/healthz
  run go run ./cmd/request -url http://127.0.0.1:8082/healthz
  printf '{"name":"week06-demo.txt","size":12,"sha256":"%s","modified_unix":0}' "$(printf 'demo content' | sha256sum | cut -d' ' -f1)" > ../evidence/week06/register.json
  echo "# Register metadata on A (application route, not a direct bus call):"
  run go run ./cmd/request -method POST -url http://127.0.0.1:8081/v1/files -file ../evidence/week06/register.json -expect 201
  sleep 1
  echo "# A: counter consumer, logger consumer and forwarder outcome"
  run go run ./cmd/request -url http://127.0.0.1:8081/v1/events
  echo "# B: inbound notification accepted, logged on peer.file.added, NOT re-forwarded"
  run go run ./cmd/request -url http://127.0.0.1:8082/v1/events
  echo "# Duplicate registration is rejected and publishes nothing:"
  run go run ./cmd/request -method POST -url http://127.0.0.1:8081/v1/files -file ../evidence/week06/register.json -expect 409
} > "$OUT/04-live-two-nodes.txt"
kill $PA $PB 2>/dev/null; wait 2>/dev/null
echo "done: $OUT"
