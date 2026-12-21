#!/usr/bin/env bash
#
# Verifies the credential-swap overlay: a client with no password logs in and
# the database sees the pool's role, the shared role cannot be escaped, the
# lane's guardrail still applies, and the audit trail names the credential.
#
#   cd deploy/docker-compose/envoy-stack && ./run.sh --rebuild
#   docker compose -f docker-compose.yml -f credentials/docker-compose.credentials.yml up -d --build --wait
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
PGOPTS="host=envoy port=5432 dbname=appdb sslmode=require user=$PGUSER_ANY"
pg() { dc exec -T client psql -w "$PGOPTS" "$@" 2>&1; }

if ! curl -sf http://localhost:19000/healthz >/dev/null; then
    echo "hoop-inspect is not up. From the envoy-stack directory:" >&2
    echo "  docker compose -f docker-compose.yml -f credentials/docker-compose.credentials.yml up -d --build --wait" >&2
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

# ------------------------------------------------------- 4. the audit trail
c_step "4. The audit trail names the credential"
sleep 1
LOG="$(dc logs hoop-inspect --no-log-prefix --since "$CHECK_START" 2>&1)"
START="$(grep '"kind":"session_start"' <<<"$LOG" | grep '"connection":"appdb"' | grep "\"principal\":\"$PGUSER_ANY\"" | tail -1)"
if [[ -n "$START" ]] && grep -q '"credential":"rw"' <<<"$START" && grep -q '"upstream_user":"appuser"' <<<"$START" \
   && ! grep -qE '"identity_[a-z_]+":' <<<"$START"; then
    ok "session_start: principal $PGUSER_ANY, credential rw, upstream_user appuser"
else
    bad "session_start metadata is not credential and upstream_user alone: ${START:-<none>}"
fi

# ---------------------------------------------------------- 5. no secret
c_step "5. No password is in the sidecar's log"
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
