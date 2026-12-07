#!/bin/sh
set -eu
cd "$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
mkdir -p bin
go build -o bin/node ./cmd/node
exec ./bin/node -id node-a -http 127.0.0.1:8081 -import-dir testdata/node-a -data-dir data/node-a -tcp 127.0.0.1:7001 -udp 127.0.0.1:7101 -grpc 127.0.0.1:9091
