#!/bin/sh
# WebForge installer. POSIX sh, safe to re-run: secrets in an existing .env
# are kept, edited webforge.yml/Caddyfile are never overwritten.
#
#   sh deploy/install.sh --domain example.com --email you@example.com \
#     --provider github --client-id ID --client-secret SECRET
#
# Run it from a checkout or release tarball (it copies files next to it).
set -eu

usage() {
	cat <<'EOF'
Usage: install.sh [options]

  --domain DOMAIN         apex domain; site at webforge.DOMAIN/, dashboard at webforge.DOMAIN/app, workspaces at *.ws.DOMAIN
  --dashboard-host HOST   dashboard host (default webforge.DOMAIN)
  --email EMAIL           ACME account email for TLS certificates
  --provider KIND         github | gitlab | forgejo | gitea (default github)
  --client-id ID          OAuth app client id
  --client-secret SECRET  OAuth app client secret
  --provider-url URL      provider base URL (required for forgejo and gitea)
  --mode MODE             quadlet | compose (default: quadlet when Podman + systemd)
  --image IMAGE           WebForge image (default localhost/webforge:latest)
  --dry-run               print what would happen, change nothing
  -y, --yes               never prompt; fail on missing values
  -h, --help              this help

Flags win over env vars of the same name (WEBFORGE_DOMAIN, ...), which win
over an existing .env, which wins over prompts.
EOF
}

say() { printf '%s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
have() { command -v "$1" >/dev/null 2>&1; }

# Argument parsing.
DRY_RUN=0 YES=0 MODE="" IMAGE_FLAG=""
F_DOMAIN="" F_DASH="" F_EMAIL="" F_PROVIDER="" F_ID="" F_SECRET="" F_URL=""
need_arg() { [ $# -ge 2 ] || die "$1 needs a value"; }
while [ $# -gt 0 ]; do
	case "$1" in
	--domain) need_arg "$@"; F_DOMAIN=$2; shift 2 ;;
	--dashboard-host) need_arg "$@"; F_DASH=$2; shift 2 ;;
	--email) need_arg "$@"; F_EMAIL=$2; shift 2 ;;
	--provider) need_arg "$@"; F_PROVIDER=$2; shift 2 ;;
	--client-id) need_arg "$@"; F_ID=$2; shift 2 ;;
	--client-secret) need_arg "$@"; F_SECRET=$2; shift 2 ;;
	--provider-url) need_arg "$@"; F_URL=$2; shift 2 ;;
	--mode) need_arg "$@"; MODE=$2; shift 2 ;;
	--image) need_arg "$@"; IMAGE_FLAG=$2; shift 2 ;;
	--dry-run) DRY_RUN=1; shift ;;
	-y | --yes) YES=1; shift ;;
	-h | --help) usage; exit 0 ;;
	*) usage >&2; die "unknown option: $1" ;;
	esac
done

# run executes a command, or prints it in dry-run mode.
run() {
	if [ "$DRY_RUN" = 1 ]; then
		say "+ $*"
	else
		"$@"
	fi
}

# Platform and engine checks. Dry-run tolerates a missing engine.
[ "$(uname -s)" = Linux ] || die "WebForge self-hosting needs Linux (found $(uname -s))"
SRC=$(cd "$(dirname "$0")" && pwd)
for f in compose.yaml Caddyfile webforge.example.yml quadlet/webforge.container; do
	[ -f "$SRC/$f" ] || die "missing $SRC/$f; run install.sh from the WebForge deploy directory"
done

ENGINE=""
if have podman; then
	ENGINE=podman
elif have docker; then
	ENGINE=docker
elif [ "$DRY_RUN" = 1 ]; then
	warn "no podman or docker found; assuming podman for the dry run"
	ENGINE=podman
else
	die "install Podman (preferred) or Docker first"
fi

if [ "$(id -u)" = 0 ]; then ROOT=1; else ROOT=0; fi

QUADLET_GEN=""
for g in /usr/libexec/podman/quadlet /usr/lib/podman/quadlet; do
	if [ -x "$g" ]; then QUADLET_GEN=$g; break; fi
done
if [ -z "$MODE" ]; then
	if [ "$ENGINE" = podman ] && [ -n "$QUADLET_GEN" ] && have systemctl; then MODE=quadlet; else MODE=compose; fi
