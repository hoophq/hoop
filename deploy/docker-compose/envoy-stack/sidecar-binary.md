# Running `hoop start sidecar` from the agent image

Use the `hoop` binary in an existing agent or gateway image. Match the
command to the image tag:

| Image tag | Command | Config variable |
|---|---|---|
| **1.149.0 or newer** | `hoop start sidecar` | `HOOP_SIDECAR_CONFIG` |
| 1.126.0 – 1.148.x | `hoop start inspect` | `HOOP_INSPECT_CONFIG` |
| below 1.126.0 | not available | — |

From 1.149.0, `inspect` is a deprecated alias and `HOOP_INSPECT_CONFIG`
remains a fallback. Older images do not recognize `sidecar`. These examples
pin the agent image (`hoophq/hoopdev`) to 1.149.0; the gateway image is
`hoophq/hoop`. Both support `linux/amd64` and `linux/arm64`.

```bash
docker pull hoophq/hoopdev:1.149.0
docker run --rm --entrypoint hoop hoophq/hoopdev:1.149.0 start sidecar --help
```

## Write and validate the config

Use a disposable Postgres database reachable as `appdb:5432`. Keep the
unauthenticated API on port 19002 private. This standalone example denies
destructive SQL and masks the `ssn` column on the way back:

```yaml
# config.yaml
log_level: info

admin:
  listen: 0.0.0.0:19000     # /healthz /readyz
  api_listen: 0.0.0.0:19002 # /stats /metrics /config /events /api/*; no auth, omit to turn off

audit:
  file: "-"                 # stdout as JSON lines
  memory_buffer: 256
  query_sessions: 500       # required for GET /api/sessions; omit it and that route 404s
  fail_open: false          # the default: a statement whose audit write failed is refused

guardrails:                 # Hoop's own rules, inherited by every listener
  mode: enforce             # the default; observe evaluates and records, denying nothing

listeners:
  - name: appdb
    protocol: postgres
    listen: 0.0.0.0:15432   # what your client connects to
    upstream: appdb:5432    # the real database
    guardrails:
      rules:
        - name: no-destructive-sql
          type: operation
          operations: [drop, delete, truncate]
          message: destructive statements are not permitted on appdb
    mask:
      rules:
        - {name: ssn-column, columns: [ssn], strategy: partial, keep_last: 4}
```

Check it before you deploy it. This starts no listener and needs nothing
running:

```bash
docker run --rm -v "$PWD/config.yaml:/etc/hoop-inspect/config.yaml:ro" \
  --entrypoint hoop hoophq/hoopdev:1.149.0 \
  start sidecar --config /etc/hoop-inspect/config.yaml --validate
```

```
config OK: 1 listener(s)
  license: missing, running the free tier. Add one with the license flag, the HOOP_LICENSE environment variable, or the "license" key in the config file
  limits: 1 guardrail rule(s), 1 data masking rule(s)
  appdb            postgres  enforcing 1 rule(s) + masking
```

The free tier allows one mask rule. To also mask email, supply a license
with `--license` or `HOOP_LICENSE` and append this rule under `mask.rules`:

```yaml
- {name: emails, entities: [EMAIL_ADDRESS], strategy: redact}
```

