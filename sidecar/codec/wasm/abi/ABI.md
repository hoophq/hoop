# hoop codec plug-in ABI, version 1

A codec plug-in is one WebAssembly module. The relay (`codec/wasm`, the
host) instantiates it, hands it the bytes of one connection, and reads back
the statements policy evaluates. The module never opens a socket, never
sees another connection's bytes, and never reaches the host except through
the imports below.

The ABI is a C ABI over linear memory with JSON payloads. Every language
with a wasm32 target implements it: the SDKs under `../sdk/` are
conveniences.

## Memory and calling convention

- The guest owns its linear memory and exports it as `memory`.
- The host places input by calling `alloc(len) -> ptr`, writing, then
  passing `(ptr, len)`. After the call returns the host calls
  `free(ptr, len)`.
- The guest returns output as one `u64`: `(ptr << 32) | len`. The host reads
  `len` bytes at `ptr` and then calls `free(ptr, len)`. `0` means no output.
- A host import that returns bytes does the same in reverse: the host calls
  the guest's `alloc`, writes, and returns the packed `u64`; the guest frees
  it.
- Every string is UTF-8. Every JSON payload is an object.
- Calls are serialized: the host never calls two exports of one instance
  concurrently, and a host import runs on the stack of the export that
  called it.

## Exports

Required:

| export | signature | purpose |
|---|---|---|
| `memory` | memory | linear memory |
| `alloc` | `(len: u32) -> u32` | allocate `len` bytes the host will write |
| `free` | `(ptr: u32, len: u32)` | release a region allocated by `alloc` or returned to the host |
| `describe` | `() -> u64` | the Manifest JSON below. Called once, before any other export, on a throwaway instance |
| `decode` | `(conn: u32, dir: u32, ptr: u32, len: u32) -> u64` | decode bytes; returns DecodeResult JSON |

Optional, each announced by a name in the manifest's `capabilities`. A
capability named without its export, or an export present without its
capability, fails load:

| capability | export | signature | purpose |
|---|---|---|---|
| `deny` | `deny` | `(conn, dir, ptr, len) -> u64` | render the UTF-8 message at `(ptr,len)` as the protocol's native error frame, bytes out |
| `filter` | `filter` | `(conn, dir, ptr, len) -> u64` | transform bytes before inspection and forwarding; bytes out. May hold a prefix and return nothing |
| `rewrite` | `enable_rewrite`, `rewrite`, `flush` | `enable_rewrite(conn)`, `rewrite(conn, ptr, len) -> u64`, `flush(conn) -> u64` | response masking; see Masking |
| `credential` | `take_credential` | `(conn, ptr, len) -> u64` | trade the handle under `metadata["<protocol>.credential"]` of the request statement at `(ptr,len)` (Statement JSON) for the credential it stands for; returns CredentialResult JSON |
| `content` | `content` | `(conn, ptr, len) -> u64` | render a Statement JSON for the AI analyzer; returns ContentResult JSON |
| `upstream_credential` | `upstream_credential` | `(conn, ptr, len) -> u32` | receive the lane's upstream credential at `(ptr,len)` (UpstreamCredential JSON). Non-zero refuses the connection. Needs `filter`; see Upstream credential |
| `upstream_gss` | `upstream_gss` | `(conn, ptr, len) -> u32` | receive the first token of a Kerberos login at `(ptr,len)` (UpstreamGSS JSON). Non-zero refuses the connection. Needs `filter` and the manifest key `gss_service`; see Kerberos login |

A capability added to this table does not change the ABI version: a module
built before it names no such capability and exports no such function, so
it loads and runs as before. A host that predates a capability refuses a
module that names it, at load.

Optional, not a capability:

| export | signature | purpose |
|---|---|---|
| `open` | `(conn: u32, ptr: u32, len: u32) -> u32` | a connection begins; `(ptr,len)` is the Options JSON object (string → string). Non-zero refuses the connection |
| `close` | `(conn: u32)` | a connection ended |
| `_initialize` | `()` | run once per instance before anything else, if present (wasi reactor convention) |

`dir` is `0` for bytes from the client and `1` for bytes from the server.

`conn` identifies a connection within one instance. Under
`instances: per_connection` (the default) every instance serves one
connection and `conn` is always `0`. Under `instances: per_lane` one
instance serves every connection of the lane and the guest keys its state
by `conn`; `open` and `close` bracket each one.

