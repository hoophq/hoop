#!/usr/bin/env bash
#
# Walks the Redis and Valkey lanes of the envoy-stack.
#
#   redisclient ──plaintext──> envoy:6379 ──tcp──> hoop-inspect ──TLS──> redis
#   redisclient ──plaintext──> envoy:6380 ──tcp──> hoop-inspect ──tcp──> valkey
#
# Prereqs, from the envoy-stack directory:
#   ./run.sh
#   docker compose -f docker-compose.yml -f redis/docker-compose.redis.yml up -d --wait
#
# The lanes add no rules of their own. Everything below is the process's ONE
# guardrail rule (no-cpf-in-query) and ONE mask rule (emails), inherited
# from the defaults exactly as the postgres and HTTP lanes inherit them.
#
# Each section checks its own result; the script exits 1 if any check fails.

set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

hr()   { printf '\033[2m%s\033[0m\n' "----------------------------------------------------------------"; }
h()    { printf '\n\033[1;36m%s\033[0m\n' "$*"; hr; }
note() { printf '\033[2m%s\033[0m\n' "$*"; }
FAILED=0
ok()   { printf '  \033[32mok\033[0m    %s\n' "$*"; }
bad()  { printf '  \033[31mFAIL\033[0m  %s\n' "$*"; FAILED=1; }
show() { printf '%s\n' "$1" | sed 's/^/  /'; }
has()  { printf '%s' "$1" | grep -qF -- "$2"; }

COMPOSE="docker compose --progress quiet -f docker-compose.yml -f redis/docker-compose.redis.yml"
# --no-auth-warning, so the CLI does not print its password warning. stdout
# is not a TTY here, so redis-cli prints raw replies: one value per line, and
# an error as its text with no "(error)" prefix.
CLI="$COMPOSE exec -T redisclient redis-cli --no-auth-warning -a apppass"

# Set per lane by walk().
PORT=""
DIRECT=""
# One command through the lane.
lane()    { $CLI -h envoy -p "$PORT" "$@" 2>&1 </dev/null; }
# Commands on stdin through the lane, on one connection.
session() { $CLI -h envoy -p "$PORT" "$@" 2>&1; }
# One command straight to the server, not through the relay.
direct()  { $CLI $DIRECT "$@" 2>&1 </dev/null; }

if ! curl -sf http://localhost:19000/healthz >/dev/null; then
    echo "hoop-inspect is not healthy. Bring the overlay up first:" >&2
    echo "  ./run.sh && $COMPOSE up -d --wait" >&2
    exit 1
fi

DEMO_START=$(date -u +%Y-%m-%dT%H:%M:%SZ)
sleep 1

