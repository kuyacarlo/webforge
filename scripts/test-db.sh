#!/usr/bin/env bash
# Start a throwaway Postgres for tests and print the DSN to export as WEBFORGE_TEST_DATABASE_URL.
set -euo pipefail
name=${WEBFORGE_TEST_DB_NAME:-webforge-test-pg}
port=${WEBFORGE_TEST_DB_PORT:-55432}
if ! podman container exists "$name"; then
  podman run -d --name "$name" -e POSTGRES_PASSWORD=webforge -e POSTGRES_USER=webforge -e POSTGRES_DB=webforge \
    -p "127.0.0.1:${port}:5432" docker.io/library/postgres:17-alpine >/dev/null
fi
podman start "$name" >/dev/null
for _ in $(seq 1 30); do podman exec "$name" pg_isready -U webforge >/dev/null 2>&1 && break; sleep 1; done
echo "postgres://webforge:webforge@127.0.0.1:${port}/webforge?sslmode=disable"