## Imports, module `hoop`

| import | signature | purpose |
|---|---|---|
| `analyze_sql` | `(ptr, len) -> u64` | classify SQL text with the host lexer in the manifest's `sql_dialect`; returns SQLAnalysis JSON |
| `split_sql` | `(ptr, len) -> u64` | split a multi-statement text with the host lexer; returns a JSON array of strings |
| `mask` | `(cptr, clen, vptr, vlen) -> u64` | mask one cell: column name at `(cptr,clen)`, value at `(vptr,vlen)`; returns the value to forward. Only inside `rewrite`/`flush`; a trap elsewhere |
| `gss_step` | `(ptr, len) -> u64` | give the host a token the server sent; returns GSSStep JSON. Needs the capability `upstream_gss`; a trap on a connection that received no `upstream_gss` call |
| `log` | `(level: u32, ptr, len)` | a log line at level `0` debug, `1` info, `2` warn, `3` error, tagged with the lane and connection |

A module that imports anything else fails load, except `wasi_snapshot_preview1`
when the manifest says `"wasi": true`. WASI then sees no filesystem, no
network, no environment and no arguments; `clock_*`, `random_get`,
`fd_write` to 1 and 2 (forwarded to the log), `proc_exit` and the memory
functions work.

## Manifest (`describe`)

```json
{
  "abi": 1,
  "protocol": "x-acmewire",
  "label": "Acme Wire",
  "version": "1.3.0",
  "capabilities": ["deny", "rewrite"],
  "sql_dialect": "mysql",
  "max_reassembly": 8388608,
  "instances": "per_connection",
  "wasi": false,
  "call_timeout_ms": 2000,
  "memory_limit_pages": 1024,
  "options": [
    {"name": "compat_mode", "label": "Compat mode", "type": "enum",
     "values": ["v3", "v4"], "default": "v4", "help": "..."}
  ]
}
```

| key | required | meaning |
|---|---|---|
| `abi` | yes | must be `1` |
| `protocol` | yes | the protocol name; MUST start with `x-`, then `[a-z0-9_-]+`. The host refuses a built-in name at load, and the control plane grants `x-` protocols by the `plugins` capability alone |
| `label` | yes | human name for the listener form |
| `version` | no | the plug-in's own version, for the startup log |
| `capabilities` | no | the optional exports present; see above |
| `sql_dialect` | no | `postgres`, `mysql`, `mssql`, `clickhouse`, `oracle`, `googlesql`; required when the module imports `analyze_sql` or `split_sql` |
| `max_reassembly` | no | the largest partial message the host buffers before failing the stream; default 8 MiB |
| `instances` | no | `per_connection` (default) or `per_lane` |
| `wasi` | no | the module imports `wasi_snapshot_preview1` |
| `call_timeout_ms` | no | deadline per export call; default 2000 |
| `memory_limit_pages` | no | 64 KiB pages the instance may grow to; default 1024 (64 MiB) |
| `options` | no | per-listener settings the form renders and `open` receives; `type` is `string`, `int`, `bool` or `enum` |
| `gss_service` | no | the service part of the upstream's Kerberos principal, `[A-Za-z][A-Za-z0-9_-]*`; required with the capability `upstream_gss`, refused without it |

## Payloads

Field names are the JSON names of `inspect.Statement`, which are libhoop's.
The host refuses unknown fields.

DecodeResult, from `decode`:

```json
{
  "statements": [
    {
      "direction": "client",
      "text": "PURGE orders WHERE age > 90d",
      "operation": "delete",
      "effects": ["delete"],
      "relations": [{"name": "orders", "access": "write"}],
      "tables": ["orders"],
      "database": "shop",
      "result": {"columns": [{"name": "id"}], "row_count": 3, "truncated": false},
      "metadata": {"x-acmewire.verb": "PURGE", "x-acmewire.seq": "17"}
    }
  ],
  "consumed": 42,
  "error": ""
}
```

- The host fills `protocol` and refuses it when present: a module cannot
  impersonate another protocol.