fi
case "$MODE" in
quadlet) [ "$ENGINE" = podman ] || die "--mode quadlet needs Podman" ;;
compose) ;;
*) die "--mode must be quadlet or compose" ;;
esac

# Paths follow systemd's %E/%S/%t so the Quadlet units resolve the same files.
if [ "$ROOT" = 1 ]; then
	CONFIG_DIR=/etc/webforge
	STATE_DIR=/var/lib/webforge
	UNIT_DIR=/etc/containers/systemd
	SYSTEMCTL="systemctl"
	RUN_DIR=/run
else
	CONFIG_DIR=${XDG_CONFIG_HOME:-$HOME/.config}/webforge
	STATE_DIR=${XDG_STATE_HOME:-$HOME/.local/state}/webforge
	UNIT_DIR=${XDG_CONFIG_HOME:-$HOME/.config}/containers/systemd
	SYSTEMCTL="systemctl --user"
	RUN_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
fi
RUNTIME_DIR=$STATE_DIR/runtime
case "$ENGINE" in
podman) SOCKET=$RUN_DIR/podman/podman.sock ;;
docker) SOCKET=/var/run/docker.sock ;;
esac
ENV_FILE=$CONFIG_DIR/.env
CADDY_ENV=$CONFIG_DIR/caddy.env
PG_ENV=$CONFIG_DIR/postgres.env

# old_in reads a value from an existing env file (unquoted KEY=VALUE lines).
old_in() {
	[ -f "$1" ] || return 0
	sed -n "s/^$2=//p" "$1" | tail -n 1
}
old() { old_in "$ENV_FILE" "$1"; }

# pick: flag > env var > existing .env.
pick() {
	if [ -n "$1" ]; then printf '%s' "$1"; return; fi
	eval "_v=\${$2:-}"
	# shellcheck disable=SC2154 # _v is set by eval
	if [ -n "$_v" ]; then printf '%s' "$_v"; return; fi
	old "$2"
}

# ask prompts for a missing value unless --yes or no terminal.
ask() {
	_var=$1 _prompt=$2 _secret=${3:-0}
	eval "_cur=\${$_var}"
	# shellcheck disable=SC2154 # _cur is set by eval
	[ -z "$_cur" ] || return 0
	if [ "$YES" = 1 ] || [ ! -t 0 ]; then return 0; fi
	printf '%s: ' "$_prompt" >&2
	if [ "$_secret" = 1 ]; then stty -echo 2>/dev/null || true; fi
	IFS= read -r _ans || _ans=""
	if [ "$_secret" = 1 ]; then stty echo 2>/dev/null || true; printf '\n' >&2; fi
	eval "$_var=\$_ans"
}

# plain rejects values .env cannot hold: podman keeps quotes, compose expands $.
plain() {
	case "$2" in
	*[[:space:]\"\'\$\`\\]*) die "$1 must not contain spaces, quotes, \$, backticks or backslashes" ;;
	esac
}

lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }
upper() { printf '%s' "$1" | tr '[:lower:]' '[:upper:]'; }

# Hostnames.
DOMAIN=$(pick "$F_DOMAIN" WEBFORGE_DOMAIN)
ask DOMAIN "Domain (public site at webforge.<domain>/, dashboard at webforge.<domain>/app)"
DOMAIN=$(lower "$DOMAIN")
[ -n "$DOMAIN" ] || die "--domain is required"
printf '%s' "$DOMAIN" | grep -Eq '^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$' ||
	die "--domain must be a bare domain like example.com"

DASH=$(lower "$(pick "$F_DASH" WEBFORGE_DASHBOARD_HOST)")
[ -n "$DASH" ] || DASH=webforge.$DOMAIN
case "$DASH" in
"$DOMAIN" | *."$DOMAIN") ;;
*) die "--dashboard-host must be $DOMAIN or a subdomain of it" ;;
esac
case "$DASH" in *.ws."$DOMAIN" | ws."$DOMAIN") die "--dashboard-host must not be under ws.$DOMAIN" ;; esac

EMAIL=$(pick "$F_EMAIL" WEBFORGE_ACME_EMAIL)
ask EMAIL "Email for TLS certificate notices"
case "$EMAIL" in *?@?*.?*) ;; *) die "--email is required (ACME account email)" ;; esac

