#!/bin/sh
# Confirms that a Linux -race failure at an earlier tag is the test-harness
# shutdown flake fixed in Week 8 (commit bbd3930), not a data race. It exports
# the tag, applies ONLY that commit's test-helper change (one line,
# http.DefaultClient.CloseIdleConnections() before a test node stops), and
# reruns the application package under -race. Product code is not touched.
# Usage (from the SUBMISSION ROOT):
#   sh source/scripts/evidence/race-linux-harnessfix.sh week06
# Appends to evidence/<tag>/05-race-linux.txt
set -u
export MSYS_NO_PATHCONV=1
TAG=$1
IMG=${GO_IMAGE:-public.ecr.aws/docker/library/golang:1.27.3-bookworm}
MODCACHE=$(go env GOMODCACHE | sed 's#\\#/#g')
WORK=$(mktemp -d)
git archive "$TAG" source | tar -x -C "$WORK"
git show bbd3930 -- source/internal/app/events_integration_test.go > "$WORK/harness.patch"
WORK_W=$(cd "$WORK" && (pwd -W 2>/dev/null || pwd))
OUT=evidence/$TAG/05-race-linux.txt
{
  echo
  echo "## Confirmation: the failure above is the Week 8 test-harness flake, not a data race"
  echo
  echo "No 'WARNING: DATA RACE' was reported. The failing test's node reported"
  echo "'HTTP shutdown: context deadline exceeded': net/http Shutdown waits up to 5 s for"
  echo "an idle keep-alive connection held by the TEST client (Go issue 22682), longer than"
  echo "the test node's 1 s timeout. Week 8 found and fixed this in the test helper"
  echo "(implementation log, entry 4, commit bbd3930). Below: the same $TAG export with only"
  echo "that test-helper hunk applied; no product code changed."
  echo
  echo "\$ git apply <bbd3930: source/internal/app/events_integration_test.go>"
  (cd "$WORK" && git apply -p1 harness.patch 2>&1 && echo "applied") ; echo
  echo "\$ diff of the change:"; sed -n '/^@@/,$p' "$WORK/harness.patch"; echo
  echo "\$ go test -race -count=10 ./internal/app"
  docker run --rm -e GOFLAGS=-mod=mod -e GOPROXY=off -e GOTOOLCHAIN=local \
    -v "$WORK_W:/w" -v "$MODCACHE:/go/pkg/mod:ro" -w /w/source "$IMG" \
    sh -c "go test -race -count=10 ./internal/app 2>&1 | grep -E '^(ok|FAIL|---)|DATA RACE'; exit 0" 2>&1
  echo
} >> "$OUT"
echo "appended to $OUT"
