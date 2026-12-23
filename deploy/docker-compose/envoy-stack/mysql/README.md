# MySQL lane

An overlay on the stack in the parent directory: `mysql:8` behind a
`protocol: mysql` lane, beside the postgres and HTTP ones. The lane adds no
rules; it inherits the process's one guardrail rule and one mask rule and
applies them to a third protocol.

```
mysqlclient ──plaintext──> envoy :3306 ──tcp──> hoop-inspect :13306 ──TLS──> mysqldb
 mysql CLI                 tcp_proxy            mysql codec                  mysql:8
```

The standalone [`../../mysql-stack`](../../mysql-stack/README.md) is this
lane alone, without OPA and the other two protocols, and spends its single
guardrail rule on `no-destructive-sql` instead of `no-cpf-in-query`.

## Run it

```bash
./run.sh                                                                  # parent stack
docker compose -f docker-compose.yml -f mysql/docker-compose.mysql.yml up -d --wait
./mysql/demo-mysql.sh
docker compose -f docker-compose.yml -f mysql/docker-compose.mysql.yml down -v
```

Ports: `3307` on the host is Envoy's `:3306`. Inside the compose network the
client dials `envoy:3306`.

```bash
docker compose -f docker-compose.yml -f mysql/docker-compose.mysql.yml \
  exec -T mysqlclient env MYSQL_PWD=apppass \
  mysql -h envoy -P 3306 -u appuser appdb \
        -e 'SELECT name, email FROM customers'
```

## MySQL TLS split

Like the [standalone MySQL stack](../../mysql-stack/README.md#mysql-tls-split),
this overlay uses **plaintext between client and sidecar**. Envoy cannot
terminate MySQL’s in-band TLS upgrade. `--ssl-mode=PREFERRED` continues in
plaintext; `REQUIRED` fails before authentication. Use a trusted network.

The sidecar verifies the generated CA before sending the recovered password
upstream. `mysqldb` requires secure transport; the demo checks the cipher
with `SHOW SESSION STATUS LIKE 'Ssl_cipher'`. The relay translates packet
sequence numbers around the inserted `SSLRequest`.

## What the demo shows

1. **Masked.** `emails` is an entity rule, the process's one mask rule.
   alcatraz finds the address in each cell and the codec rebuilds the row
   around the new length. Same rule that masks the pgwire `DataRow` and the
   httpbin JSON body.
2. **Denied.** `DELETE FROM customers WHERE cpf = '111.444.777-35'` is
   refused by `no-cpf-in-query`, the process's one guardrail rule, as a real
   `ERROR 1142 (42000)`. The row count proves it stopped at the relay. A
   plain `DELETE ... WHERE id = 1` reaches the database as this file ships;
   `no-destructive-sql` is over the one-rule limit.
3. **Unsafe framing refused.** Compression is closed during negotiation with
   the reason in the relay log. A client requiring downstream TLS fails
   client-side because this inspection lane does not advertise it.

## Files

| Path | What it is |
|---|---|
| `docker-compose.mysql.yml` | the overlay: `mysqldb`, `mysqlclient`, config swaps for `hoop-inspect` and `envoy`, host port `3307` |
| `envoy-mysql.yaml` | base Envoy config plus the `:3306` `tcp_proxy` lane |
| `config-mysql.yaml` | sidecar config: `appdb`, `httpbin` and the new `mysqldb` lane |
| `seed.sql` | the `customers` fixture, MySQL dialect |
| `demo-mysql.sh` | the walk above |

The refusal reasons in the demo are printed by
`../../mysql-stack/sidecar/read-refusals.py`; the audit table by
`../sidecar/read-audit.py`, whose leak check applies unchanged because the
fixture and the masked entity are the same.
