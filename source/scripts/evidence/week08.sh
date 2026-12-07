#!/bin/sh
# Week 8 evidence: Docker build/test targets and a live three-node Compose run.
# Usage (from the SUBMISSION ROOT): sh source/scripts/evidence/week08.sh -> evidence/week08/
# It starts by deleting this lab's own volumes (synthetic data) so the run is repeatable.
set -u
export MSYS_NO_PATHCONV=1 # stop Git Bash rewriting /app/... container paths
OUT=evidence/week08; mkdir -p "$OUT"
run() { echo "\$ $*"; "$@" 2>&1; echo "[exit $?]"; echo; }
hdr() { echo "commit: $(git rev-parse HEAD)"; echo "date:   $(date -u '+%Y-%m-%dT%H:%M:%SZ') (UTC)"; echo "cwd:    submission root"; echo; }
curlv() { echo "\$ curl $*"; curl -sS -m 10 -w '\n[HTTP %{http_code} in %{time_total}s]\n' "$@" 2>&1; echo; }

{ hdr
  run docker version --format 'client {{.Client.Version}} / server {{.Server.Version}} ({{.Server.Os}}/{{.Server.Arch}})'
  run docker compose version
  run docker compose config --quiet
  echo "# Active application target:"; docker compose config | grep -m1 'APP_PACKAGE'; echo
} > "$OUT/01-environment.txt"

{ hdr
  echo "# Race-enabled regression tests in the Linux build image (cgo + gcc available)"
  run docker build --progress=plain --no-cache-filter test --target test .
  echo "# Race-enabled acceptance tests"
  run docker build --progress=plain --no-cache-filter acceptance --target acceptance .
} > "$OUT/02-docker-test-targets.full.txt" 2>&1
grep -E "commit:|date:|\$ docker|go version|^#[0-9]+ [0-9.]+ (ok|FAIL|---|panic)|\[exit|ERROR" "$OUT/02-docker-test-targets.full.txt" | grep -v "no test files" > "$OUT/02-docker-test-targets.txt"

docker compose down -v >/dev/null 2>&1
{ hdr
  run docker compose build
  run docker compose up -d
  echo "# wait for health"; for i in $(seq 1 30); do n=$(docker compose ps --format '{{.Health}}' | grep -c healthy); [ "$n" = 3 ] && break; sleep 2; done
  run docker compose ps --format 'table {{.Service}}\t{{.State}}\t{{.Status}}\t{{.Ports}}'
  run docker image inspect --format '{{json .RepoDigests}}' public.ecr.aws/docker/library/golang:1.27.3-bookworm
  run docker image inspect --format '{{json .RepoDigests}}' public.ecr.aws/docker/library/debian:bookworm-slim
  echo "# Three distinct identities from the real node (not deploycheck: no 'mode' field)"
  for p in 8081 8082 8083; do curlv http://127.0.0.1:$p/healthz; done
  echo "# Environment actually seen by node-b (non-secret):"
  run docker compose exec -T node-b env
} > "$OUT/03-three-nodes.txt" 2>&1

{ hdr
  echo "# Genuine remote call: node-a -> node-b gRPC by Compose service name (node-b:9090)"
  curlv "http://127.0.0.1:8081/v1/peers"
  curlv "http://127.0.0.1:8081/v1/remote-files?peer_id=node-b"
  echo "# Persistence and isolation. Write a synthetic file to A through the application:"
  printf 'week08 synthetic file from node-a\n' > .w8-upload.tmp
  SUM=$(sha256sum .w8-upload.tmp | cut -d' ' -f1); echo "sha256 = $SUM"
  curlv -X PUT --data-binary @.w8-upload.tmp -H "X-Content-SHA256: $SUM" http://127.0.0.1:8081/v1/files/week08.txt
  rm -f .w8-upload.tmp
  echo "# A lists it; B and C do not (separate volumes, no synchronisation yet):"
  for p in 8081 8082 8083; do curlv http://127.0.0.1:$p/v1/files; done
  echo "# gRPC from B's point of view: node-b asks node-a by service name"
  curlv "http://127.0.0.1:8082/v1/remote-files?peer_id=node-a"
  echo "# B received only the Week 6 notification (metadata), not the content:"
  curlv http://127.0.0.1:8082/v1/events
  echo "# Restart node-a: catalogue recovered from its volume before readiness"
  run docker compose restart node-a
  for i in $(seq 1 30); do curl -s -m 2 http://127.0.0.1:8081/healthz >/dev/null && break; sleep 1; done
  curlv http://127.0.0.1:8081/v1/files
  curlv http://127.0.0.1:8081/v1/files/week08.txt
  echo "# node-a log lines about recovery:"; docker compose logs --no-color node-a | grep "recovered="; echo
} > "$OUT/04-remote-persistence-isolation.txt" 2>&1

{ hdr
  echo "# Stop node-b while A and C keep running"
  run docker compose stop node-b
  run docker compose ps --format 'table {{.Service}}\t{{.State}}\t{{.Status}}'
  echo "# A and C are still locally healthy (health does not depend on peers):"
  curlv http://127.0.0.1:8081/healthz
  curlv http://127.0.0.1:8083/healthz
  echo "# Bounded failure of a remote call to the stopped peer (NODE_TIMEOUT=2s):"
  curlv "http://127.0.0.1:8081/v1/remote-files?peer_id=node-b"
  echo "# Start node-b again and retry:"
  run docker compose start node-b
  for i in $(seq 1 30); do curl -s -m 2 http://127.0.0.1:8082/healthz >/dev/null && break; sleep 1; done
  curlv "http://127.0.0.1:8081/v1/remote-files?peer_id=node-b"
  echo "# node-b shutdown/startup log (SIGTERM handled, bounded stop):"
  docker compose logs --no-color node-b | tail -8; echo
  echo "# Clean stop of the deployment (volumes kept):"
  run docker compose down
} > "$OUT/05-stop-restart.txt" 2>&1
echo "done: $OUT"
