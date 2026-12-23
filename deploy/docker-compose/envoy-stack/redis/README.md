# Redis and Valkey lanes

An overlay on the stack in the parent directory: `redis:7.4` and
`valkey/valkey:8`, each behind a `protocol: redis` lane, beside the postgres
and HTTP ones. One codec reads both servers. The lanes add no rules; they
inherit the process's one guardrail rule and one mask rule and apply them to
a third protocol.

```
redisclient ──plaintext──> envoy :6379 ──tcp──> hoop-inspect :16379 ──TLS──> redis
 redis-cli                 tcp_proxy            redis codec                  redis:7.4

redisclient ──plaintext──> envoy :6380 ──tcp──> hoop-inspect :16380 ──tcp──> valkey
 redis-cli                 tcp_proxy            redis codec                  valkey:8
```

Both servers are standalone. Cluster mode is out of scope.

## Run it

```bash
./run.sh                                                                  # parent stack
docker compose -f docker-compose.yml -f redis/docker-compose.redis.yml up -d --wait
./redis/demo-redis.sh                                                     # exits 1 on any failed check
docker compose -f docker-compose.yml -f redis/docker-compose.redis.yml down -v
```

After a codec change in `../../../sidecar` or libhoop, rebuild the relay
first: `./run.sh --rebuild`.

Ports: `6390` on the host is Envoy's `:6379` (redis), and `6391` is Envoy's
`:6380` (valkey). Inside the compose network the client dials `envoy:6379`
and `envoy:6380`. The password for both servers is `apppass`.

The redis lane:

```bash
docker compose -f docker-compose.yml -f redis/docker-compose.redis.yml \
  exec -T redisclient redis-cli --no-auth-warning -a apppass \
  -h envoy -p 6379 HGETALL customer:1
```

The valkey lane:

```bash
docker compose -f docker-compose.yml -f redis/docker-compose.redis.yml \
  exec -T redisclient redis-cli --no-auth-warning -a apppass \
  -h envoy -p 6380 HGETALL customer:1
```

The `redisseed` service loads the fixture into both servers directly, not
through the relay. To load it again:

```bash
docker compose -f docker-compose.yml -f redis/docker-compose.redis.yml run --rm redisseed
```

## TLS split

- **Client leg.** Plaintext through Envoy's `tcp_proxy`, so the relay reads
  RESP. The listener is `tcp_proxy` and not Envoy's `redis_proxy` filter:
  `redis_proxy` terminates RESP and sends commands again on pooled upstream
  connections, so the relay would lose the state of each client connection
  (`AUTH`, `SELECT`, `MULTI`, pub/sub).
- **Upstream leg, redis.** Verified TLS. `redis` listens on TLS only
  (`--port 0 --tls-port 6379`). The lane sets `upstream_tls` with the
  generated demo CA and `server_name: redis`.
- **Upstream leg, valkey.** Plaintext. The lane has no `upstream_tls`.

Redis and Valkey TLS is TLS on connect. The relay completes the handshake
before the first RESP byte and rewrites nothing in-band. This is different
from MySQL, where the relay edits the greeting and sends an `SSLRequest`.

The relay forwards the client's own `AUTH`. It holds no upstream credential.

## What the lane reads

One RESP command is one statement.

| Command | Operation |
|---|---|
| a read (`GET`, `HGETALL`, `LRANGE`, `XRANGE`) | `select` |
| a write (`SET`, `HSET`, `DEL`, `INCR`) | `insert`, `update` or `delete`, from the command's Redis key specs |
| `FLUSHALL`, `FLUSHDB` | `truncate` |
| `MULTI`, `EXEC`, `DISCARD` | `begin`, `commit`, `rollback` |
| a script (`EVAL`, `EVALSHA`, `FCALL`) | `call` when every command it runs is named in the script text; `unknown` otherwise. Each named command is one more statement |
| a command the codec does not know, or a module command | `unknown` |

- **Relations.** The key names, lowercased, each with read or write access.
- **Metadata.** `redis.command` (uppercase, `FLUSHALL`), `redis.subcommand`
  (`SET` for `CONFIG SET`), `redis.key`, and `redis.category.<name>: "true"`
  for each Redis ACL category the command is in: `dangerous`, `admin`,
  `scripting`, `blocking`, `pubsub`, `transaction`, `connection`. A key is
  present only when the command is in that category. An `admin` command is
  always also `dangerous`.
- **Replies.** Every bulk string in a reply goes through the lane's masker,
  in RESP2 and in RESP3. The column name is the hash or stream field for
  `HGET`, `HMGET`, `HGETALL` and `XRANGE`, and the key for `GET`, `MGET` and
  `LRANGE`.