# One OAuth provider at install time; add more in .env later.
PROVIDER=$F_PROVIDER
if [ -z "$PROVIDER" ]; then
	for k in GITHUB GITLAB FORGEJO GITEA; do
		if [ -n "$(pick "" "WEBFORGE_${k}_CLIENT_ID")" ]; then
			PROVIDER=$(lower "$k")
			break
		fi
	done
fi
PROVIDER=${PROVIDER:-github}
case "$PROVIDER" in github | gitlab | forgejo | gitea) ;; *) die "--provider must be github, gitlab, forgejo or gitea" ;; esac
PK=$(upper "$PROVIDER")
CLIENT_ID=$(pick "$F_ID" "WEBFORGE_${PK}_CLIENT_ID")
CLIENT_SECRET=$(pick "$F_SECRET" "WEBFORGE_${PK}_CLIENT_SECRET")
PROVIDER_URL=$(pick "$F_URL" "WEBFORGE_${PK}_URL")
if [ -z "$CLIENT_ID" ] || [ -z "$CLIENT_SECRET" ]; then
	say "Create a $PROVIDER OAuth app with callback URL https://$DASH/app/auth/callback"
fi
ask CLIENT_ID "$PROVIDER OAuth client id"
ask CLIENT_SECRET "$PROVIDER OAuth client secret" 1
case "$PROVIDER" in forgejo | gitea) ask PROVIDER_URL "$PROVIDER base URL (https://...)" ;; esac
if [ -z "$CLIENT_ID" ] || [ -z "$CLIENT_SECRET" ]; then
	die "--client-id and --client-secret are required"
fi
case "$PROVIDER:$PROVIDER_URL" in
forgejo: | gitea:) die "--provider-url is required for $PROVIDER" ;;
*:http://?* | *:https://?* | github: | gitlab:) ;;
*) die "--provider-url must start with http:// or https://" ;;
esac
plain "--email" "$EMAIL"
plain "--client-id" "$CLIENT_ID"
plain "--client-secret" "$CLIENT_SECRET"
plain "--provider-url" "$PROVIDER_URL"

IMAGE=$(pick "$IMAGE_FLAG" WEBFORGE_IMAGE)
IMAGE=${IMAGE:-localhost/webforge:latest}
plain "--image" "$IMAGE"

# Secrets: reuse what exists (the key decrypts stored tokens), else generate.
rand_b64() { dd if=/dev/urandom bs=32 count=1 2>/dev/null | base64 | tr -d '\n'; }
rand_hex() { dd if=/dev/urandom bs=24 count=1 2>/dev/null | od -An -tx1 | tr -d ' \n'; }
SECRET_KEY=$(old WEBFORGE_SECRET_KEY)
[ -n "$SECRET_KEY" ] || SECRET_KEY=$(rand_b64)
# The database keeps its first password, so read it from either file.
PG_PASSWORD=$(old POSTGRES_PASSWORD)
[ -n "$PG_PASSWORD" ] || PG_PASSWORD=$(old_in "$PG_ENV" POSTGRES_PASSWORD)
if [ -n "$PG_PASSWORD" ]; then
	say "postgres password: kept from the existing install"
else
	PG_PASSWORD=$(rand_hex)
	say "postgres password: generated"
fi

# write_file copies stdin to a path atomically, or reports it in dry-run.
write_file() {
	_dest=$1 _mode=${2:-644}
	if [ "$DRY_RUN" = 1 ]; then
		say "would write $_dest"
		cat >/dev/null
		return 0
	fi
	_tmp=$_dest.tmp.$$
	(umask 077 && cat >"$_tmp")
	chmod "$_mode" "$_tmp"
	mv "$_tmp" "$_dest"
}

# copy_once installs a file only if it is missing, so local edits survive.
copy_once() {
	if [ -f "$2" ]; then
		say "keeping existing $2"
	else
		write_file "$2" <"$1"
	fi
}

