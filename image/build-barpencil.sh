#!/bin/bash
# Build Saxy's bar editor, `barpencil`, which pianod asks to read and rewrite a bar (pianod/pianod/bars.py).
# One implementation, Saxy's (the saxy2 repo: backend/barpencil, backend/cmd/barpencil); the commit is pinned in
# .barpencil-version. Pure Go, standard library only.
#
#   image/build-barpencil.sh [arch]     arch: arm64 (the Pi, default) | arm | amd64 | native | server
#                                       (server: linux/amd64 into server/bin/barpencil, for the piano
#                                       server's image; server/deploy.sh runs this)
#
# Writes pianod/bin/barpencil for that arch (not in git; update-pi.sh ships pianod/ whole), always a
# native one at image/cache/barpencil-native for the contract test (pianod/tests/test_barpencil_real.py),
# and refreshes web-test/beats.json, the table of cases Saxy's grammar and web/bargrammar.js both pass.
set -euo pipefail
REPO=$(cd "$(dirname "$0")/.." && pwd)
ARCH=${1:-arm64}
PIN=$(tr -d '[:space:]' < "$REPO/.barpencil-version")
[ -n "$PIN" ] || { echo "no saxy commit pinned in .barpencil-version" >&2; exit 1; }
SRC=$REPO/image/cache/saxy
if [ ! -d "$SRC/.git" ]; then
  mkdir -p "$REPO/image/cache"
  git clone -q git@github.com:richmartin/saxy2.git "$SRC"
fi
git -C "$SRC" cat-file -e "$PIN^{commit}" 2>/dev/null || git -C "$SRC" fetch -q origin
git -C "$SRC" checkout -q --detach "$PIN"
cd "$SRC/backend"
export CGO_ENABLED=0 GOFLAGS=-mod=mod
go build -trimpath -o "$REPO/image/cache/barpencil-native" ./cmd/barpencil
case "$ARCH" in
  server) mkdir -p "$REPO/server/bin"
          GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$REPO/server/bin/barpencil" ./cmd/barpencil ;;
  native) cp "$REPO/image/cache/barpencil-native" "$REPO/pianod/bin/barpencil" ;;
  arm)    GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -ldflags="-s -w" -o "$REPO/pianod/bin/barpencil" ./cmd/barpencil ;;
  arm64|amd64) GOOS=linux GOARCH=$ARCH go build -trimpath -ldflags="-s -w" -o "$REPO/pianod/bin/barpencil" ./cmd/barpencil ;;
  *) echo "arch is arm64, arm, amd64, native or server" >&2; exit 1 ;;
esac
cp "$SRC/backend/barpencil/testdata/beats.json" "$REPO/server/web-test/beats.json"
echo "barpencil $PIN ($ARCH); native: image/cache/barpencil-native"
