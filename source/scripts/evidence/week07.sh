#!/bin/sh
# Week 7 evidence: storage tests, race attempt, and the live upload/download route.
# Usage (from source/): sh scripts/evidence/week07.sh   -> ../evidence/week07/
. "$(dirname "$0")/common.sh"
OUT=../evidence/week07; mkdir -p "$OUT"
{ header; envinfo
  run go test ./internal/storage -count=1 -v
  run go test -tags acceptance ./internal/storage -count=1 -timeout 30s -v
  run go test -run 'Storage|Replacement|Event' ./internal/app -count=1 -v
} > "$OUT/01-tests.txt"
{ header; envinfo
  echo "# Race detector attempt on the Windows dev machine."
  CGO_ENABLED=1 run go test -race -tags acceptance ./internal/storage -count=1 -timeout 60s
  CGO_ENABLED=1 run go test -race ./... -count=1 -timeout 60s
} > "$OUT/02-race-windows.txt"
{ header; run go build ./...; run go vet ./...; run go test ./... -count=1 -timeout 60s
  run go test -tags acceptance ./internal/events ./internal/storage -count=1 -timeout 60s; } > "$OUT/03-regression.txt"

DATA=$(mktemp -d)
go build -o bin/node.exe ./cmd/node
./bin/node.exe -id node-a -http 127.0.0.1:8081 -grpc 127.0.0.1:9091 -data-dir "$DATA" -max-file-bytes 1024 > "$OUT/04-node-a.log" 2>&1 &
PA=$!
sleep 1
U=http://127.0.0.1:8081
put() { # name file digest
  echo "\$ curl -X PUT --data-binary @$2 -H 'X-Content-SHA256: $3' $U/v1/files/$1"
  curl -s -w '\nHTTP %{http_code}\n' -X PUT --data-binary "@$2" -H "X-Content-SHA256: $3" "$U/v1/files/$1"; echo
}
{ header
  printf 'temperature=18.5\n' > "$DATA/in.txt"
  SUM=$(sha256sum "$DATA/in.txt" | cut -d' ' -f1)
  echo "# Positive write then read (payload 'temperature=18.5\n', 17 bytes, sha256 $SUM)"
  put reading.txt "$DATA/in.txt" "$SUM"
  echo "\$ curl -i $U/v1/files/reading.txt"; curl -s -i "$U/v1/files/reading.txt"; echo; echo
  echo "# Rejected name (path traversal and Windows device name)"
  put '..%2Fescape.txt' "$DATA/in.txt" "$SUM"
  put 'NUL.txt' "$DATA/in.txt" "$SUM"
  echo "# Integrity failure: body differs from claimed digest; previous version must survive"
  printf 'temperature=99.9\n' > "$DATA/bad.txt"
  put reading.txt "$DATA/bad.txt" "$SUM"
  echo "\$ curl $U/v1/files/reading.txt   (still the original bytes)"; curl -s "$U/v1/files/reading.txt"; echo
  echo "# Oversize (limit -max-file-bytes 1024)"
  head -c 2048 /dev/zero > "$DATA/big.bin"
  put big.bin "$DATA/big.bin" "$(sha256sum "$DATA/big.bin" | cut -d' ' -f1)"
  echo "# Catalogue (REST) and storage directory contents: only the committed file, no temp files"
  echo "\$ curl $U/v1/files"; curl -s "$U/v1/files"; echo
  echo "\$ ls -A <data-dir>/files"; ls -A "$DATA/files"; echo
  echo "# Events: exactly one file.added (the committed write)"
  echo "\$ curl $U/v1/events"; curl -s "$U/v1/events"; echo
} > "$OUT/04-live-storage.txt" 2>&1
kill $PA 2>/dev/null; wait 2>/dev/null; rm -rf "$DATA"
echo "done: $OUT"