walk() {
    local NAME=$1 LANE=$2 OUT RAW RC
    PORT=$3
    DIRECT=$4

    # --------------------------------------------------------------- reach
    h "$NAME / reach -- lane \"$LANE\", envoy:$PORT"
    note "Envoy forwarded this as opaque TCP: tcp_proxy, not redis_proxy, so"
    note "one client connection is one upstream connection. redis-cli sent"
    note "AUTH first; the relay forwarded the client's own credential."
    OUT=$(lane PING)
    show "$OUT"
    if [ "$OUT" = "PONG" ]; then ok "PING answers PONG through the lane"; else bad "PING: $OUT"; fi

    # -------------------------------------------------------------- masked
    h "$NAME / masked -- the one mask rule, on a third protocol"
    note "emails is an ENTITY rule: alcatraz reads every bulk string of a reply"
    note "and the codec writes the new length before the new value. The server"
    note "still holds the address; only the reply through the lane changes."
    OUT=$(lane GET customer:1:email)
    RAW=$(direct GET customer:1:email)
    printf '  through the lane: %s\n' "$OUT"
    printf '  from the server:  %s\n' "$RAW"
    if [ -n "$OUT" ] && ! has "$OUT" 'ada@example.com' && [ "$RAW" = "ada@example.com" ]; then
        ok "GET: masked through the lane, cleartext on the server"
    else
        bad "GET customer:1:email: lane=$OUT server=$RAW"
    fi

    note ""
    note "A hash: the email field is rewritten, the other fields are not."
    OUT=$(lane HGETALL customer:1)
    show "$OUT"
    if has "$OUT" 'Ada Lovelace' && has "$OUT" 'pro' && ! has "$OUT" 'ada@example.com'; then
        ok "HGETALL (RESP2): name and plan kept, email masked"
    else
        bad "HGETALL customer:1 (RESP2): $OUT"
    fi

    note ""
    note "The same read after HELLO 3. RESP3 returns a map, not a flat array."
    OUT=$(lane -3 HGETALL customer:1)
    show "$OUT"
    if has "$OUT" 'Ada Lovelace' && has "$OUT" 'pro' && ! has "$OUT" 'ada@example.com'; then
        ok "HGETALL (RESP3): name and plan kept, email masked"
    else
        bad "HGETALL customer:1 (RESP3): $OUT"
    fi

    note ""
    note "A list and a stream: nested arrays, every bulk string is read."
    OUT=$(lane LRANGE recent:emails 0 -1)
    show "$OUT"
    if [ "$(printf '%s\n' "$OUT" | grep -c .)" = 2 ] && ! has "$OUT" '@example.com'; then
        ok "LRANGE: two elements, no address"
    else
        bad "LRANGE recent:emails: $OUT"
    fi
    OUT=$(lane XRANGE events - +)
    show "$OUT"
    if has "$OUT" 'login' && ! has "$OUT" '@example.com'; then
        ok "XRANGE: action kept, no address"
    else
        bad "XRANGE events: $OUT"
    fi

    # -------------------------------------------------------------- denied
    h "$NAME / denied -- the one guardrail rule, on a third protocol"
    note "no-cpf-in-query is a top-level default, so the rule that refused the"
    note "postgres DELETE and the HTTP query string refuses this too. The reply"
    note "is a RESP error, -NOPERM with the operator's message; the relay then"
    note "closes that connection."
    direct DEL customer:2:taxid >/dev/null
    OUT=$(lane SET customer:2:taxid 529.982.247-25)
    show "$OUT"
    if has "$OUT" 'NOPERM'; then ok "SET with a taxpayer id got NOPERM"; else bad "denial: $OUT"; fi
    note ""
    note "Proof nothing was written, read straight from the server:"
    RAW=$(direct EXISTS customer:2:taxid)
    if [ "$RAW" = "0" ]; then
        ok "customer:2:taxid does not exist"
    else
        bad "EXISTS customer:2:taxid = ${RAW:-?} -- the SET reached the server"
    fi

    # ------------------------------------------------------------- allowed
    h "$NAME / allowed -- a denial ends one connection, not the lane"
    OUT=$(lane SET customer:2:name Grace)
    RAW=$(lane GET customer:2:name)
    printf '  SET: %s\n  GET: %s\n' "$OUT" "$RAW"
    if [ "$OUT" = "OK" ] && [ "$RAW" = "Grace" ]; then
        ok "SET succeeds and reads back"
    else
        bad "SET/GET customer:2:name: $OUT / $RAW"
    fi

    note ""
    note "Three commands on one connection; each reply belongs to its command."
    OUT=$(printf 'SET a 1\nINCR a\nGET a\n' | session)
    show "$OUT"
    if [ "$OUT" = $'OK\n2\n2' ]; then ok "SET, INCR, GET returned OK, 2, 2"; else bad "pipeline: $OUT"; fi

    note ""
    note "A transaction. MULTI, EXEC and DISCARD are begin, commit and rollback"
    note "in the audit trail. EXEC returns one array with the queued replies."
    OUT=$(printf 'MULTI\nSET customer:2:plan pro\nEXEC\n' | session)
    show "$OUT"
    RAW=$(direct GET customer:2:plan)
    if [ "$OUT" = $'OK\nQUEUED\nOK' ] && [ "$RAW" = "pro" ]; then
        ok "MULTI, SET, EXEC returned OK, QUEUED and the EXEC array; the key is set"
    else
        bad "transaction: $OUT (server holds: $RAW)"
    fi

    # ------------------------------------------------------------- refused
    h "$NAME / refused -- a stream the relay does not inspect"
    note "MONITOR turns the connection into a feed of every other client's"
    note "commands. The relay closes the session instead of forwarding it."
    OUT=$($COMPOSE exec -T redisclient timeout 5 \
        redis-cli --no-auth-warning -a apppass -h envoy -p "$PORT" MONITOR 2>&1 </dev/null)
    RC=$?
    show "${OUT:-(no output)}"
    if [ "$RC" = 124 ]; then
        bad "MONITOR was still open after 5 seconds"
    elif [ "$RC" != 0 ] || printf '%s' "$OUT" | grep -qi 'NOPERM\|ERR\|error\|closed'; then
        ok "MONITOR ended the session (redis-cli exit $RC)"
    else
        bad "MONITOR returned with no error: $OUT"
    fi
    OUT=$(lane PING)
    if [ "$OUT" = "PONG" ]; then ok "a new connection after it answers PONG"; else bad "PING after MONITOR: $OUT"; fi
}

walk "REDIS"  cache 6379 "-h redis -p 6379 --tls --cacert /certs/ca.crt"
walk "VALKEY" kv    6380 "-h valkey -p 6379"

# ------------------------------------------------------------------- audit
h "AUDIT / what hoop-inspect recorded"
note "The fixture was seeded directly, so no address ever crossed a lane in a"
note "command. read-audit.py fails if a masked address is in the trail."
sleep 1
LOGS=$($COMPOSE logs hoop-inspect --since "$DEMO_START" 2>/dev/null)
printf '%s\n' "$LOGS" | ./sidecar/read-audit.py || FAILED=1
DENIED=$(printf '%s\n' "$LOGS" | grep '"kind":"violation"' | grep -c '"protocol":"redis"')
if [ "$DENIED" -ge 1 ]; then
    ok "$DENIED redis violation event(s) for the taxpayer id denials"
else
    bad "no redis violation event in the audit trail"
fi

h "Summary"
cat <<'EOF'
  Same process, same two rules, third protocol, two servers. Envoy saw a
  byte count. hoop-inspect masked Redis and Valkey replies in RESP2 and
  RESP3 and refused a command with the rules that already guard appdb and
  httpbin. redis required TLS on the independently verified upstream hop.
EOF
exit "$FAILED"
