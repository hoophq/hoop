#!/usr/bin/env bash
# The fixture for both servers: one key of each reply shape the lane masks.
#
# The redisseed service runs this once, inside the compose network. It writes
# to redis and valkey DIRECTLY, not through the relay: the values are the
# email addresses the lanes mask, and a write through a lane would put them
# in the audit trail. Run it again with:
#
#   docker compose -f docker-compose.yml -f redis/docker-compose.redis.yml run --rm redisseed
#
# Each key is deleted first, so a second run leaves one copy of the list and
# one stream entry.
set -euo pipefail

CA="${REDIS_CA:-/certs/ca.crt}"

seed() {
    local name=$1
    shift
    local cli=(redis-cli --no-auth-warning -a apppass "$@")

    "${cli[@]}" DEL customer:1:email customer:1 recent:emails events feature_flags >/dev/null
    "${cli[@]}" SET customer:1:email ada@example.com >/dev/null
    "${cli[@]}" HSET customer:1 name 'Ada Lovelace' email ada@example.com plan pro >/dev/null
    "${cli[@]}" RPUSH recent:emails grace@example.com alan@example.com >/dev/null
    "${cli[@]}" XADD events '*' email ada@example.com action login >/dev/null
    "${cli[@]}" SET feature_flags '{"beta":true}' >/dev/null

    # redis-cli exits 0 when the server answers with an error, so read one
    # key back instead of trusting the exit codes above.
    if [ "$("${cli[@]}" GET customer:1:email)" != "ada@example.com" ]; then
        echo "seed: $name did not take the fixture" >&2
        exit 1
    fi
    echo "seed: $name ready"
}

seed redis  -h redis  -p 6379 --tls --cacert "$CA"
seed valkey -h valkey -p 6379
