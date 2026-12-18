# syntax=docker/dockerfile:1
# WebForge control-plane image: webforge (API + proxy), forge-container,
# @devcontainers/cli, the docker CLI and the workspace runtime dir.
#
#   podman build -t localhost/webforge:latest .
#
# TODO(owner): published image name is undecided; localhost/webforge:latest is
# the local default used by deploy/compose.yaml, the Quadlets and install.sh.

# 1. Tailwind CSS, htmx and fonts, rebuilt so the image never embeds stale CSS.
FROM docker.io/library/node:22.23.4-bookworm-slim AS web
RUN npm install -g pnpm@10.13.1
WORKDIR /src
COPY design/design-system/ design/design-system/
COPY web/package.json web/pnpm-lock.yaml web/
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    cd web && pnpm install --frozen-lockfile
COPY web/ web/
COPY internal/web/ internal/web/
RUN cd web && pnpm run build
# Pinned devcontainers CLI, installed where the runtime stage expects it.
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    mkdir -p /opt/devcontainers-cli && cd /opt/devcontainers-cli && \
    echo '{"private":true}' > package.json && \
    pnpm add @devcontainers/cli@0.91.0

# 2. Go binaries and the runtime dir (static agent + pinned openvscode-server).
FROM docker.io/library/golang:1.26.10-bookworm AS build
ENV CGO_ENABLED=0 GOFLAGS=-buildvcs=false
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
COPY --from=web /src/internal/web/static/ internal/web/static/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags='-s -w' -o /out/bin/ ./cmd/webforge ./cmd/forge-container
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/root/.cache/webforge \
    WEBFORGE_CACHE_DIR=/root/.cache/webforge scripts/build-runtime.sh /out/runtime && \
    cd /out/runtime && find . -type f ! -name .webforge-image-runtime -print0 | sort -z | \
    xargs -0 sha256sum | sha256sum | cut -c1-64 > .webforge-image-runtime

# 3. Runtime: Node for @devcontainers/cli, git, CA certs, static docker CLI.
FROM docker.io/library/node:22.23.4-bookworm-slim
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates git && \
    rm -rf /var/lib/apt/lists/* && \
    useradd --system --uid 10001 --user-group --create-home --home-dir /home/webforge webforge && \
    mkdir -p /var/lib/webforge /etc/webforge && chown webforge:webforge /var/lib/webforge
# The docker CLI speaks the Docker API, which Docker and Podman's socket both serve.
COPY --from=docker.io/library/docker:29.9.3-cli /usr/local/bin/docker /usr/local/bin/docker
COPY --from=web /opt/devcontainers-cli/ /opt/devcontainers-cli/
RUN ln -s /opt/devcontainers-cli/node_modules/.bin/devcontainer /usr/local/bin/devcontainer
COPY --from=build /out/bin/ /usr/local/bin/
# Image copy of the runtime dir; the entrypoint syncs it to WEBFORGE_RUNTIME_DIR.
COPY --from=build /out/runtime/ /opt/webforge-runtime/

# Entrypoint, as root: sync the runtime dir onto the host-mounted
# WEBFORGE_RUNTIME_DIR (the engine bind-mounts it into workspaces by host path),
# then drop to the webforge user when the engine socket belongs to a non-root
# group (rootful Docker). On rootless Podman the socket is owned by container
# root, which maps to the unprivileged host user, so the process stays root.
COPY --chmod=0755 <<'EOF' /usr/local/bin/webforge-entrypoint
#!/bin/sh
set -eu
SRC=/opt/webforge-runtime
STAMP=.webforge-image-runtime
log() { echo "webforge-entrypoint: $*" >&2; }

# sync_runtime replaces bin/ and openvscode-server/ when the image copy changed.
# A directory not written by WebForge is left alone.
sync_runtime() {
	dst=$1
	want=$(cat "$SRC/$STAMP")
	[ "$(cat "$dst/$STAMP" 2>/dev/null || true)" != "$want" ] || return 0
	if [ -e "$dst/openvscode-server" ] && [ ! -f "$dst/openvscode-server/.webforge-version" ]; then
		log "$dst/openvscode-server was not built by WebForge; not syncing the runtime dir"
		return 0
	fi
	for d in bin openvscode-server; do
		rm -rf "$dst/$d.new" "$dst/$d.old"
		cp -a "$SRC/$d" "$dst/$d.new"
		if [ -e "$dst/$d" ]; then mv "$dst/$d" "$dst/$d.old"; fi
		mv "$dst/$d.new" "$dst/$d"
		rm -rf "$dst/$d.old"
	done
	chmod -R a+rX "$dst/bin" "$dst/openvscode-server"
	echo "$want" >"$dst/$STAMP"
	log "runtime dir synced to $dst"
}

dst=${WEBFORGE_RUNTIME_DIR:-}
if [ -z "$dst" ]; then
	log "WEBFORGE_RUNTIME_DIR is unset; workspaces get no IDE or agent"
elif [ -d "$dst" ] && [ -w "$dst" ]; then
	sync_runtime "$dst" || log "runtime sync to $dst failed"
else
	log "$dst is not a writable directory; mount the host runtime dir there"
fi

sock=/var/run/docker.sock
if [ "$(id -u)" = 0 ] && [ -S "$sock" ]; then
	gid=$(stat -c %g "$sock")
	if [ "$gid" != 0 ] && [ -n "$(find "$sock" -perm -g=rw)" ]; then
		data=${WEBFORGE_DATA_DIR:-/var/lib/webforge}
		mkdir -p "$data"
		[ "$(stat -c %u "$data")" = 10001 ] || chown -R webforge:webforge "$data"
		exec setpriv --reuid=10001 --regid=10001 --groups="10001,$gid" --inh-caps=-all \
			env HOME=/home/webforge "$@"
	fi
fi
exec "$@"
EOF

ENV DOCKER_HOST=unix:///var/run/docker.sock \
    WEBFORGE_LISTEN=:8080 \
    WEBFORGE_DATA_DIR=/var/lib/webforge
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/webforge-entrypoint"]
CMD ["webforge"]