- `direction` defaults to the call's `dir`; `client` or `server`.
- `operation` MUST be one of the values `inspect.Operations()` lists
  (`select`, `insert`, `update`, `delete`, `create`, `drop`, `alter`,
  `truncate`, `grant`, `revoke`, `call`, `show`, `set`, `begin`, `commit`,
  `rollback`, `get`, `post`, `put`, `patch`, `head`, `options`, `connect`,
  `trace`, `exec_line`, `env_set`, `sftp_*`, `ws_message`, `ws_close`,
  `other`, `unknown`). Anything else is a decode error. Put the native verb
  in `metadata["<protocol>.verb"]`; a `metadata` rule matches it.
- The guest lowercases table and relation names; the policy compares
  as-is on the statement side.
- `consumed` counts bytes of the input the guest finished with. An
  incomplete trailing message is NOT an error: return the statements before
  it and stop `consumed` at its first byte. The host retains the rest and
  passes it again, prefixed to the next read, until `max_reassembly`.
- `error` non-empty means the bytes are malformed for this protocol. The
  host drops the connection and ignores `consumed` and `statements`.
- A request that carries a credential MUST NOT put it on the statement.
  The guest keeps the value in its connection state and puts an opaque
  handle (a counter is enough) under `metadata["<protocol>.credential"]`.
  The host calls `take_credential` only on a lane with per-request
  identity; audit, policy and the analyzer on every other lane see the
  statement as `decode` returned it.

SQLAnalysis, from `analyze_sql`:

```json
{"operation": "select", "effects": ["select"],
 "relations": [{"name": "orders", "access": "read"}], "tables": ["orders"],
 "complete": true, "reason": ""}
```

`complete: false` means the scan could not finish and `operation` is
`unknown`; `reason` says why. Copy these fields onto the statement.

CredentialResult, from `take_credential`:

```json
{"credential": "Bearer eyJ...", "ok": true, "statement": { ...the statement with the handle removed... }}
```

The guest reads the handle under `metadata["<protocol>.credential"]`,
returns the credential it stands for, removes the key from `statement` and
forgets the entry, so a second call with the same handle answers
`ok: false`. `ok: false` also means the request carried none. When `ok`
is true `statement` MUST be present and MUST carry neither the handle nor
the credential; the host replaces the statement with it before policy,
audit or the analyzer see it.

UpstreamCredential, to `upstream_credential`:

```json
{"user": "app_rw", "password": "s3cret"}
```

Both keys are always present; either value may be empty. The guest
ignores a key it does not know.

UpstreamGSS, to `upstream_gss`:

```json
{"user": "alice@EXAMPLE.COM", "token": "<base64>"}
```

GSSStep, from `gss_step`:

```json
{"token": "<base64>", "done": true, "error": ""}
```

`token` is the next token for the server, empty when there is none. `done`
true means the exchange is complete. `error` non-empty means it failed.
Base64 is the standard alphabet with padding, and every key of both is
always present.

ContentResult, from `content`:

```json
{"text": "Protocol: x-acmewire\nOperation: delete\n\nPURGE orders ...", "cache_key": "d41d8cd9", "ok": true}
```

`ok: false` means nothing to classify. `cache_key` names the statement's
SHAPE with literals stripped, so one verdict serves repeats; empty means
never cache.

RewriteResult, from `rewrite` and `flush`:

```json
{"bytes": "<base64 of the bytes to forward>", "cells": 12, "rows": 3}
```

`bytes` MAY be empty: the guest holds rows until it can rebuild them.
`flush` releases everything held; the host calls it when the connection ends.
`cells` counts the values `mask` returned CHANGED (compare the bytes it
returned with the bytes it was given); `rows` counts the rows holding at
least one of them. They feed the audit trail's masked counts, so a cell
the masker left alone is not one. An `error` field, non-empty, fails the
stream closed.

DenyFrame, from `deny`: raw bytes, no JSON.

Filter, from `filter`: raw bytes, no JSON. A trap fails the stream closed.

## Masking

The host enables the `rewrite` path with `enable_rewrite(conn)` before any
server bytes arrive, and only when the lane has a masker. The guest then
receives every server chunk through `rewrite` AFTER `decode` saw it, calls
`mask(column, value)` for each cell it can name, and returns rebuilt
frames. Column is empty when the protocol does not name one. The returned
value may differ in length: the guest recomputes every length prefix.
The host forwards values the guest does not pass through `mask` unmasked;
the guest decides which bytes are data.

