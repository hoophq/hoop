#!/usr/bin/env bash
# Starts a local PingFederate container using Ping's getting-started profile.
# Requires PING_IDENTITY_DEVOPS_USER and PING_IDENTITY_DEVOPS_KEY in the
# environment or in the repository .env file.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
ENV_FILE="${ENV_FILE:-$REPO_ROOT/.env}"
CONTAINER_NAME="${PINGFED_CONTAINER:-pingfederate}"

if [ -z "${PING_IDENTITY_DEVOPS_USER:-}" ] && [ -f "$ENV_FILE" ]; then
  PING_IDENTITY_DEVOPS_USER="$(grep -E '^PING_IDENTITY_DEVOPS_USER=' "$ENV_FILE" | head -1 | cut -d= -f2- | tr -d '"' || true)"
fi
if [ -z "${PING_IDENTITY_DEVOPS_KEY:-}" ] && [ -f "$ENV_FILE" ]; then
  PING_IDENTITY_DEVOPS_KEY="$(grep -E '^PING_IDENTITY_DEVOPS_KEY=' "$ENV_FILE" | head -1 | cut -d= -f2- | tr -d '"' || true)"
fi

if [ -z "${PING_IDENTITY_DEVOPS_USER:-}" ] || [ -z "${PING_IDENTITY_DEVOPS_KEY:-}" ]; then
  echo "error: set PING_IDENTITY_DEVOPS_USER and PING_IDENTITY_DEVOPS_KEY (env or $ENV_FILE)" >&2
  echo "register a free evaluation key at https://www.pingidentity.com/en/try-ping.html" >&2
  exit 1
fi

export PING_IDENTITY_DEVOPS_USER PING_IDENTITY_DEVOPS_KEY

docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
docker run -d --name "$CONTAINER_NAME" \
  -e PING_IDENTITY_ACCEPT_EULA=YES \
  -e PING_IDENTITY_DEVOPS_USER \
  -e PING_IDENTITY_DEVOPS_KEY \
  -e SERVER_PROFILE_URL=https://github.com/pingidentity/pingidentity-server-profiles.git \
  -e SERVER_PROFILE_PATH=getting-started/pingfederate \
  -p 9999:9999 -p 9031:9031 \
  pingidentity/pingfederate:edge >/dev/null

echo "container $CONTAINER_NAME started; waiting for admin API on https://localhost:9999 (first pull is ~1 GB)..."
for _ in $(seq 1 180); do
  if curl -sk -u 'administrator:2FederateM0re' -H 'X-XSRF-Header: PingFederate' \
    https://localhost:9999/pf-admin-api/v1/version >/dev/null 2>&1; then
    echo "PingFederate is ready."
    echo "  admin:  https://localhost:9999/pingfederate/app  (administrator / 2FederateM0re)"
    echo "  issuer: https://localhost:9031/.well-known/openid-configuration"
    echo "next: run $(dirname "$0")/setup.sh"
    exit 0
  fi
  sleep 5
done

echo "error: PingFederate did not become ready in time; check 'docker logs $CONTAINER_NAME'" >&2
exit 1