MARKER="# --- your additions (kept on re-run) ---"
MANAGED=" WEBFORGE_DOMAIN WEBFORGE_DASHBOARD_HOST WEBFORGE_ACME_EMAIL WEBFORGE_SECRET_KEY POSTGRES_PASSWORD WEBFORGE_DATABASE_URL WEBFORGE_RUNTIME_DIR WEBFORGE_ENGINE_SOCKET WEBFORGE_IMAGE WEBFORGE_${PK}_CLIENT_ID WEBFORGE_${PK}_CLIENT_SECRET WEBFORGE_${PK}_URL "

# env_contents prints the new .env: managed keys, then the user's own lines.
env_contents() {
	cat <<EOF
# Written by install.sh. Add your own settings below the marker line.
WEBFORGE_DOMAIN=$DOMAIN
WEBFORGE_DASHBOARD_HOST=$DASH
WEBFORGE_ACME_EMAIL=$EMAIL
WEBFORGE_SECRET_KEY=$SECRET_KEY
POSTGRES_PASSWORD=$PG_PASSWORD
WEBFORGE_DATABASE_URL=postgres://webforge:$PG_PASSWORD@postgres:5432/webforge?sslmode=disable
WEBFORGE_RUNTIME_DIR=$RUNTIME_DIR
WEBFORGE_ENGINE_SOCKET=$SOCKET
WEBFORGE_IMAGE=$IMAGE
WEBFORGE_${PK}_CLIENT_ID=$CLIENT_ID
WEBFORGE_${PK}_CLIENT_SECRET=$CLIENT_SECRET
EOF
	[ -z "$PROVIDER_URL" ] || say "WEBFORGE_${PK}_URL=$PROVIDER_URL"
	say "$MARKER"
	[ -f "$ENV_FILE" ] || return 0
	sed -n "/^$MARKER\$/,\$p" "$ENV_FILE" | sed '1d' | while IFS= read -r line; do
		case "$MANAGED" in *" ${line%%=*} "*) ;; *) say "$line" ;; esac
	done
}

# caddy_env_contents prints caddy.env: hostnames, ACME email and the user's
# DNS token lines. App settings (WEBFORGE_*, POSTGRES_*) never reach Caddy.
caddy_env_contents() {
	cat <<EOF
# Written by install.sh for Caddy only; app secrets stay in .env.
# Put your DNS provider token (e.g. CLOUDFLARE_API_TOKEN=...) below the marker.
WEBFORGE_DOMAIN=$DOMAIN
WEBFORGE_DASHBOARD_HOST=$DASH
WEBFORGE_ACME_EMAIL=$EMAIL
EOF
	say "$MARKER"
	[ -f "$CADDY_ENV" ] || return 0
	sed -n "/^$MARKER\$/,\$p" "$CADDY_ENV" | sed '1d' | while IFS= read -r line; do
		case "${line%%=*}" in
		WEBFORGE_* | POSTGRES_*) ;;
		*) say "$line" ;;
		esac
	done
}

# pg_env_contents prints postgres.env: only what the Postgres image reads.
pg_env_contents() {
	cat <<EOF
# Written by install.sh for Postgres only; rewritten on every run.
POSTGRES_USER=webforge
POSTGRES_PASSWORD=$PG_PASSWORD
POSTGRES_DB=webforge
EOF
}

say "Installing WebForge: $MODE mode, $ENGINE, config in $CONFIG_DIR"
run mkdir -p "$CONFIG_DIR" "$RUNTIME_DIR"
run chmod 700 "$CONFIG_DIR"
env_contents | write_file "$ENV_FILE" 600
if [ "$DRY_RUN" = 1 ]; then
	say "  .env keys: $(env_contents | sed -n 's/^\([A-Z_0-9]*\)=.*/\1/p' | tr '\n' ' ')"
fi
caddy_env_contents | write_file "$CADDY_ENV" 600
if [ "$DRY_RUN" = 1 ]; then
	say "  caddy.env keys: $(caddy_env_contents | sed -n 's/^\([A-Z_0-9]*\)=.*/\1/p' | tr '\n' ' ')"
fi
pg_env_contents | write_file "$PG_ENV" 600
if [ "$DRY_RUN" = 1 ]; then
	say "  postgres.env keys: $(pg_env_contents | sed -n 's/^\([A-Z_0-9]*\)=.*/\1/p' | tr '\n' ' ')"
fi
copy_once "$SRC/webforge.example.yml" "$CONFIG_DIR/webforge.yml"
copy_once "$SRC/Caddyfile" "$CONFIG_DIR/Caddyfile"

