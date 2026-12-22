# Credential swap

An overlay on the stack in the parent directory: the sidecar terminates the
client's login on the `appdb` lane and logs in upstream with a credential it
holds. The lane asks the client for nothing: any login user, any or no
password. The client never holds a database password.

```
psql ──TLS──> envoy :5432 ──TLS──> hoop-inspect :15432 ──TLS──> appdb
 user=<any>                         opa picks by context.access   as appuser (rw) or app_ro (ro)
 no password
```

## Run it

```bash
./run.sh --rebuild
docker compose -f docker-compose.yml -f credentials/docker-compose.credentials.yml up -d --build --wait --renew-anon-volumes
../../../sidecar/scripts/dev/credentials-check.sh
docker compose -f docker-compose.yml -f credentials/docker-compose.credentials.yml down -v
```

## What the check shows

1. **Swap.** `psql` logs in as any user with no password. The lane's OPA
   rule `credential` (`opa/authz.rego`) maps `context.access: rw` to the `rw`
   pool entry, and the upstream login is `appuser` from two files under
   `/run/hoop-creds`.
2. **Boundary.** `SET ROLE` inside a swapped session is refused by a
   guardrail every pool lane carries. The lane's own guardrail still refuses
   a `DELETE`.
3. **Vault.** The `appdb-vault` lane reads `secret/data/appdb` at every
   login. With the `vault` container paused, the login still works with the
   last secret read, and the sidecar logs the outage once.
4. **SDS file.** The `appdb-sds` lane reads an Envoy SDS file at every login,
   so a rotated file needs no restart. A broken or removed file keeps the
   last valid secret.
5. **Person.** The config names an `owner`. The `appdb-person` lane has one
   entry for every person, `path: /run/hoop-creds/sds/{person}.yaml`, and
   logs in with the owner's file.
6. **Audit.** `session_start` names the owner as principal and carries
   `login_user`, `credential` and `upstream_user`. The database password
   never appears in the trail.

Set `context.access: ro` in `config-credentials.yaml` and the database sees
`app_ro`. Any other value refuses the login, and the trail holds one
violation under rule `credential`.

## What is real and what is faked

| Piece | Here | In the customer's environment |
|---|---|---|
| client TLS on the postgres lane | the sidecar's own, keypair from `creds-seed` | the same, or whatever fronts the sidecar |
| database roles | `appuser` and `app_ro`, password files in a named volume | Kubernetes Secrets through `credentials.secretMounts` in the helm chart |
| Vault | dev mode, its own TLS, the root token in a file | the customer's Vault, with the `kubernetes` login |
| SDS | a file in the named volume | the file or the SDS server Envoy reads |

## Files

| Path | What it is |
|---|---|
| `docker-compose.credentials.yml` | the overlay: `creds-seed`, `vault`, `vault-seed`, the read-only role, the sidecar's config and credential volume |
| `config-credentials.yaml` | sidecar config: the `owner`, the `credentials` sources, the `appdb` lane with `credentials` and `context`, the `appdb-vault`, `appdb-sds` and `appdb-person` lanes |
| `seed-roles.sql` | `app_ro`, SELECT only |
