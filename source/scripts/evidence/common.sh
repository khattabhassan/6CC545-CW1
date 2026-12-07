#!/bin/sh
# Shared helpers for evidence capture. Run scripts from source/.
# Each command is echoed with a "$ " prefix, then its real output and exit code.
set -u
run() {
  echo "\$ $*"
  "$@" 2>&1
  rc=$?
  echo "[exit $rc]"
  echo
  return 0
}
header() {
  echo "commit: $(git rev-parse HEAD)"
  echo "date:   $(date -u '+%Y-%m-%dT%H:%M:%SZ') (UTC)"
  echo "cwd:    source/"
  echo
}
envinfo() {
  run go version
  run go env GOOS GOARCH CGO_ENABLED CC GOMOD
  echo "\$ gcc --version"; (gcc --version 2>&1 || true) | head -1; echo
}