# Engine socket: Podman serves the Docker API through a socket unit.
if [ "$ENGINE" = podman ] && have systemctl; then
	# shellcheck disable=SC2086 # SYSTEMCTL holds a command plus flag
	run $SYSTEMCTL enable --now podman.socket
fi

# Images: a localhost/ image must be built first; the rest are pulled.
case "$IMAGE" in
localhost/*)
	if [ "$DRY_RUN" = 0 ] && ! "$ENGINE" image inspect "$IMAGE" >/dev/null 2>&1; then
		warn "$IMAGE not found; build it first (podman build -t $IMAGE .), then re-run"
	fi
	;;
*) run "$ENGINE" pull "$IMAGE" ;;
esac
run "$ENGINE" pull docker.io/library/postgres:17-alpine
run "$ENGINE" pull docker.io/library/caddy:2

# Workspace base image: webforge.yml's defaults.image is built FROM locally.
# Build it from images/base when missing; a published name is pulled instead.
BASE_IMAGE=$(sed -n 's/^  image: *//p' "$CONFIG_DIR/webforge.yml" 2>/dev/null | head -1)
BASE_IMAGE=${BASE_IMAGE:-webforge/base:bookworm}
case "$BASE_IMAGE" in
localhost/* | webforge/*)
	if [ "$DRY_RUN" = 0 ] && ! "$ENGINE" image inspect "$BASE_IMAGE" >/dev/null 2>&1; then
		if [ -f "$SRC/images/base/Containerfile" ]; then
			run "$ENGINE" build -t "$BASE_IMAGE" -f "$SRC/images/base/Containerfile" "$SRC/images/base"
		else
			warn "workspace base image $BASE_IMAGE not found and no images/base/Containerfile in $SRC; workspaces will fail to build"
		fi
	fi
	;;
esac

# Start the stack: Quadlet units under systemd, or compose.
if [ "$MODE" = quadlet ]; then
	run mkdir -p "$UNIT_DIR"
	for u in "$SRC"/quadlet/*.container "$SRC"/quadlet/*.volume "$SRC"/quadlet/*.network; do
		name=$(basename "$u")
		sed "s|^Image=localhost/webforge:latest\$|Image=$IMAGE|" "$u" | write_file "$UNIT_DIR/$name"
	done
	# shellcheck disable=SC2086 # SYSTEMCTL holds a command plus flag
	run $SYSTEMCTL daemon-reload
	# shellcheck disable=SC2086
	run $SYSTEMCTL restart webforge-postgres.service webforge.service webforge-caddy.service
	if [ "$ROOT" = 0 ] && have loginctl; then
		run loginctl enable-linger "$(id -un)"
	fi
else
	write_file "$CONFIG_DIR/compose.yaml" <"$SRC/compose.yaml"
	if [ "$ENGINE" = docker ]; then
		set -- docker compose
	elif have podman-compose; then
		set -- podman-compose
	else
		set -- podman compose
	fi
	# Relative paths (.env, Caddyfile) resolve from the config dir.
	if [ "$DRY_RUN" = 1 ]; then
		say "+ cd $CONFIG_DIR && $* -f compose.yaml up -d"
	else
		(cd "$CONFIG_DIR" && "$@" -f compose.yaml up -d)
	fi
fi

# Rootless Podman cannot publish ports below 1024 by default.
if [ "$ENGINE" = podman ] && [ "$ROOT" = 0 ]; then
	start=$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start 2>/dev/null || echo 1024)
	if [ "$start" -gt 80 ]; then
		warn "rootless Podman cannot bind ports 80/443 (ip_unprivileged_port_start=$start). Fix:"
		warn "  echo net.ipv4.ip_unprivileged_port_start=80 | sudo tee /etc/sysctl.d/90-webforge.conf && sudo sysctl --system"
	fi
fi

cat <<EOF

Done.
  Dashboard:       https://$DASH/app
  OAuth callback:  https://$DASH/app/auth/callback
  DNS records:     $DASH and *.ws.$DOMAIN point to this server
  Wildcard TLS:    *.ws.$DOMAIN needs a DNS-01 provider block in $CONFIG_DIR/Caddyfile
                   and its token in $CADDY_ENV
EOF
