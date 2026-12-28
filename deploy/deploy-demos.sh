#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
outpost_root="$(cd "$root/../outpost" && pwd)"
demo_host="${WEBFORGE_DEMO_HOST:-andromeda}"
demo_hostname="${WEBFORGE_DEMO_HOSTNAME:-andromeda.netbird.cloud}"
ssh_config="${SSH_CONFIG:-$HOME/.ssh/config}"
temp_dir="$(mktemp -d)"
remote_dir="/tmp/webforge-uidev-deploy"

trap 'rm -rf "$temp_dir"' EXIT

for command in go npx pnpm ssh scp; do
  command -v "$command" >/dev/null || { echo "Missing required command: $command" >&2; exit 1; }
done

ssh_opts=(-F "$ssh_config" -o "HostName=$demo_hostname")

echo "Deploying WebForge demo service"
(
  cd "$root"
  CGO_ENABLED=0 GOFLAGS=-buildvcs=false go build -trimpath -ldflags='-s -w' -o "$temp_dir/webforge-uidev" ./cmd/webforge-uidev
)
ssh "${ssh_opts[@]}" "$demo_host" "mkdir -p '$remote_dir'"
scp "${ssh_opts[@]}" \
  "$temp_dir/webforge-uidev" \
  "$root/deploy/Containerfile.uidev.runtime" \
  "$root/deploy/quadlet/webforge-uidev.container" \
  "$demo_host:$remote_dir/"
ssh "${ssh_opts[@]}" "$demo_host" \
  "podman build -f '$remote_dir/Containerfile.uidev.runtime' -t localhost/webforge-uidev:latest '$remote_dir'"
ssh "${ssh_opts[@]}" "$demo_host" \
  "install -D -m 0644 '$remote_dir/webforge-uidev.container' ~/.config/containers/systemd/webforge-uidev.container"
ssh "${ssh_opts[@]}" "$demo_host" 'systemctl --user daemon-reload'
ssh "${ssh_opts[@]}" "$demo_host" 'systemctl --user restart webforge-uidev.service'

echo "Deploying WebForge landing and /app route"
(
  cd "$root/site"
  pnpm run build
  npx --yes wrangler@4.169.1 deploy
)

echo "Deploying Outpost landing and console demos"
pnpm --dir "$outpost_root" deploy:outpost

echo "All demo deployments completed"
