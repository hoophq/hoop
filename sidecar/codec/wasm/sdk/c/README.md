# hoop codec plug-ins in C

`hoop_codec.h` is the whole SDK: one C99 header with the import
declarations of module `hoop`, the `HOOP_EXPORT` attribute, the packed
`u64` helpers every export returns through, `hoop_json_string` to read
the JSON objects the host passes, `hoop_json_base64` and
`hoop_gss_answer` to read the tokens of a Kerberos login, and, under
`HOOP_CODEC_ARENA`, an `alloc`/`free` pair that needs no libc. The
skeleton at the end of the file is a complete plug-in to copy. The ABI
it speaks is `../../abi/ABI.md`.

## Install

The header is a file, not a package. Each SDK release places it in the
[hoophq/plugins](https://github.com/hoophq/plugins) repository as
`sdk/c/hoop_codec.h`, beside `sdk/ABI.md` and `sdk/VERSION`:

```sh
curl -fsSLO https://raw.githubusercontent.com/hoophq/plugins/main/sdk/c/hoop_codec.h
```

Pin the one your plug-in was proven against: `sdk/VERSION` in that
repository names it, and `git log` there shows every version the file
shipped under. A copy of the file in your source tree is the whole
dependency; there is nothing to link. The same header sits in this tree
at the `hoop-codec-vX.Y.Z` tag.

The version is `../VERSION`, shared with the Rust crate and the Go
module. A PR that bumps it (and `../rust/Cargo.toml`) is the release:
the merge to main tags `hoop-codec-vX.Y.Z`, and from that tag the release
workflow opens the hoophq/plugins PR that carries this header.

## Build

```sh
clang --target=wasm32-unknown-unknown -nostdlib -O2 -fno-builtin \
  -Wl,--no-entry -o plugin.wasm plugin.c
```

Linking needs `wasm-ld` (LLVM's lld). `HOOP_EXPORT` sets `export_name`,
so no `--export` flag is needed, and a module calls only the imports it
needs: the linker drops the rest, and a module that never calls
`hoop_analyze_sql` owes the host no `sql_dialect`.

Prove the module against the ABI, then against your fixtures:

```sh
hoop-inspect -codec-test plugin.wasm plugin.fixtures.json
```

## The arena

`HOOP_CODEC_ARENA` gives a bump allocator that lives one export call at
a time. Every region allocated during a call, the host's input, what an
import returns, your scratch and the output, stays put until the export
returns; `free` is a no-op. Each export calls `hoop_arena_reset()` as its
last act, and the first `alloc` of the next call rewinds the arena. So
`hoop_take` hands back bytes that survive whatever the export allocates
after it. The skeleton in the header shows the pattern.

`test.sh` compiles `arena_test.c` and `json_test.c` with the native C
compiler (`CC`, default `cc`) and runs them: the lifetime rule above and
the JSON readers, proven without a wasm target. `make
test-sidecar-plugins` runs it.

## The upstream credential

A module that names the `upstream_credential` capability (which needs
`filter`) exports `upstream_credential(conn, json, len) -> u32`. The host
calls it one time per connection, after `open` and before the first
`decode` or `filter`, on a lane that holds an upstream credential:

```c
static uint8_t user[64], password[128];
static int32_t user_len = -1, password_len = -1;

HOOP_EXPORT("upstream_credential")
uint32_t my_upstream_credential(uint32_t conn, const uint8_t *json, uint32_t len) {
    (void)conn;
    user_len = hoop_json_string(json, len, "user", user, sizeof user);
    password_len = hoop_json_string(json, len, "password", password, sizeof password);
    return user_len < 0 || password_len < 0;   /* non-zero refuses the connection */
}
```

`hoop_json_string` resolves every JSON escape and returns `-1` for a key
that is absent or a value that does not fit. Your `filter` then writes the
protocol's login with these bytes ahead of the client's first bytes.
Never copy the password into a statement or into `hoop_log`, and
overwrite your copy once the login is written. The header needs
`-fno-builtin`, as the build line above has it.

## The Kerberos login

A module that names the `upstream_gss` capability (which needs `filter`
and the manifest key `gss_service`) exports
`upstream_gss(conn, json, len) -> u32`. The host runs the exchange with
`<gss_service>/<upstream host>`, and the module carries its SPNEGO tokens:

```c
static uint8_t token[16384];
static int32_t token_len = -1;
static int done;

HOOP_EXPORT("upstream_gss")
uint32_t my_upstream_gss(uint32_t conn, const uint8_t *json, uint32_t len) {
    (void)conn;
    token_len = hoop_json_base64(json, len, "token", token, sizeof token);
    return token_len < 0;   /* non-zero refuses the connection */
}

/* In filter, for a token `reply` of the server: */
uint32_t answer_len;
const uint8_t *answer = hoop_take(hoop_gss_step(reply, reply_len), &answer_len);
token_len = hoop_gss_answer(answer, answer_len, token, sizeof token, &done);
```

1. `filter` for the client writes the token in the protocol's login
   message and holds the client's bytes.
2. `filter` for the server gives each token of the upstream to
   `hoop_gss_step`. A `token_len` of `-1` means the exchange failed: call
   `__builtin_trap()`, and the host closes the connection.
3. The host then calls `filter` for the client with no bytes. Return the
   next token, or the held bytes once `done` is 1. No client byte may go
   upstream before that.

A client call with real bytes can come before that empty one, so each
client call returns what waits first. The buffer must hold the base64
text, which is 4 bytes for each 3 of the token. Never copy a token into a
statement or into `hoop_log`. The host offers no per-message wrap, so a
protocol that needs a SASL GSSAPI security layer is not supported.