## Upstream credential

A lane with a `credentials` pool logs in upstream with a credential the
relay holds, and the client sends none. The relay knows no login of a
plug-in protocol, so the guest presents the credential:

1. After `open` and before the first `decode` or `filter`, the host
   selects the credential of the connection and calls
   `upstream_credential(conn, ptr, len)` one time with the
   UpstreamCredential JSON. The guest keeps the user and the password in
   its connection state and answers `0`. A non-zero answer refuses the
   connection: the host closes it and sends nothing upstream.
2. The guest writes its protocol's login in the bytes `filter` returns,
   ahead of the client's first bytes, and takes the server's answer to
   that login out of the bytes it returns to the client. This is why the
   capability needs `filter`: a manifest that names `upstream_credential`
   without it fails load.
3. `decode` reads what `filter` returned, the login included.

The guest's duties:

- The password MUST NOT reach a statement: not its text, not its
  metadata. The login is the lane's own, so `decode` consumes its bytes
  and reports no statement for them, or one without the password.
- The password MUST NOT be passed to `log`, and MUST NOT be in the
  `error` of a DecodeResult or a RewriteResult: the host logs both and
  sends the first to the client.
- The guest drops its copy once the login is written.

The host's part: it calls the export only on a lane with a pool, and a
lane whose pool holds a password or a Kerberos credential does not start on
a module without the capability for it. It never logs the credential and
puts it on no statement. After the call it overwrites the JSON with zeros,
in its own buffer and at `(ptr,len)` in guest memory, before it calls
`free`.

A lane without a pool never calls the export; the guest then forwards the
client's own login as it is.

A client certificate needs no capability. The host offers it in the TLS
handshake it opens to the upstream on connect, and tells the module
nothing: the guest relays the client's bytes, as on a lane without a pool.
A protocol that starts TLS inside its own stream is not covered.

A pool may hold credentials of different kinds. A connection gets
`upstream_credential`, `upstream_gss` or neither, never both.

## Kerberos login

With `upstream_gss` the host runs the Kerberos exchange and the guest
carries its tokens. The host asks for a ticket to
`<gss_service>/<upstream host>`. Tokens are SPNEGO, with mutual
authentication.

1. After `open` and before the first `decode` or `filter`, the host calls
   `upstream_gss(conn, ptr, len)` one time with the UpstreamGSS JSON. The
   guest keeps the token and answers `0`. A non-zero answer refuses the
   connection, and nothing goes upstream.
2. The guest writes the token in its protocol's login message, ahead of the
   client's first bytes, in what `filter` returns. It holds the client's
   own bytes.
3. When the server's answer passes through `filter`, the guest takes the
   token out of it, does not return it to the client, and calls `gss_step`.
4. After that call the host calls `filter` for the client direction with no
   bytes, `(ptr, len)` = `(0, 0)`. The guest returns the next token's
   message, or, once `done` is true, the client bytes it held. Client bytes
   can arrive before this call: any client call returns what waits first,
   and an empty call with nothing to release returns nothing. The host
   decodes and judges what the guest returns, as any client bytes.

The guest's duties:

- It MUST NOT return a client byte from `filter` for the upstream before
  `gss_step` answered `done: true`. Until then the server has not proved
  who it is.
- A non-empty `error` means close: the guest returns nothing. The host fails
  the connection when the export returns, whatever the guest does.
- A token has the rules of the password above: on no statement, not in
  `log`, not in an `error`. `decode` consumes the login messages and reports
  no statement for them.

The host overwrites the UpstreamGSS JSON with zeros as it does the
credential. A call to `gss_step` after `done` answers with an `error`.

The host offers no per-message wrap: a protocol that needs a SASL GSSAPI
security layer after the login is not supported.

## Failure semantics

All of these fail closed, and none of them reaches another connection or
lane:

- A trap (unreachable, out-of-bounds, stack overflow), a call past
  `call_timeout_ms`, or memory above `memory_limit_pages` closes the
  instance. The call reports an error; the host drops the connection with
  the deny frame if `deny` is available and a close otherwise. Under
  `per_lane` the lane refuses new connections until the host rebuilds the
  instance.
