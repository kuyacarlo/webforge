#!/bin/sh
# Assembles the WebForge runtime dir that the engine mounts read-only at
# /opt/webforge in every workspace:
#   <outdir>/bin/webforge-agent   static Go agent
#   <outdir>/bin/start, bin/hook  POSIX sh launch + hook-status scripts
#   <outdir>/openvscode-server/   pinned upstream release
# Usage: scripts/build-runtime.sh <outdir>
# Env: WEBFORGE_ARCH (amd64|arm64, default amd64), WEBFORGE_CACHE_DIR.
# Idempotent: the tarball is cached and only re-extracted on a version change.
set -eu

die() { echo "build-runtime: $*" >&2; exit 1; }
[ $# -eq 1 ] || die "usage: $0 <outdir>"

# Pinned openvscode-server release; sha256 values are GitHub's asset digests.
OVS_VERSION=1.109.5
ARCH=${WEBFORGE_ARCH:-amd64}
case $ARCH in
  amd64) OVS_ARCH=x64;   OVS_SHA256=b433bf4f0227321a7014d8460d10a8f958adc0f45aa79bd889e84e65e8f88363 ;;
  arm64) OVS_ARCH=arm64; OVS_SHA256=36d9c14036489b63de84ebace837fcacf7e60e669a0dc715802c5443684ea4dc ;;
  *) die "unsupported WEBFORGE_ARCH $ARCH" ;;
esac

REPO=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$1"
OUT=$(cd "$1" && pwd)
CACHE=${WEBFORGE_CACHE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/webforge}
NAME=openvscode-server-v$OVS_VERSION-linux-$OVS_ARCH
TARBALL=$CACHE/$NAME.tar.gz
URL=https://github.com/gitpod-io/openvscode-server/releases/download/openvscode-server-v$OVS_VERSION/$NAME.tar.gz

# 1. Download the IDE once into the cache and verify it.
verify() { echo "$OVS_SHA256  $1" | sha256sum -c --status; }
if [ ! -f "$TARBALL" ] || ! verify "$TARBALL"; then
  mkdir -p "$CACHE"
  echo "build-runtime: downloading $NAME"
  curl -fsSL --retry 3 -o "$TARBALL.part" "$URL"
  verify "$TARBALL.part" || { rm -f "$TARBALL.part"; die "checksum mismatch for $URL"; }
  mv "$TARBALL.part" "$TARBALL"
fi

# 2. Static agent binary and scripts.
mkdir -p "$OUT/bin"
(cd "$REPO" && CGO_ENABLED=0 GOOS=linux GOARCH=$ARCH \
  go build -buildvcs=false -trimpath -ldflags='-s -w' -o "$OUT/bin/webforge-agent.tmp" ./cmd/agent)
mv -f "$OUT/bin/webforge-agent.tmp" "$OUT/bin/webforge-agent"
for f in start hook; do
  install -m 0755 "$REPO/runtime/bin/$f" "$OUT/bin/$f"
done

# 3. Extract the IDE when missing or a different version. Only a dir stamped
#    by this script is ever replaced.
IDE=$OUT/openvscode-server
STAMP=$IDE/.webforge-version
if [ "$(cat "$STAMP" 2>/dev/null || true)" != "$NAME" ]; then
  if [ -e "$IDE" ] && [ ! -f "$STAMP" ]; then
    die "$IDE exists but was not built by this script; move it away first"
  fi
  rm -rf "$IDE.tmp"
  mkdir "$IDE.tmp"
  tar -xzf "$TARBALL" -C "$IDE.tmp" --strip-components=1
  echo "$NAME" > "$IDE.tmp/.webforge-version"
  rm -rf "$IDE"
  mv "$IDE.tmp" "$IDE"
fi

# Readable by any container uid (rootless Podman maps owners unpredictably).
chmod -R a+rX "$OUT"
echo "build-runtime: $OUT ready ($NAME, agent $ARCH)"
