#!/bin/sh
# Week 6 live demonstration on the secure three-node deployment: two normal
# subscribers plus one deliberately slow subscriber on node-a.
#
# node-a runs with DEMO_SLOW_CONSUMER (a third file.added subscriber that waits
# per event). A burst of uploads fills only that subscriber's 64-slot queue:
#   * every upload still returns 201 at once (publication never blocks);
#   * the counter consumer still sees every event;
#   * the bus reports the events dropped for the slow subscriber (newest);
#   * the peers still receive every notification;
#   * a stop is still prompt (the slow wait ends when the hub stops).
# Usage (from the SUBMISSION ROOT, with secrets/ from cmd/devcert):
#   sh source/scripts/evidence/slow-consumer.sh   -> evidence/final/live-events/
# Tokens stay in shell variables and are never written to the evidence.
set -u
export MSYS_NO_PATHCONV=1
OUT=${OUT:-evidence/final/live-events}; mkdir -p "$OUT"
F="-f compose.secure.yaml"
N=${N:-120}
DELAY=${DELAY:-2s}
CURL="curl -sS -m 10 --ssl-no-revoke --cacert secrets/ca.crt"
hdr() { echo "commit: $(git rev-parse HEAD)"; echo "date:   $(date -u '+%Y-%m-%dT%H:%M:%SZ') (UTC)"; echo "cwd:    submission root"; echo; }
tok() { (cd source && go run ./cmd/devtoken -key ../secrets/token-signing.key "$@"); }
# show NODE PORT: the event counters of one node (the 32 recent log lines are left out).
show() {
  echo "\$ curl -H 'Authorization: Bearer <reader>' https://localhost:$2/v1/events   ($1)"
  $CURL -H "Authorization: Bearer $R" "https://localhost:$2/v1/events" | python -c '
import json, sys
d = json.load(sys.stdin)
d.pop("recent", None)
print(json.dumps(d, indent=2))'
  echo
}

[ -f secrets/ca.crt ] || { echo "run cmd/devcert first"; exit 1; }
docker compose down >/dev/null 2>&1
docker compose $F down -v >/dev/null 2>&1

{ hdr
  echo "# Start the secure deployment with the demo subscriber on node-a only"
  echo "\$ DEMO_SLOW_CONSUMER=$DELAY docker compose $F up --build -d"
  DEMO_SLOW_CONSUMER=$DELAY docker compose $F up --build -d 2>&1 | tail -4; echo
  for i in $(seq 1 30); do n=$(docker compose $F ps --format '{{.Health}}' | grep -c '^healthy'); [ "$n" = 3 ] && break; sleep 2; done
  docker compose $F ps --format 'table {{.Service}}\t{{.State}}\t{{.Status}}'; echo
  echo "# node-a startup line for the demo subscriber; node-b has none:"
  docker compose $F logs --no-color node-a node-b | grep 'event demo' ; echo
  sleep 3   # let membership settle before counting
} > "$OUT/01-slow-consumer.txt" 2>&1

R=$(tok -role reader -sub evidence-reader -ttl 10m)
W=$(tok -role writer -sub evidence-writer -ttl 10m)

{ echo "# Before the burst. Subscribers per node: counter, log, peer notices, sync, and one"
  echo "# forwarder per peer (2) = 6. node-a has the slow one as well = 7."
  echo "# Each file.added reaches 5 subscribers on node-a: counter, log, slow, 2 forwarders."
  show node-a 8441
  show node-b 8442

  echo "# Burst: $N uploads to node-a, one after another (each a new file)."
  echo "# Per upload: HTTP status and the publish result returned by the API."
  i=1; ok=0; maxt=0
  while [ "$i" -le "$N" ]; do
    f=.slow-$i.tmp
    printf 'slow consumer demo file %s\n' "$i" > "$f"
    sum=$(sha256sum "$f" | cut -d' ' -f1)
    res=$($CURL -o .slow-res.tmp -w '%{http_code} %{time_total}' -X PUT -H "Authorization: Bearer $W" \
      -H "X-Content-SHA256: $sum" --data-binary "@$f" "https://localhost:8441/v1/files/slow-$i.txt")
    code=${res% *}; t=${res#* }
    [ "$code" = 201 ] && ok=$((ok+1))
    maxt=$(python -c "print(max($maxt, $t))")
    if [ "$i" -le 3 ] || [ "$i" -ge $((N-2)) ]; then
      echo "upload $i: HTTP $code in ${t}s  $(python -c 'import json,sys; print(json.dumps(json.load(open(sys.argv[1]))["event"]))' .slow-res.tmp)"
    elif [ "$i" = 4 ]; then echo "  ..."; fi
    rm -f "$f"; i=$((i+1))
  done
  rm -f .slow-res.tmp
  echo
  echo "uploads answered 201: $ok of $N; slowest upload: ${maxt}s (publication did not wait for the slow subscriber)"
  echo

  sleep 3
  echo "# After the burst."
  echo "#   counter_consumer_total = $N: the fast subscriber got every event."
  echo "#   slow_consumer.received: only one event per $DELAY was taken."
  echo "#   bus.dropped: events dropped for the slow subscriber alone (queue full, newest dropped)."
  echo "#   forward_sent: every notification still went to both peers."
  show node-a 8441
  echo "# The peers still received every notification (inbound_accepted):"
  show node-b 8442
  show node-c 8443
  echo "# node-a log lines that report drops (first 5):"
  docker compose $F logs --no-color node-a | grep 'dropped=' | grep 'event publish' | head -5; echo

  echo "# Shutdown is still bounded while the slow subscriber is mid-wait (bound: 10 s grace):"
  s=$(date +%s.%N)
  echo "\$ docker compose $F stop node-a"; docker compose $F stop node-a 2>&1 | tail -1
  e=$(date +%s.%N)
  echo "stop took $(python -c "print(round($e - $s, 2))") s"
  echo "\$ docker inspect -f '{{.State.ExitCode}}' cw2-secure-node-a-1"; docker inspect -f '{{.State.ExitCode}}' cw2-secure-node-a-1
  docker compose $F logs --no-color node-a | tail -3
  echo
  echo "\$ docker compose $F down -v"; docker compose $F down -v 2>&1 | tail -1
} >> "$OUT/01-slow-consumer.txt" 2>&1
echo "wrote $OUT/01-slow-consumer.txt"