- Malformed output (not JSON, unknown field, an `operation` outside the
  list, `protocol` present) is a decode error for that connection.
- `take_credential` failing, or answering `ok: true` with a malformed or
  missing `statement`, has no error to return through: the host reduces
  the statement to operation `unknown` carrying only the failure text, so
  nothing the guest put on it reaches policy, audit or the analyzer, and
  reports an empty credential, which the gate refuses before policy. The
  instance closes, so the connection drops on its next byte, and a
  credential the module still holds dies with it.
- `upstream_credential` answering non-zero, trapping or passing its
  deadline refuses the connection before any byte is decoded or
  forwarded. `decode` and `filter` fail on that connection from then on.
  `upstream_gss` has the same rule.
- A `gss_step` that answers an `error` fails the connection when the export
  that called it returns: its output is dropped.
- `describe` failing, a capability without its export, an export without
  its capability, `upstream_credential` or `upstream_gss` without `filter`,
  `gss_step` imported without `upstream_gss`, an undeclared import, a
  `protocol` without the `x-` prefix, or a sha256 mismatch refuses the
  module at load, so the lane never starts.

## Conformance

`hoop-inspect -codec-test <module.wasm> [fixtures.json...]` proves the
contract above against a module. The checks that need no knowledge of the
protocol run on every module; the ones that need bytes run over the
author's fixtures.

Fixture file, one or more scripts:

```json
[
  {
    "name": "purge is a delete",
    "options": {"compat_mode": "v4"},
    "steps": [
      {"dir": "client", "hex": "50000000064f52444552...",
       "expect": {"consumed": 11, "statements": [{"operation": "delete", "tables": ["orders"],
                  "metadata": {"x-acmewire.verb": "PURGE"}}]}},
      {"dir": "server", "hex": "52...", "expect": {"consumed": 9, "statements": [{"result": {"row_count": 3}}]}},
      {"dir": "client", "hex": "ff00", "expect": {"error": true}}
    ]
  }
]
```

`expect.statements` compares only the fields it names. `expect.error` true
means `decode` must report an error.

A script may name a `credential`, beside `options`:

```json
{"name": "the lane logs in first",
 "credential": {"user": "app", "password": "fixture-pw-7c1e"},
 "steps": [...]}
```

The runner then hands it to `upstream_credential` after `open` and before
the first step, as the relay does. The first client step decodes what
`filter` built, so its `consumed` counts the guest's login too. A
`credential` on a module that does not declare the capability fails the
script. Use a password no statement holds by chance: check 9 searches for
it.

A script may name a `gss` in its place:

```json
{"name": "the lane logs in with kerberos",
 "gss": {"user": "alice@EXAMPLE.COM", "token": "Zml4dHVyZS10b2stMQ==",
         "steps": [{"in": "Zml4dHVyZS1zcnYtMQ==", "out": "", "done": true}]},
 "steps": [...]}
```

`token`, `in` and `out` are base64. The runner hands `user` and `token` to
`upstream_gss`, and `gss.steps` answers the `gss_step` calls in order: a
call with another token than `in`, or one more call, fails the script.
After a step in which the guest called `gss_step`, the runner makes the
empty client `filter` call, and the statements it releases come last in the
statements of that step; `consumed` does not count them. Check 10 searches
the statements for every token.

Generic checks, every module:

1. `describe` returns a valid manifest; exports and imports match it.
2. `decode` of zero bytes consumes nothing, returns nothing, and does not
   fail.
3. `deny`, when declared, returns at least one byte for a message.
4. Every `operation` a fixture produces is in the allowed list.
5. A trap in the guest surfaces as an error; the host neither hangs nor panics.

Fixture-driven checks:

6. Each script, replayed whole, matches its expectations.
7. Each script, replayed one byte at a time with the host's reassembly,
   produces the same statements: the partial-input rule.
8. Two scripts interleaved step by step on two connections produce, per
   connection, what each produces alone: no state leaks between
   connections, under either instancing mode.
9. `upstream_credential`, when declared, takes a credential on a new
   connection (answers `0`), with or without fixtures; and no statement
   of a script that names a `credential` holds its password.
10. `upstream_gss`, when declared, takes a token on a new connection
    (answers `0`), with or without fixtures; and no statement of a script
    that names a `gss` holds one of its tokens.
