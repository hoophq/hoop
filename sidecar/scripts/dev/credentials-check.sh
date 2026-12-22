#!/usr/bin/env bash
#
# Verifies the credential-swap overlay: a client with no password logs in and
# the database sees the pool's role, the shared role cannot be escaped, the
# lane's guardrail still applies, a Vault secret logs in and outlives a Vault
# outage, a rotated SDS file is read at the next login and a broken one keeps
# the last valid secret, a per-person entry presents the owner's credential,
# and the audit trail names the person and the credential.
#
#   cd deploy/docker-compose/envoy-stack && ./run.sh --rebuild
#   docker compose -f docker-compose.yml -f credentials/docker-compose.credentials.yml up -d --build --wait --renew-anon-volumes
#   ./credentials-check.sh
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STACK="$(cd "$HERE/../../../deploy/docker-compose/envoy-stack" && pwd)"
cd "$STACK"

COMPOSE=(-f docker-compose.yml -f credentials/docker-compose.credentials.yml)
dc() { docker compose "${COMPOSE[@]}" "$@"; }

PASS=0; FAIL=0
c_step() { printf '\n\033[1;36m==>\033[0m \033[1m%s\033[0m\n' "$*"; }
ok()   { printf '\033[32m  PASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '\033[31m  FAIL\033[0m %s\n' "$*"; FAIL=$((FAIL+1)); }

# The login user is free: the lane asks the client for nothing. PGPASSWORD
# is not set, and -w makes psql fail instead of asking for a password.
PGUSER_ANY=whoever
# The owner config-credentials.yaml names: the person of every session.
OWNER=alice@acme.test
PGOPTS="host=envoy port=5432 dbname=appdb sslmode=require user=$PGUSER_ANY"
pg() { dc exec -T client psql -w "$PGOPTS" "$@" 2>&1; }

# Envoy has no listener for the appdb-vault and appdb-sds lanes: the client
# container reaches them on the compose network.
who_at() { dc exec -T client psql -w "host=hoop-inspect port=$1 dbname=appdb sslmode=require user=$PGUSER_ANY" -tAc "SELECT current_user" 2>&1; }
seed()   { dc run --rm --no-deps -T creds-seed /bin/sh -ec "$1"; }
sds_file() { # $1 user, $2 password: write beside, lock down, rename
    seed "printf '%s\n' 'resources:' '  - \"@type\": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.Secret' '    name: appdb' '    generic_secret:' '      secrets:' '        user: {inline_string: \"$1\"}' '        password: {inline_string: \"$2\"}' > /creds/sds/appdb.yaml.new && chown 10001:10001 /creds/sds/appdb.yaml.new && chmod 0400 /creds/sds/appdb.yaml.new && mv /creds/sds/appdb.yaml.new /creds/sds/appdb.yaml"
}

sidecar_log() { dc logs hoop-inspect --no-log-prefix --since "$CHECK_START" 2>&1; }
logged() { # $1 a text the sidecar logged since the check began
    for _ in 1 2 3 4 5; do
        grep -qF "$1" <<<"$(sidecar_log)" && return 0
        sleep 1
    done
    return 1
}

if ! curl -sf http://localhost:19000/healthz >/dev/null; then
    echo "hoop-inspect is not up. From the envoy-stack directory:" >&2
    echo "  docker compose -f docker-compose.yml -f credentials/docker-compose.credentials.yml up -d --build --wait --renew-anon-volumes" >&2
    exit 1
fi

# The client installs its packages at container start; the first psql after
# a fresh `up` can land before they are there.
for _ in $(seq 1 20); do
    dc exec -T client sh -c 'command -v psql' >/dev/null 2>&1 && break
    sleep 2
done

CHECK_START=$(date -u +%Y-%m-%dT%H:%M:%SZ)
sleep 1

# ----------------------------------------------------------- 1. the swap
c_step "1. A client with no password logs in, and the database sees the pool's role"
WHO="$(pg -tAc "SELECT current_user")"
if grep -q '^appuser$' <<<"$WHO"; then
    ok "user $PGUSER_ANY with no password: upstream user appuser"
else
    bad "expected appuser, got: $WHO"
fi

# ------------------------------------------------------- 2. the boundary
c_step "2. The shared role cannot be escaped"
ROLE="$(pg -tAc "SET ROLE app_ro")"
if grep -q 'SET' <<<"$ROLE" && ! grep -qiE 'not permitted|refused|denied' <<<"$ROLE"; then
    bad "SET ROLE went through on a pool lane: $ROLE"
else
    ok "SET ROLE refused inside the swapped session"
fi

# ------------------------------------------------------ 3. the guardrail
c_step "3. The lane's guardrail still applies"
DEL="$(pg -tAc 'DELETE FROM customers WHERE id = 1')"
if grep -q 'destructive statements are not permitted on appdb' <<<"$DEL"; then
    ok "DELETE refused by the lane's guardrail"
else
    bad "guardrail did not fire: $DEL"
fi

# ------------------------------------------------------ 4. a vault secret
c_step "4. A Vault secret logs in"
WHO="$(who_at 15433)"
if grep -q '^appuser$' <<<"$WHO"; then
    ok "lane appdb-vault: upstream user appuser, from secret/data/appdb"
else
    bad "expected appuser, got: $WHO"
fi

# ------------------------------------------------------ 5. a vault outage
# A read with a credential kept is bound to 3 s, so the login with Vault
# paused takes about that long.
c_step "5. A Vault outage keeps the last secret"
trap 'dc unpause vault >/dev/null 2>&1' EXIT
dc pause vault >/dev/null 2>&1
DOWN="$(who_at 15433)"
logged 'the store is down; the last credential read stays in use'
WARNED=$?
dc unpause vault >/dev/null 2>&1
UP="$(who_at 15433)"
if ! grep -q '^appuser$' <<<"$DOWN"; then
    bad "Vault paused: expected appuser, got: $DOWN"
elif (( WARNED != 0 )); then
    bad "Vault paused: the sidecar did not log that the store is down"
elif ! grep -q '^appuser$' <<<"$UP"; then
    bad "Vault back: expected appuser, got: $UP"
elif ! logged 'the store answers again'; then
    bad "Vault back: the sidecar did not log that the store answers again"
else
    ok "Vault paused: upstream user appuser from the last secret read; Vault back: read again"
fi

# --------------------------------------------------- 6. a rotated SDS file
c_step "6. A rotated SDS file is read at the next login"
BEFORE="$(who_at 15434)"
sds_file app_ro ro-secret
AFTER="$(who_at 15434)"
if ! grep -q '^appuser$' <<<"$BEFORE"; then
    bad "expected appuser, got: $BEFORE"
elif ! grep -q '^app_ro$' <<<"$AFTER"; then
    bad "file rotated: expected app_ro, got: $AFTER"
else
    ok "lane appdb-sds: upstream user appuser, then app_ro from the rotated file"
fi

# ---------------------------------------------------- 7. a broken SDS file
c_step "7. A broken SDS file keeps the last valid secret"
seed "printf 'not: [yaml' > /creds/sds/appdb.yaml"
BROKEN="$(who_at 15434)"
logged 'the SDS file is not valid; the last valid secret stays in use'
WARNED=$?
seed "rm /creds/sds/appdb.yaml"
GONE="$(who_at 15434)"
sds_file appuser apppass
BACK="$(who_at 15434)"
if ! grep -q '^app_ro$' <<<"$BROKEN"; then
    bad "file broken: expected app_ro, got: $BROKEN"
elif (( WARNED != 0 )); then
    bad "file broken: the sidecar did not log that the SDS file is not valid"
elif ! grep -q '^app_ro$' <<<"$GONE"; then
    bad "file removed: expected app_ro, got: $GONE"
elif ! grep -q '^appuser$' <<<"$BACK"; then
    bad "file valid again: expected appuser, got: $BACK"
else
    ok "file broken, then removed: upstream user app_ro; file valid again: appuser"
fi

# -------------------------------------------------- 8. a per-person entry
# The entry names /run/hoop-creds/sds/{person}.yaml, and the owner's file
# holds app_ro.
c_step "8. A per-person entry presents the owner's credential"
WHO="$(who_at 15435)"
if grep -q '^app_ro$' <<<"$WHO"; then
    ok "lane appdb-person: upstream user app_ro, from the file of $OWNER"
else
    bad "expected app_ro, got: $WHO"
fi

# ------------------------------------------------------- 9. the audit trail
c_step "9. The audit trail names the person and the credential"
sleep 1
LOG="$(sidecar_log)"
START="$(grep '"kind":"session_start"' <<<"$LOG" | grep '"connection":"appdb"' | grep "\"principal\":\"$OWNER\"" | tail -1)"
if [[ -n "$START" ]] && grep -q '"credential":"rw"' <<<"$START" && grep -q '"upstream_user":"appuser"' <<<"$START" \
   && grep -q "\"login_user\":\"$PGUSER_ANY\"" <<<"$START" && ! grep -qE '"identity_[a-z_]+":' <<<"$START"; then
    ok "session_start: principal $OWNER, login_user $PGUSER_ANY, credential rw, upstream_user appuser"
else
    bad "session_start does not name the owner, the login user, the credential and the upstream user: ${START:-<none>}"
fi

# --------------------------------------------------------- 10. no secret
c_step "10. No password is in the sidecar's log"
SECRETS="$(grep -cF -e apppass -e ro-secret <<<"$LOG")"
if [[ "$SECRETS" == "0" ]]; then
    ok "no password in the log"
else
    bad "$SECRETS line(s) of the log hold a password"
fi

# ------------------------------------------------------------------ verdict
printf '\n\033[1m%s\033[0m\n' "─────────────────────────────────────────────"
if (( FAIL == 0 )); then
    printf '\033[32m%d passed\033[0m\n' "$PASS"
else
    printf '\033[32m%d passed\033[0m, \033[31m%d failed\033[0m\n' "$PASS" "$FAIL"
fi
exit $(( FAIL > 0 ))
