#!/bin/sh
# Run the race detector in the Linux Go image against an earlier weekly tag.
# Used for Weeks 6 and 7, whose checkpoint race runs were blocked on the
# Windows host (no C compiler). The tag's source is exported unchanged.
# Usage (from the SUBMISSION ROOT):
#   sh source/scripts/evidence/race-linux-tag.sh week06 "./internal/events ./internal/app"
# Output: evidence/<tag>/05-race-linux.txt
set -u
export MSYS_NO_PATHCONV=1
TAG=$1; PKGS=$2
IMG=${GO_IMAGE:-public.ecr.aws/docker/library/golang:1.27.3-bookworm}
MODCACHE=$(go env GOMODCACHE | sed 's#\\#/#g')
WORK=$(mktemp -d)                       # fresh, empty export directory
git archive "$TAG" source | tar -x -C "$WORK"
WORK_W=$(cd "$WORK" && (pwd -W 2>/dev/null || pwd))
OUT=evidence/$TAG/05-race-linux.txt
dr() { docker run --rm -e GOFLAGS=-mod=mod -e GOPROXY=off -e GOTOOLCHAIN=local \
  -v "$WORK_W:/w" -v "$MODCACHE:/go/pkg/mod:ro" -w /w/source "$IMG" sh -c "$1" 2>&1; echo "[exit $?]"; echo; }
CONC='Slow|Concurrent|Close|Cancel|Fan|Reader|Writer|Visib|Atomic|Race|Overlap'
{
  echo "$TAG race detector run in Linux, recorded after the checkpoint."
  echo "Source: tag $TAG = $(git rev-parse "$TAG^{commit}"), exported with git archive, unchanged."
  echo "Why later: at the checkpoint the race detector could not run on the Windows host"
  echo "(no C compiler; see 02-race-windows.txt). From Week 8 the suite runs in the Linux"
  echo "build image; this file applies the same Linux run to the $TAG tag."
  echo "Recorded: $(date -u '+%Y-%m-%dT%H:%M:%SZ') (UTC), repository HEAD $(git rev-parse HEAD)"
  echo
  echo "\$ go version; go env CGO_ENABLED"
  dr "go version && go env CGO_ENABLED"
  echo "\$ go test -race -count=3 ./...                      (whole module at $TAG)"
  dr "go test -race -count=3 ./... | grep -v 'no test files'"
  echo "\$ go test -race -count=3 -tags acceptance ./...     (supplied acceptance tests)"
  dr "go test -race -count=3 -tags acceptance ./... | grep -v 'no test files'"
  echo "\$ go test -race -count=20 -run '$CONC' $PKGS        (concurrency tests repeated 20 times)"
  dr "go test -race -count=20 -run '$CONC' $PKGS"
  echo "\$ go test -race -count=1 -v -run '$CONC' $PKGS      (names of the tests that ran)"
  dr "go test -race -count=1 -v -run '$CONC' $PKGS | grep -E '^(--- |ok|FAIL)'"
} > "$OUT"
echo "wrote $OUT"