Check the resolved rule count after inheritance. See the
[configuration reference](https://hoop.dev/docs/setup/configuration/hoop-sidecar/config-file) for rule types and masking.

---

## Option 1 — exec into a running container (fastest, no rebuild)

Use the running agent container for a temporary test. Replace
`<agent-container>` and `<pod>` with the actual names.

```bash
# 1. Put the config inside the container that is already running.
docker cp config.yaml <agent-container>:/tmp/inspect.yaml

# 2. Check it.
docker exec <agent-container> hoop start sidecar --config /tmp/inspect.yaml --validate

# 3. Start the relay as a second process.
docker exec -d <agent-container> \
  sh -c 'hoop start sidecar --config /tmp/inspect.yaml > /tmp/inspect.log 2>&1'

# 4. Confirm it is up.
docker exec <agent-container> curl -s localhost:19000/healthz     # ok
docker exec <agent-container> cat /tmp/inspect.log
```

On Kubernetes the same three steps, with `kubectl`:

```bash
kubectl cp config.yaml <pod>:/tmp/inspect.yaml -c agent
kubectl exec <pod> -c agent -- hoop start sidecar --config /tmp/inspect.yaml --validate
kubectl exec <pod> -c agent -- \
  sh -c 'nohup hoop start sidecar --config /tmp/inspect.yaml > /tmp/inspect.log 2>&1 &'
```

Both are ephemeral by construction: a pod restart, a rollout or an OOM kill
takes the relay with it and does not bring it back. Use option 2 or 3 for
anything that has to survive.

---

## Option 2 — extend the image, change `CMD`

The relay becomes the container's main process, so the supervisor restarts it
like anything else. This container runs the relay **instead of** the agent.

```dockerfile
# Dockerfile
ARG HOOP_TAG=1.149.0
FROM hoophq/hoopdev:${HOOP_TAG}

COPY config.yaml /etc/hoop-inspect/config.yaml
ENV HOOP_SIDECAR_CONFIG=/etc/hoop-inspect/config.yaml

# Fail the build, not the pod, when the config is wrong.
RUN hoop start sidecar --config /etc/hoop-inspect/config.yaml --validate

CMD ["hoop", "start", "sidecar"]
```

```bash
docker build -t my-hoop-inspect:1.149.0 .
docker run -d --name inspect -p 15432:15432 -p 19000:19000 -p 127.0.0.1:19002:19002 my-hoop-inspect:1.149.0
```

`HOOP_SIDECAR_CONFIG` supplies the path. For shared images, mount the file
instead of baking it in. Remove `COPY` and the build-time `RUN` and validate
the mounted config before rollout.

---

## Option 3 — a second container, same image (recommended for Kubernetes)

Keeps the agent doing its job and gives the relay its own lifecycle, restart
policy and resource limits. Same image, different `command`.

```yaml
# In the hoopagent Deployment, alongside the existing `agent` container.
containers:
  - name: agent
    image: hoophq/hoopdev:1.149.0
    # ... unchanged

  - name: hoop-inspect
    image: hoophq/hoopdev:1.149.0        # the very same image
    command: ["hoop", "start", "sidecar"]
    env:
      - name: HOOP_SIDECAR_CONFIG
        value: /etc/hoop-inspect/config.yaml
      # Usage analytics identity. A pod's hostname changes on every
      # rollout, so without these each deploy reports as a new sidecar on
      # a new host. Both are hashed before they are sent. Omit
      # HOOP_SIDECAR_ID when connecting to a control plane (the token is
      # the identity), and set HOOP_SIDECAR_ANALYTICS=off to send nothing.
      - name: HOOP_SIDECAR_ID
        value: appdb-relay
      - name: HOOP_HOST_ID
        valueFrom:
          fieldRef:
            fieldPath: spec.nodeName
    ports:
      - {containerPort: 15432, name: pg}
      - {containerPort: 19000, name: admin}
      - {containerPort: 19002, name: api}
    readinessProbe:
      httpGet: {path: /healthz, port: 19000}
    volumeMounts:
      - name: inspect-config
        mountPath: /etc/hoop-inspect
        readOnly: true

volumes:
  - name: inspect-config
    configMap:
      name: hoop-inspect-config          # kubectl create configmap hoop-inspect-config --from-file=config.yaml
```

Two containers in one pod share a network namespace, so **they cannot both bind
15432, 19000 or 19002**. That is fine here (only the relay binds them) and it is the
first thing to check if the container exits with `address already in use`.

Point your client at the relay's port instead of the database's, and change
nothing else.

---

## Prove it works

Only run this test against disposable data. Set `PGHOST` to the relay host
and use a trusted private network.

```bash
# Masked on the way back.
export PGPORT=15432 PGSSLMODE=disable PGUSER=appuser PGDATABASE=appdb
psql -c 'SELECT name, ssn FROM customers;'
```

```
 name  |     ssn
-------+-------------
 Alice | ***-**-4321
 Bob   | ***-**-9876
```

```bash
# Refused, in a real pgwire error frame with your own message.
psql -c 'DELETE FROM customers WHERE id = 1;'
```

```
FATAL:  destructive statements are not permitted on appdb
```

The row is still there. The statement never reached the database.

**This example uses plaintext.** It sets no `downstream_tls`, so the client
uses `PGSSLMODE=disable`. Encryption on the database hop is independent;
see [upstream TLS](https://hoop.dev/docs/setup/configuration/hoop-sidecar/config-file#upstream-tls).

### Read the evidence

```bash
curl -s localhost:19002/stats                  | python3 -m json.tool
curl -s 'localhost:19002/api/sessions?limit=5' | python3 -m json.tool
curl -s localhost:19002/config                 | python3 -m json.tool
```

```json
{"listeners": [{"name": "appdb", "addr": "[::]:15432",
                "active": 0, "total": 2, "denied": 1}],
 "version": "1.149.0"}
```

`/config` reports what each lane **resolved** to after inheritance, which is
where to start when a rule you wrote never fires. Every statement also lands
in the audit stream on stdout as one JSON line:

```json
{"level":"INFO","msg":"statement denied","listener":"appdb",
 "session":"da7b02e2…","rule":"no-destructive-sql",
 "message":"destructive statements are not permitted on appdb"}
```

---

## Turning on AI risk analysis

For this example, merge the top-level `analyzer` and the `appdb` listener
settings below into `config.yaml`. The sidecar sends matching statements
to the provider. Check what data may leave your network before enabling it.
See [risk analysis](https://hoop.dev/docs/setup/configuration/hoop-sidecar/risk-analysis) for provider setup,
prompts, trigger rules and cache behavior.

```yaml
analyzer:
  provider: vertex                 # vertex | anthropic | openai
  model: claude-sonnet-4-5@20250929
  extra: {project: my-gcp-project, region: global}
  # credentials_file omitted -> Application Default Credentials.
  # On GKE with Workload Identity there is then no credential on disk at all.
  timeout_sec: 10
  fail_open: false                 # the default; see below
  send: redacted                   # raw | redacted | refuse
  cache: {size: 4096, ttl_sec: 900}
  max_calls: 500

listeners:
  - name: appdb
    # ... as above
    analyzer:                        # this lane's analyzer, beside guardrails
      trigger: {operations: [update, delete]}
      high: block
      medium: warn
      low: allow
      message: refused by risk analysis
```

For Vertex, `--validate` attempts to mint a token. Check the credential and
`roles/aiplatform.user` binding if validation fails. Limit costs with a
trigger, a cache and a call budget. Without a trigger the model can receive
every statement shape.

For a trial, set all three risk levels to `warn`. Review `by_risk` in
`/api/stats` before enabling `block`.

### For an HTTP lane, turn on body capture

To include a POST payload, enable body capture on the HTTP listener:

```yaml
  - name: api
    protocol: http
    listen: 0.0.0.0:18080
    upstream: internal-api:8080
    http:
      capture_body: true
      max_body_bytes: 8192
      headers: [Content-Type]      # authorization is refused at startup
    analyzer:
      trigger: {resources: ["/orders/**"]}
      high: block
```

Only allowlist headers the model may see. The input includes the path and
query string. `send: redacted` runs detection over the whole input.

### Reading the verdicts

Audit entries include risk even for allowed statements. Each session
reports the highest risk it reached.

```bash
curl -s 'localhost:19002/api/sessions?limit=5' | python3 -m json.tool
curl -s localhost:19002/api/stats              | python3 -m json.tool
```

### The credential

Use a file path, not the secret itself, in the config. Keep credentials
out of environment variables and container metadata.

**On GKE, GCE or Cloud Run, use no credential at all.** Omit
`credentials_file` and Vertex resolves Application Default Credentials, so the
pod's identity is the credential and nothing sits on disk to leak or rotate:

```bash
gcloud iam service-accounts add-iam-policy-binding \
  hoop-inspect@$PROJECT.iam.gserviceaccount.com \
  --role roles/iam.workloadIdentityUser \
  --member "serviceAccount:$PROJECT.svc.id.goog[default/hoop-inspect]"
```

**Anywhere else, mount a file.** Keep it in its own volume so the ConfigMap
stays safe to read and diff:

```yaml
  - name: hoop-inspect
    volumeMounts:
      - {name: inspect-config, mountPath: /etc/hoop-inspect,  readOnly: true}
      - {name: llm-key,        mountPath: /run/secrets/vertex, readOnly: true}
volumes:
  - name: llm-key
    secret:
      secretName: hoop-inspect-llm
      defaultMode: 0400        # required, see below
```

`defaultMode: 0400` is not optional. Kubernetes mounts secret files `0644` by
default and the relay refuses that, naming the mode:

```
credential file is writable or executable by group, or open to other:
/run/secrets/vertex/key.json is 0644, want 0640 or stricter
```

Writing the file by hand, use `printf` rather than `echo`, which appends a
newline:

```bash
printf '%s' "$KEY" > /run/secrets/anthropic-key && chmod 600 $_
```

### The fail-closed default

On a provider outage, a statement the model could not classify is denied. Set
`fail_open: true` to log the error and let it through if local rules and OPA
allow it. A lane that holds statements for approval still denies it. Older
sidecars allow when the key is absent; write `fail_open: false` to deny on
every version.

---

## What costs people time

**`guardrails.mode` defaults to `enforce`.** A lane with rules denies on the
first deploy, and there is no third key to remember. The old field was
`policy.enforce`, it defaulted to `false`, and a lane with rules and no
`enforce: true` audited everything and denied nothing. Configs upgrading from
that spelling start denying on the next restart, so run `--validate` and read
the resolved rule count per lane before you restart.

**`mode: observe` runs every rule and denies nothing.** The lane builds the
same chain, allows the statement, and writes the rule that would have refused
it into the audit record. A week of that tells you what
enforcement would cost:

```bash
jq -r 'select(.metadata["guardrails.would_deny"]) | .metadata["guardrails.would_deny"]' \
  audit.jsonl | sort | uniq -c | sort -rn
    412 customers-is-crm-owned
      7 no-unbounded-delete
      1 no-schema-changes
```

`observe` still evaluates the rules. To skip evaluation, use
`guardrails: {rules: []}`.

**Masking column rules beat detection.** `{columns: [ssn]}` masks whatever is
in that column, whatever it looks like. Entity rules depend on the detector
recognizing the value, and the detector deliberately refuses obvious fixtures
like `123-45-6789`. Use a column rule when the protocol names the value, an
entity rule when it does not.

---

## Where to go next

- [Sidecar configuration](https://hoop.dev/docs/setup/configuration/hoop-sidecar/config-file): listener settings, masking, Unix sockets, upstream TLS and OPA.
- [`deploy/docker-compose/envoy-stack`](./README.md):
  a runnable stack: Envoy terminating TLS, OPA answering reachability, the
  relay behind it, Postgres and an HTTP service behind that. `./run.sh` then
  `./demo.sh`.