- **Denial.** The client reads `-NOPERM <operator message>`, then the relay
  closes the connection. `redis-cli` prints `(error) NOPERM <message>`.

## What the demo shows

The demo runs the same checks on each lane.

1. **Reached.** `PING` answers `PONG`.
2. **Masked.** `emails` is an entity rule, the process's one mask rule.
   `GET`, `HGETALL` (RESP2 and RESP3), `LRANGE` and `XRANGE` return no
   address. A direct read from the server returns the address.
3. **Denied.** `SET customer:2:taxid 529.982.247-25` is refused by
   `no-cpf-in-query`, the process's one guardrail rule, with `NOPERM`. A
   direct `EXISTS` proves it stopped at the relay.
4. **Allowed.** A new connection works. Three commands on one connection
   return `OK`, `2`, `2`. `MULTI`, `SET`, `EXEC` returns the `EXEC` array.
5. **Refused.** `MONITOR` closes the session in less than 5 seconds.
6. **Audited.** The trail holds a `violation` for the denial and no masked
   value.

## Rules

The overlay config stays inside the free tier: one guardrail rule and one
mask rule for the process. `config-redis.yaml` keeps this licensed example
as a comment on the `cache` lane:

```yaml
  - name: cache
    protocol: redis
    listen: 0.0.0.0:16379
    upstream: redis:6379
    upstream_tls:
      ca_file: /etc/hoop-inspect/redis-certs/ca.crt
      server_name: redis
    guardrails:
      rules:
        - name: no-dangerous-commands
          type: metadata
          metadata:
            redis.category.dangerous: ["true"]
          message: administrative commands are not permitted through this lane
        - name: feature-flags-read-only
          type: table
          tables: [feature_flags]
          access: write
          message: feature_flags is read-only through this lane
    mask:
      rules:
        - {name: card-field, columns: [card_number], strategy: redact}
        - {name: emails, entities: [EMAIL_ADDRESS], strategy: redact}
```

Lane guardrails are evaluated before the defaults. `mask.rules` on a lane
replaces the default block, so the example restates `emails` to keep it.

| Rule | What it reads on this lane |
|---|---|
| `pii` guardrail | the command text: the command name and every argument |
| `operation` guardrail | the operation from the table above |
| `table` guardrail | the key names, lowercased, with `access: read` or `write` |
| `metadata` guardrail | the `redis.*` keys |
| mask rule with `entities` | every bulk string in a reply |
| mask rule with `columns` | the hash or stream field (`HGET`, `HMGET`, `HGETALL`, `XRANGE`); the key (`GET`, `MGET`, `LRANGE`) |

## Limits

- **A denial closes the connection.** In a pipeline, the `-NOPERM` error can
  arrive in the reply slot of an earlier command. The client must open a new
  connection.
- **No cluster mode.** A `-MOVED` or `-ASK` redirect closes the session.
- **`MONITOR`, `SYNC` and `PSYNC` are refused.** The session closes.
- **Command size.** A command larger than 8 MiB is refused.
- **Value size.** On a lane with a mask rule, a value larger than 16 MiB is
  refused.
- **Audit rate.** Each command is one audit record. `redis-benchmark`
  through these lanes fills `audit.async_queue_size: 1024` in less than a
  second, and with `audit.fail_open: false` the relay then refuses
  statements with `NOPERM audit trail unavailable`. For a load test, raise
  the queue size or set `audit.fail_open: true`.
- **Pub/sub.** Messages are masked. They are not audited one by one.
- **Lua.** A literal `redis.call('X')` in a script is judged as a statement.
  A script with a dynamic call is `unknown`.
- **Client TLS.** These two lanes set no `downstream_tls`, so a
  `redis-cli --tls` client to `envoy:6379` fails. A redis lane with
  `downstream_tls` terminates TLS on connect.

## Files

| Path | What it is |
|---|---|
| `docker-compose.redis.yml` | the overlay: `rediscerts`, `redis`, `valkey`, `redisseed`, `redisclient`, config swaps for `hoop-inspect` and `envoy`, host ports `6390` and `6391` |
| `envoy-redis.yaml` | base Envoy config plus the `:6379` and `:6380` `tcp_proxy` lanes |
| `config-redis.yaml` | sidecar config: `appdb`, `httpbin` and the new `cache` and `kv` lanes |
| `seed.sh` | the fixture: a string, a hash, a list, a stream and `feature_flags`, written to both servers |
| `demo-redis.sh` | the walk above |

The audit table in the demo is printed by `../sidecar/read-audit.py`. Its
leak check applies unchanged because the masked entity is the same and the
fixture uses the same addresses.
