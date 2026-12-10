# Metabase + hoop-inspect

A control on the **warehouse**, demonstrated through Metabase. Masking, policy
and a per-statement audit trail live on the wire, so they apply to every client
that speaks the protocol. Metabase here, and equally dbt, DBeaver, a notebook
or someone's `psql`. No Metabase plugin, no driver, no patched image, no agent
in the container: the integration is a **hostname and a port** in Metabase's
connection form.

```
metabase :3000 ──pgwire──> hoop-inspect :15432 ──pgwire+TLS──> appdb :5432
     │                     policy · masking · audit
     └── H2 app database, inside the container, NOT proxied

client ─────────────────────────────────────────────────────> appdb :5432
     direct, bypassing the proxy: the unmasked ground truth
```

There is no Envoy and no OPA here, unlike [`../envoy-stack`](../envoy-stack).
The sidecar is the whole story: the [`sidecar`](../../../sidecar)
library running as a process, parsing pgwire, enforcing policy per statement,
writing an audit trail and rewriting result rows on the way back.

## Why not just use Metabase Pro?

Often you should. Metabase Pro has row and column security, connection
impersonation and usage analytics, and **within Metabase** some of it is
structurally stronger than what a proxy can do. This is a different control at
a different layer, not a better version of those features.

**Metabase's controls stop at Metabase's edge.** That is the whole argument.
They are per-user, semantic, and scoped to one tool. A proxy on the wire is
per-connection, syntactic, and scoped to the warehouse. If the requirement is
*"control what Metabase users see,"* buy Pro. If the requirement is *"this PII
does not leave this warehouse,"* Pro does not address it at all. The same
database is reached by dbt, DBeaver, notebooks, Retool and `psql`, and no
Metabase licence covers any of them.

Two narrower arguments sit on top of that:

