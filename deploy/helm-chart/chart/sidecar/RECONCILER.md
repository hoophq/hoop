# Reconciler contract

What a GitOps reconciler sends the control plane for one sidecar, in order. Every call is idempotent; re-apply on each sync. Admin token in `Authorization: Bearer`; paths under `/api`.
## 1. The sidecar: lanes

`PUT /sidecars/<name>` replaces the stored document. A first sync creates it with `POST /sidecars` (same body plus `name`; the response carries the one-time `token`, unused under `controlPlane.identity`).

```json
{
  "configuration": {
    "admin": {"listen": "0.0.0.0:19000"},
    "credentials": {"secret_files": {"dir": "/run/secrets"}},
    "listeners": [{
      "name": "appdb", "protocol": "postgres", "listen": "0.0.0.0:15432",
      "upstream": "appdb.default.svc:5432",
      "downstream_tls": {"cert_file": "/etc/hoop-inspect/tls/tls.crt", "key_file": "/etc/hoop-inspect/tls/tls.key"},
      "credentials": {
        "pool": [
          {"name": "rw", "source": "secret_files", "user_file": "/run/secrets/appdb-rw/user", "password_file": "/run/secrets/appdb-rw/password"}
        ],
        "select": {"rules": [{"when": {"context.env": "prod"}, "credential": "rw"}]}
      },
      "context": {"env": "prod", "team": "payments"}
    }]
  }
}
```

A `422` names the lane and the key the sidecar would refuse (a pool `source` the build lacks, `credentials` on an `ica` lane, a pool of two without `select.opa`).

## 2. Slack channels per lane
`PUT /sidecars/<name>/slack-channels`. A lane left out posts to the org default.
```json
{"listeners": [{"name": "appdb", "channels": ["C0APPDB"]}]}
```
