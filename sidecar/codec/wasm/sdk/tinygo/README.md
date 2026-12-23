# hoop codec plug-ins in Go (TinyGo)

Package `codec` (module `github.com/hoophq/hoop/sidecar/codec/wasm/sdk/tinygo`)
is the Go SDK for the plug-in ABI in `../../abi/ABI.md`. A plug-in
implements `codec.Codec`, the capability interfaces it supports, and calls
`codec.Serve` from an `init` function. `example/acmewire` is a complete
plug-in and the template to copy.

## Install

```sh
go get github.com/hoophq/hoop/sidecar/codec/wasm/sdk/tinygo@v0.1.0
```

The module sits below the repository root, so its tag carries the module
path as a prefix: `sidecar/codec/wasm/sdk/tinygo/vX.Y.Z`. The repository's
own release tags (`1.162.0` and the like) do not version this module.

The version is `../VERSION`, shared with the Rust crate and the C header.
A PR bumps that file and `../rust/Cargo.toml` together; the merge to main
tags `hoop-codec-vX.Y.Z`, and the release workflow pushes this module's
tag at the same commit, so `vX.Y.Z` of the module is the tree the crate
`X.Y.Z` was published from. No tag is pushed by hand.

The `go` directive is 1.26, the Go minor the repository's CI runs.
TinyGo 0.43 supports Go 1.25 through 1.27, so TinyGo 0.43 with Go 1.26
or 1.27 builds a plug-in on this module.

## Build

```sh
tinygo build -o acmewire.wasm -target wasm-unknown \
  -tags hoop_deny,hoop_filter,hoop_rewrite,hoop_credential,hoop_content \
  ./example/acmewire
```

Each optional export lives in a file behind a build tag, so the exports of
the module and the `capabilities` of the manifest cannot disagree: the
host refuses a capability without its export and an export without its
capability, and `describe` traps when the manifest names a capability the
tags did not turn on, or one the codec's type does not implement.
`describe` probes one codec from the factory; a factory that hands a
later connection a type without the interface traps in that capability
export instead, with the connection and the capability named, and the
host reports the trap and drops the instance's connections.

| tag | capability | interface | exports |
|---|---|---|---|
| `hoop_deny` | `deny` | `Denier` | `deny` |
| `hoop_filter` | `filter` | `Filterer` | `filter` |
| `hoop_rewrite` | `rewrite` | `Rewriter` | `enable_rewrite`, `rewrite`, `flush` |
| `hoop_credential` | `credential` | `CredentialSource` | `take_credential` |
| `hoop_upstream_credential` | `upstream_credential` | `UpstreamPresenter` | `upstream_credential` |
| `hoop_upstream_gss` | `upstream_gss` | `GSSPresenter` | `upstream_gss` |
| `hoop_content` | `content` | `ContentRenderer` | `content` |

`hoop_upstream_credential` needs `hoop_filter`: `UpstreamCredential`
receives the user and the password of a lane that holds an upstream
credential, one time, before the first byte, and `Filter` writes the
protocol's login with them ahead of the client's first bytes. Never put
the password on a statement, in `Log` or in an error. The
`UpstreamCredential` value prints its user and never its password.

`hoop_upstream_gss` needs `hoop_filter` and `Manifest.GSSService`. The host
runs a Kerberos exchange with `<GSSService>/<upstream host>`, and the codec
carries its SPNEGO tokens:

1. `UpstreamGSS` receives the user and the first token. Keep the token.
2. `Filter` for the client writes the token in the protocol's login
   message and holds the client's bytes.
3. `Filter` for the server gives each token of the upstream to `GSSStep`.
   Keep the token it answers. On an error, return nothing: the host closes
   the connection.
4. The host then calls `Filter` for the client with no bytes. Return the
   next token, or the held bytes once done. No client byte may go upstream
   before that.

A client call with real bytes can come before that empty one, so each
client call returns what waits first. Never put a token on a statement or
in `Log`. The host offers no per-message wrap, so a protocol that needs a
SASL GSSAPI security layer is not supported.

`-target wasm-unknown` is the freestanding target: no WASI, no scheduler,
and `main` never runs, so you call `Serve` from `init`. TinyGo exports
`_initialize`, which the host calls first and which runs those `init`
functions. `-opt=z -no-debug` shrinks the artifact.

## Not in go.work

This module is absent from the repository's `go.work`: the workspace pins
a Go version TinyGo does not follow, and `make test-sidecar` filters its
module walk against `go.work`. Under the workspace `go` refuses to work
here, so every command needs `GOWORK=off`:

```sh
GOWORK=off go test ./...
GOWORK=off go vet -tags hoop_deny,hoop_filter,hoop_rewrite,hoop_credential,hoop_content,hoop_upstream_credential,hoop_upstream_gss ./...
```

The package compiles and its tests run with the standard toolchain:
`host_tinygo.go` declares the `hoop` imports under the `tinygo` build tag
only, and off the relay the data-returning ones panic naming the import
while `Log` goes to stderr. This lets a plug-in unit-test its codec on the
host.

## No `.wasm` ships here

The SDK ships no artifact. Build `example/acmewire` with the command
above; it implements the same protocol as the Rust fixture under
`../../testdata`, so the same fixtures prove it:

```sh
hoop-inspect -codec-test acmewire.wasm ../../testdata/acmewire.fixtures.json
```