- **Pro makes you choose between native SQL and column security.** This is
  Metabase's own documentation on [row and column
  security](https://www.metabase.com/docs/latest/permissions/row-and-column-security),
  renamed from "data sandboxing" in Metabase 56, not an inference from
  behaviour:

  > "Row and column security permissions don't apply to the results of SQL
  > questions."
  >
  > "Since Metabase can't parse SQL queries, the results of SQL questions will
  > always use original tables."
  >
  > "You can't set up native query permissions for groups with row and column
  > security."

  So analysts get the SQL editor or they get masking, never both. Impersonation
  is Pro's answer for the native editor, and it delegates to warehouse
  `GRANT`s: a role can revoke a column, it cannot redact one, and it needs a
  database role per human. Sandboxing native queries is an open request
  ([metabase#23858](https://github.com/metabase/metabase/issues/23858)) and is
  unresolved. The sidecar covers the query builder, the native editor and the
  CSV download with one rule, for exactly the reason Metabase gives for not
  covering them: it never parses the question, it reads the response.
- **On OSS there is no masking at any configuration.** The same page: *"Row and
  column security is only available on Pro and Enterprise plans."* Every
  redacted cell in this stack came from the sidecar. This is the weakest of the
  three arguments and it evaporates the day the customer buys Pro; lead with
  scope instead.

### Where Metabase is better

| | Metabase Pro | this sidecar |
|---|---|---|
| Per-user policy | knows the human | sees one shared DB credential |
| Row-level security | filter by user attribute | no equivalent |
| Alias resistance | rewrites the query, knows the column | keys on the name on the wire, see [Known gaps](#known-gaps) |
| Operational cost | none, it is already running | one more hop and failure domain |

Read-only is missing from that table because the sidecar barely wins it: if
you can create a read-only database user, do that instead. A `GRANT` is
simpler and more robust than a policy rule. The lane adds an operator-authored
message in place of `permission denied`, the attempt recorded in the same
trail as everything else, and enforcement when a DBA team owns the warehouse
and will not provision a per-tool user.

## Run it

```bash
./run.sh              # cert → build sidecar → up → provision Metabase
./demo.sh             # seven beats, every query issued by Metabase itself
./run.sh --rebuild    # rebuild the sidecar image, then up
./run.sh down         # tear down, including volumes and the minted cert
```

Needs `docker`, `curl`, `openssl`, `python3`. No local Go: the sidecar image
compiles in `golang:1.26.12-alpine` from the same Dockerfile `../envoy-stack`
uses, so building `hoop-inspect:local` in either stack serves the other.

Ports: `3000` Metabase, `19000` sidecar admin, `19002` sidecar read API
(`/stats`, `/config`, `/api/*`), `15432` the postgres lane.
First boot takes a minute or so, because Metabase migrates an empty H2
application database before `/api/health` answers, and `docker compose up
--wait` sits there for it.

```
Metabase   http://localhost:3000   demo@hoop.dev / hoopdemo1
```

`./run.sh` provisions that login and registers the database by driving
`POST /api/setup`. The declarative config file would be tidier and is
Pro/Enterprise-only; writing rows into Metabase's application database
directly would be a hack that breaks on the next schema migration. The setup
API is the supported path on OSS, which is why `metabase/provision.py` exists
and why the image tag is pinned rather than `:latest`.

Sidecar knobs live in [`sidecar/config.yaml`](sidecar/config.yaml).
Validate a change without starting anything:

```bash
cd ../../../sidecar/cmd && go run . -validate \
  -config ../../deploy/docker-compose/metabase-stack/sidecar/config.yaml
```

## What `./demo.sh` shows

Every query below is issued **by Metabase**, through the same API its browser
UI calls (`metabase/query.py`). Driving the sidecar with `psql` would be
shorter and would prove the wrong thing: the claim under test is that
redaction survives Metabase's JDBC driver, its result pipeline and its
download endpoint, and only Metabase can test that.

**1. Ground truth.** `psql` straight to `appdb` with the sidecar bypassed.
Masked output means nothing next to nothing.

**2. Query builder.** A table click, no SQL typed. This is the one path Pro's
column security also covers, on Pro, and not on the container running here.

**3. Native SQL editor.** The path column security answers by being switched
off. Here the editor stays on, the analyst writes whatever they like, and the
address comes back rewritten:

```
  id  name          email                     ssn          cpf             iban
  1   Ada Lovelace  [REDACTED:EMAIL_ADDRESS]  123-45-6789  111.444.777-35  GB82WEST12345698765432
```

One mask rule for the whole process, spent on the `EMAIL_ADDRESS` entity, so
`ssn`, `cpf` and `iban` arrive as stored. [`sidecar/config.yaml`](sidecar/config.yaml)
carries a rule for each of them commented out beside the live one, and the
demo prints the row above rather than a version of it nothing produces.

The budget goes to an entity rule because an entity rule keys on the **value**:
it covers `customers.email` and `events.actor_email` without anyone
enumerating column names, which is what the 5,000-row export below needs. A
**column rule** keys on the output column name in `RowDescription` and does
not care what the value looks like, which is the only thing that catches the
two SSNs [alcatraz](https://github.com/hoophq/alcatraz) rejects as obvious
test fixtures (`123-45-6789`, `987-65-4321`). Neither kind is sufficient
alone, which is why `ssn` wants both. Measured against this stack with the
pair restored:

| Query | masked |
|---|---|
| `SELECT ssn FROM customers` | 3/3 |
| `SELECT upper(ssn) AS ssn FROM customers` | 3/3 |
| `SELECT ssn AS whatever FROM customers` | 1/3 |
| `SELECT substring(email,1,6) FROM customers` | 0/3 |

As shipped, the three `ssn` rows all read 0/3: that pair is over the limit.
The last row holds either way, and [Known gaps](#known-gaps) explains it along
with the third.

**4. CSV export, 5,000 rows.** A download is where masking usually fails: the
rows are already inside the BI tool and whatever it writes to disk is out of
reach. Here they were masked before Metabase ever held them, and the demo
asserts it rather than showing a screenshot:

```
  PASS 5000 rows exported
  PASS 5000 rows redacted, masking did not stop at row 1000
  PASS 0 addresses survived the export
```

The middle assertion exists because of a constant a careful reader will find:
`maxDecodedRows = 1000` in `codec/postgres/response.go`. It bounds how many
rows are decoded into structured values **for audit**. Masking runs through
`Codec.Rewrite`, a separate path with no row limit; past a 4 MB buffer it
flushes what it holds *masked* and keeps going, so exceeding the buffer
changes the batching granularity and nothing else.

**5. Guardrail.** The lane is read-only by policy, not by `GRANT`, so the
analyst gets a sentence an operator wrote instead of a permission error. One
guardrail rule for the whole process, and it is the lane-wide backstop, so
every table gets the same sentence:

```
  DELETE FROM customers WHERE id = 1
  Metabase reports: FATAL: this Metabase connection is read-only; writes are not permitted

  WITH gone AS (DELETE FROM events RETURNING *) SELECT count(*) FROM gone
  Metabase reports: FATAL: this Metabase connection is read-only; writes are not permitted

  CREATE TABLE zzz_probe (id int)
  Metabase reports: FATAL: this Metabase connection is read-only; writes are not permitted
```

The backstop is the right rule to spend a single-rule budget on: it covers
every table nobody wrote a rule for, including the one added next month.
`customers` has a rule naming the CRM sync as its owner, and it is commented
out in `sidecar/config.yaml`; restore it on a build without the cap and put it
BEFORE the backstop, because first match wins and a reversed order gives every
refusal the generic message. The second statement shows classification by
effect rather than by leading verb: it reads as a `SELECT` and it is a delete.

The third is the one to copy carefully. An `operation` rule matches exact
operations, so a lane called read-only has to name `create`, `alter`, `grant`,
`revoke` and `call` as well as the four everyone thinks of first. `appuser`
owns this database, so any operation left off that list has the privilege to
succeed. The demo then reads both row counts directly from `appdb`, and asks
`pg_tables` for the table that was never created.

The severity is `FATAL` and the SQLSTATE is `42501` because a denial closes
the connection; `ERROR` would leave the client waiting for a `ReadyForQuery`
that never comes, and a hang is a worse answer than a sentence
(`proxy/deny.go`). For a pooled client that means a refused query costs one
pooled connection, which c3p0 replaces on the next checkout.

**6. The table reporting can still read.** `payroll` is the case an operation
rule cannot answer. Masking says *who may see this value*, a `type: table`
rule says *may this table be reached at all*, and
`operations: [insert, update, ...]` says neither about a `SELECT`. With
`payroll-off-limits` over the limit and commented out, reporting reads
salaries:

```
  SELECT employee, salary_cents, bank_iban FROM payroll ORDER BY id
  Ada Lovelace  21500000  GB82WEST12345698765432
  Grace Hopper  23800000  DE89370400440532013000
  Alan Turing   20900000  FR1420041010050500013M02606
```

`./demo.sh` prints those rows and asserts that they arrive, so the beat fails
loudly the day somebody restores the rule and forgets this section.
`bank_iban` is in the clear for the same reason one level down: the `iban`
mask rule is over the limit too.

Restore `payroll-off-limits` and every path gets the rule's own message,
including a join where `payroll` is not the first table named, because a
`type: table` rule reads every relation the statement touches rather than the
first one. Metabase lists `payroll` in its data browser either way, since a
schema sync reads `pg_catalog` and no rule here covers the catalogue; with the
rule in force, clicking the table returns the refusal instead of rows and its
columns stay unfingerprinted.

**7. Audit.** Metabase was not configured to log anything. A first boot, a
full schema sync and a complete `./demo.sh` produce, on this lane:

```
  86 statements recorded (37 set, 33 select, 6 show, 6 begin, 2 delete, 1 rollback)
  83 allowed, 3 denied, 34 result sets
  10009 values masked across 23 result sets (EMAIL_ADDRESS)
  verified: none of the 4 seeded values appears in the audit trail
```

That last line is an assertion too. Recording, in the clear, a value that
masking removed would have un-masked it. The 4 are the three seeded addresses
and one generated one, read out of [`upstream/seed.sql`](upstream/seed.sql) at
runtime rather than listed in the script, so a row added to the seed is
covered without anyone remembering to add it here. The list tracks the LIVE
mask rules: `ssn`, `cpf` and `iban` are absent because nothing masks them in
this build, and a trail that records them is correct rather than leaking.
Restore a mask rule and widen `PII_COLUMNS` in
[`sidecar/read-audit.py`](sidecar/read-audit.py) in the same edit.

All three denials name the analyst, and all three carry the same rule. On a
build without the cap, a fourth appears that nobody asked for: Metabase's sync
fingerprints `payroll` on its own initiative, `payroll-off-limits` refuses it,
and the row carries no `userID` comment because no human ran it. Here the sync
reads the table and the count is three.

Those counts are from the **first** `./demo.sh` after a fresh `./run.sh`. The
summary reads a 180-second log window, wide enough to catch the schema sync,
so a second run inside three minutes is summarized together with the first.

```bash
curl -s localhost:19002/api/sessions | python3 -m json.tool
curl -s localhost:19002/stats        | python3 -m json.tool
docker compose logs hoop-inspect | ./sidecar/read-audit.py
```

## Adapting the rules to your schema

[`sidecar/config.yaml`](sidecar/config.yaml) exists to be copied and
edited. Four things about `guardrails.rules` that the file repeats inline and
that cost time to rediscover:

- **First match wins, in slice order.** Narrow rules first, the lane-wide
  backstop last. Reversed, every refusal carries the generic message.
- **`access:` narrows a table rule to one direction.** `access: write` on
  `customers` leaves reads working. Omit it, as the `payroll` rule does, and
  the table is unreachable in both directions. Both rules are commented out
  here, under the one-guardrail cap.
- **A bare table name matches any schema qualification.** `tables: [payroll]`
  also matches `public.payroll` and `hr.payroll`, and a rule cannot separate
  them. If that distinction is the requirement, it is a `GRANT`.
- **`require_table_match: true` also denies statements whose relations could
  not be resolved.** That includes `SET`, `SHOW`, `BEGIN` and `ROLLBACK`,
  which are 50 of the 86 statements above, so it refuses most of what a BI
  tool sends before it ever runs a query. It reads like the safe setting and
  it is not. To fail closed on unclassifiable statements, use the `operation`
  rule with `unknown` and `other` that is written out and commented in the
  file.

Masking has no equivalent. A mask rule has no `tables:` field: it keys on the
result-set column name or on the detected entity and applies to every result
set on the lane, so the commented `iban` rule would cover `customers.iban` and
`payroll.bank_iban` alike. One lane, one masking policy.

**The lane is called `metabase`.** It used to set `name: appdb` for the
upstream and `connection: metabase` for the consumer. `listeners[].connection`
is gone and the audit key follows `name`, so the file keeps the string the
audit trail should read and drops the other. `/api/sessions`,
`input.context.connection` in Rego and `sidecar/read-audit.py` all print
`metabase`. Rows written before the rename carry `appdb`, so a trail spanning
the upgrade holds both keys.

**Rules live under `guardrails`, OPA under `opa`.** The section used to be
`policy`, holding both. `guardrails.mode` replaces `policy.enforce` and
defaults to `enforce`, so this file needs no key to switch enforcement on.
Set `mode: observe` on the lane to evaluate every rule, allow the statement,
and read `metadata["guardrails.would_deny"]` out of the audit trail for a week
before letting it deny for real.

## Identity

hoop-inspect authenticates the **database** credential, which is one shared
`appuser` for the whole of Metabase. `principal` on every session says so.

Metabase closes that gap for free. It prefixes every query it runs with a
comment naming the human:

```sql
-- Metabase:: userID: 1 queryType: native queryHash: 351c93b5…
SELECT id, name, email, ssn FROM customers
```

`sidecar/read-audit.py` lifts it out and prints it beside each denial, so
"who ran this" is answerable from the wire without Metabase being configured
to log anything and without an agent inside it. It is an attribution signal,
not an authentication one. Metabase writes that comment, so it is exactly as
trustworthy as Metabase is. Binding a verified subject instead is
`proxy.Config.IdentityFn`, the same seam `../envoy-stack` documents.

## Pointing a real Metabase at the sidecar

The demo provisions itself, but the manual path is four fields.

**The connection form.** Admin → Databases → Add. Everything is the
warehouse's except the first two:

| Field | Value |
|---|---|
| Host | the sidecar's hostname |
| Port | the lane's `listen` port |
| Database name, Username, Password | the warehouse's, unchanged |
| Use a secure connection (SSL) | **off**, unless the lane has `downstream_tls` |

Metabase probes SSL before it falls back, so a plaintext lane logs
`Failed to connect to Database: The server does not support SSL.` once and
then connects. It is noise, and the way to remove it is to terminate TLS at
the sidecar. See `downstream_tls` in
[`sidecar/README.md`](../../../sidecar/README.md). Postgres is the
only protocol that accepts it, and it is refused at startup on any other.

**Never proxy Metabase's application database.** The `MB_DB_*` connection
carries session tokens, saved questions and dashboard definitions. Routing it
through a policy engine that has no opinion about them buys nothing, and a
read-only rule bricks the product on first write. This stack keeps Metabase's
own state in H2 inside the container so the boundary is impossible to blur by
accident.

**Size `max_conns` against the pool, not against the demo.** Metabase holds a
c3p0 pool per database, sized by
`MB_JDBC_DATA_WAREHOUSE_MAX_CONNECTION_POOL_SIZE`, and a scheduled sync runs
concurrently with whatever dashboards are loading. A lane at its cap
**refuses rather than queues** (`proxy/proxy.go`,
`TestMaxConnsRefusesRatherThanQueues`), and Metabase surfaces that refusal as
a table that silently never finished syncing. Set the lane at or above the
pool. This stack sets 64 as headroom; it actually opens 11 connections in
total across a first boot and a full `./demo.sh`, which you can read off
`/stats`. The demo's three denials account for part of that growth: a refusal
closes the connection and c3p0 opens a fresh one at the next checkout, so a
lane that refuses often opens more connections than its query rate suggests.

**Leave `idle_timeout_sec` unset for BI.** c3p0 keeps connections open and
idle between dashboard loads. Closing them underneath it turns the next query
into a reconnect, or into an error the user sees.

**Decide about `unknown` and `other` by watching a sync.** sidecar's
guidance is to fail closed on unclassifiable statements, because `DO`, `CALL`
and `EXECUTE` decide their effect at runtime. The catalogue above shows zero
of either across setup, sync and this demo, but that covers this demo, not
every Metabase feature. Models, pulses, actions, CSV uploads (which write to
the warehouse and a read-only lane will refuse) and a pgjdbc configured with
autosave (`SAVEPOINT` classifies as `other`) were not exercised. The rule is
written out and commented in `sidecar/config.yaml`; turn it on against
your own traffic rather than on trust.

**Metabase Cloud is the case this fits best.** Metabase's
[community drivers](https://www.metabase.com/docs/latest/developers-guide/community-drivers)
page is unambiguous: *"Community drivers are not supported on Metabase
Cloud."* The usual "install a plugin" integration is therefore unavailable
there by policy, which is exactly why a wire-level sidecar works: to Metabase
it is a Postgres server, not a plugin. Cloud connects out from Metabase's own
infrastructure, so the sidecar has to be reachable from it, which in practice
means `downstream_tls` on the lane and a firewall allowing the egress IPs
Metabase publishes for Cloud.

## Known gaps

- **A rule can be renamed out of, or shaped out of.** The two mask rule types
  cover each other, and the overlap is not total:

  - A **column rule** is defeated by renaming the output column.
    `SELECT ssn AS whatever FROM customers` does not match `columns: [ssn]`,
    because the name the rule keys on never reaches the wire.
  - An **entity rule** is defeated by anything that stops the value looking
    like itself: `substring(email, 1, 6)` returns a fragment no detector
    recognises, and alcatraz deliberately rejects fixture-shaped values like
    `123-45-6789`.

  So `SELECT ssn AS whatever FROM customers` returns 1 of 3 rows masked with
  both rules live: the one real-shaped SSN, caught by the entity rule; the two
  fixtures, missed by both. In this build it returns 0 of 3, because neither
  `ssn` rule fits under the one-mask-rule cap. Enumerate the columns you know about *and* run the detector, and
  accept that an analyst with a native SQL editor can reshape a value out of
  both. If that matters more than the editor does, deny the operation instead
  of masking the response: policy runs on the request, where there is nothing
  to reshape.

- **Masking is per lane; policy is per table.** A `type: table` policy rule
  scopes to the tables it names. A mask rule cannot: there is no `tables:`
  field on one, so it applies to every result set the lane carries. Masking a
  column in one table and leaving the same column readable in another needs a
  second lane, not a second rule. The table OID is on the wire in
  `RowDescription` and the codec reads past it, so this is a gap rather than a
  wall, but resolving an OID to a table name needs a `pg_class` lookup and a
  cache that does not exist today.

- **Bind parameters are invisible to request-side rules.** The postgres codec
  reads `'Q'` Query and `'P'` Parse; it does not decode `'B'` Bind. A query
  builder filter arrives as `WHERE "customers"."ssn" = $1` with the value in
  a later message, so a rule that denies on statement content never sees it.
  Verified against this stack: filtering `customers` on `email` in the query
  builder records the `$1` shape and the address appears nowhere in the audit
  trail, even though it is the value the lane masks.

  Two consequences, opposite in sign. **Response masking is unaffected**,
  because masking works on the result set and does not care how the request
  was framed. Filtering `customers` on `email` in the query builder records
  `WHERE "public"."customers"."email" = $1`, the address appears nowhere in
  the trail, and the row still comes back `[REDACTED:EMAIL_ADDRESS]`. But a
  `type: pii` rule that refuses a national id typed into the SQL editor will
  not refuse the same id entered into a query-builder filter box.

- **The query builder caps itself at 2,000 rows.** Metabase appends
  `LIMIT 2000` to builder queries, which is why `./demo.sh` uses a native CSV
  export to test past the 1,000-row decode limit. Nothing to do with the
  sidecar; worth knowing before you conclude masking stopped early.

- **Metabase to sidecar is plaintext here.** On a compose network, which is
  the shape a sidecar deployment actually has. The sidecar to `appdb` hop *is*
  encrypted and verified against the cert `./run.sh` mints; check it from a
  session with
  `SELECT ssl, version FROM pg_stat_ssl WHERE pid = pg_backend_pid();`.
  Inspection is unaffected either way, because the sidecar is the TLS client
  on that hop and decrypts what it reads.

- **One shared credential.** See [Identity](#identity). The per-human signal
  is Metabase's own comment, which is attribution rather than authentication.

- **Postgres only, in this stack.** sidecar ships postgres, http and mssql
  codecs. What Metabase's other warehouses need depends on how their drivers
  talk, and it is not one answer:

  - **Redshift** speaks the PostgreSQL wire protocol on 5439, so the existing
    postgres codec is the starting point, not a new package. Untested here:
    Metabase uses the Amazon JDBC driver, which takes only `jdbc:redshift://`
    and can negotiate lz4 compression on the wire, so the work is validating
    that combination.
  - **MySQL and MariaDB** are a real codec gap: a different wire protocol, so
    a new `codec/mysql`.
  - **Snowflake and BigQuery** are not a database wire protocol at all. Both
    drivers are HTTPS clients against a vendor REST API, so the problem is
    reading a vendor's JSON payload rather than framing a socket.

- **The Metabase image is pinned** (`v0.63.13`). `provision.py` drives a real
  API that carries no stability guarantee. Bump it deliberately and re-run
  `./run.sh` to confirm provisioning still works.

## The claims this stack backs

1. **The control is on the warehouse, not in the tool.** Metabase is the
   client under test here; the same lane, unchanged, applies to every other
   client that speaks pgwire. That is the claim that does not depend on which
   BI vendor is in the diagram, or on which edition of it is licensed.
2. **Zero Metabase integration surface.** No plugin, no driver, no patched
   image, no container inside Metabase's pod. A hostname and a port, which is
   also why this works on Metabase Cloud, where community drivers are banned
   by policy.
3. **It covers the path Pro's column security does not.** The native SQL
   editor stays enabled and still returns masked rows. Metabase's own docs
   say row and column security "don't apply to the results of SQL questions."
4. **Masking survives the export.** 5,000 rows out through Metabase's own
   download endpoint, asserted redacted, past the row limit a reader would
   reasonably suspect. CSV, JSON and XLSX all verified.
5. **Per-statement audit of a tool nobody instrumented.** Including
   Metabase's own schema sync, keyed to the human by the comment Metabase
   already writes, and independent of the tool being audited.

It does **not** back "this replaces Metabase Pro." See
[Where Metabase is better](#where-metabase-is-better).
