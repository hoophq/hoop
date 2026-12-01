# hoopsidecar-chart

Deploys the hoop inspection sidecar: a relay that decodes the wire protocol
between a client and a database or API, evaluates each statement against
policy, records an audit trail, and masks sensitive values on the way back.

It routes nothing. It terminates client TLS only on a lane that sets
`downstream_tls` (postgres, clickhouse, http, grpc and spanner). Otherwise,
run it behind something that owns the network path and identity, typically
an Envoy sidecar forwarding plaintext over loopback, or a Service in front of
these pods.

## Install

```bash
helm install hoopsidecar ./deploy/helm-chart/chart/sidecar -f my-values.yaml
```

A minimum `my-values.yaml`:

```yaml
config:
  admin:
    listen: '0.0.0.0:19000'
  audit:
    file: '-'
  listeners:
    - name: appdb
      protocol: postgres
      listen: '0.0.0.0:15432'
      upstream: appdb.default.svc.cluster.local:5432
```

Clients then reach the lane at `hoopsidecar.<namespace>.svc.cluster.local:15432`.

The image reference lives only in `values.yaml` (`image.repository`,
`image.tag`). A release installed when the defaults sat in the templates has no
image values, so `helm upgrade --reuse-values` refuses to render. Upgrade it
with `--reset-then-reuse-values`, or set `image.repository` and `image.tag`.

## Ports

The chart declares exactly one port, literally: **19000**, the admin server.
The same number is written into the Deployment's `containerPort`, the Service,
and both probes. It is not configurable — 19000 is what every config under
`deploy/docker-compose/` binds and what `sidecar/daemon/firstrun.go` names as
the convention.

`config.admin.listen` therefore has to be `0.0.0.0:19000`. A config that omits
it or moves it is **refused at render**, because the relay disables the admin
server when the address is empty and the probes would otherwise poll a closed
port and fail every pod:

```
config.admin.listen is "0.0.0.0:9901" but this chart probes /healthz on 19000.
Use '0.0.0.0:19000'
```

Under `controlPlane.url` or `existingConfigMap` the chart cannot see the
config, so that check does not run and putting admin on 19000 is yours to get
right.

Port 19000 serves only `/healthz`, `/readyz` and the token-gated ICA
`POST /v1/drain`. The read routes (`/stats`, `/metrics`,
`/config`, `/events`, `/api/*`) have no authentication and are on a separate
listener, `config.admin.api_listen`, off unless set. The chart does not
declare or publish it; reach it with `kubectl port-forward`:

```yaml
config:
  admin:
    listen: '0.0.0.0:19000'
    api_listen: '127.0.0.1:19002'
```

`/readyz` answers 200 once a config is loaded and every lane serves, and its
JSON body says what is not: `config_loaded`, `lanes_open` with each lane's
state, `valid_license`, `connected_to_control_plane`. A control plane lost
after boot shows in the body only; it never makes the pod unready. The
kubelet never shows a probe's body; read it through a port-forward, which
stays in the foreground, so run the two commands in two terminals:

```sh
kubectl port-forward deploy/<deployment> 19000   # terminal 1
curl -s localhost:19000/readyz                    # terminal 2
```

`<deployment>` is `<release>-hoopsidecar`, or `<release>` itself when the
release name already contains `hoopsidecar` (`fullnameOverride` replaces
both); `kubectl get deploy -l app.kubernetes.io/instance=<release>` prints it.

Under `controlPlane.url`, the admin server binds only after the first
handshake, so while the sidecar waits for the control plane the probes on
19000 read a refused connection: the startup probe counts it as not started,
and the pod is not ready. The chart keeps every probe on 19000, because images
older than ENG-852 serve no other health port.

The container sets `terminationMessagePolicy: FallbackToLogsOnError`. When the
relay exits with an error, `kubectl describe pod` shows the end of its log as
the termination message: a refused token, a config this build cannot load, a
control plane that did not answer within 5 minutes.

**Lane ports are not declared on the pod.** A `containerPort` is informational
in Kubernetes, and a lane bound to a unix socket has no port at all.

Publishing them is `laneServices`, a map of Services — one Kubernetes Service
per entry:

```yaml
laneServices:
  internal:
    enabled: true
    ports:
      - {name: postgres, port: 15432}
      - {name: http, port: 18080}

  public:
    enabled: true
    type: LoadBalancer
    ports:
      - {name: postgres, port: 5432, targetPort: 15432}
    annotations:
      service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing
    loadBalancerSourceRanges: ["203.0.113.0/24"]
```

A map and not one multi-port Service, because Service type and every cloud
load-balancer knob — internal vs internet-facing, LB class, source ranges,
traffic policy — are per-Service and not per-port. One lane internal and
another public is two objects, and nothing can collapse them into one. A map
also merges across values files, which a list indexed by position does not.

Ports here are literal. The chart does not read them from `config.listeners`,
so keep the two in step: a Service pointing at a port nothing binds is accepted
by Kubernetes and reaches nothing.

The admin Service is separate and unaffected — always ClusterIP, always 19000.

> **Before setting `type: LoadBalancer`.** The relay terminates no client TLS
> unless the lane sets `downstream_tls`, and that is accepted on **postgres,
> clickhouse, http, grpc and spanner only**. On every other protocol it is
> refused at startup, so those lanes are always plaintext. A
> public load balancer in front of a plaintext lane puts credentials and query
> results in the clear on the internet. Expose a lane publicly only when the
> lane terminates TLS itself, or when something in front of it does.
> `loadBalancerSourceRanges` narrows who can reach it; it does not encrypt.
> `deploy/managed-agents/http/` is a worked example: one public http lane with
> `downstream_tls` and a caller token. `deploy/managed-agents/kubernetes/` is
> another, for kubectl, and `deploy/openai-agents/kubernetes/` is the same for
> an OpenAI-hosted agent.

**The review MCP server** (`mcp.listen` in the sidecar config) is published
the same way, and only on ClusterIP: it has no authentication. Bind it to
`0.0.0.0:8765` and add one entry:

```yaml
laneServices:
  mcp:
    enabled: true
    ports:
      - {name: mcp, port: 8765}
```

Agents then use `http://<fullname>-mcp.<namespace>.svc:8765/mcp`, where
`<fullname>` is the chart's full name (`kubectl get svc` shows it).
See "Agents over MCP" in `sidecar/README.md`.

A hand-written Service still works for anything the block does not cover — the
selector is `app.kubernetes.io/name: hoopsidecar` plus
`app.kubernetes.io/instance: <release>`.

The numbers to use are this project's conventions, the same ones every config
under `deploy/docker-compose/` binds:

| Port | Lane |
|---|---|
| 19000 | admin: `/healthz`, `/readyz`, `POST /v1/drain` |
| 19002 | admin API (`admin.api_listen`, off unless set, not published): `/stats`, `/metrics`, `/config`, `/events`, `/api/*` |
| 15432 | postgres |
| 18080 | http |
| 11433 | mssql |
| 18443 | grpc |
| 29010 | spanner |
| 8765 | review MCP server (`mcp.listen`), ClusterIP only |

`mysql` and `mongodb` have no established number here — pick your own.

## Configuration

| Value | Description |
|---|---|
| `image.repository` | Container image. Default `hoophq/hoopsidecar` |
| `image.tag` | Image tag. Default `latest`, an alias of the unsuffixed `<version>` |
| `image.pullPolicy` | Default `Always` |
| `config` | The sidecar config document, rendered into a ConfigMap and mounted at `/etc/hoop-inspect/config.yaml` |
| `existingConfigMap` | Mount a ConfigMap you manage instead, key `config.yaml`. Mutually exclusive with `config` |
| `configRevision` | Rollout trigger for `existingConfigMap`. Change it whenever that ConfigMap's content changes, or the pods never pick it up |
| `license` | License document or a path to one → `HOOP_LICENSE`. Changing it rolls the pods; see "Rotating the license without a restart" |
| `controlPlane.url` | Control Plane to take the running config from → `HOOP_CONTROL_PLANE_URL` |
| `controlPlane.token` | Token from the sidecar's registration → `HOOP_SIDECAR_TOKEN`. Exclusive with `controlPlane.identity` |
| `controlPlane.identity` | Authenticate with the pod's own identity instead of a token → `HOOP_SIDECAR_IDENTITY_TYPE`. `kubernetes` mounts a projected token with audience `controlPlane.identityAudience` and sets `HOOP_SIDECAR_IDENTITY_TOKEN_FILE` to it; `gcp` reads a Google ID token from the metadata server; `spiffe` reads a JWT-SVID from the Workload API socket the chart mounts (see `spiffe.*`). The control plane creates the sidecar on first contact; see "Service account identity" below |
| `controlPlane.identityAudience` | Audience of the identity token. Default: `controlPlane.url`. Set it when one control plane serves several organizations; see "Several organizations on one control plane" below. Under `gcp` and `spiffe` → `HOOP_SIDECAR_IDENTITY_AUDIENCE`. Refused without `controlPlane.identity` |
| `controlPlane.tokenExpirationSeconds` | Lifetime of the projected token under `identity: kubernetes`. Default `3600`. An integer, minimum `600`: the chart refuses to render otherwise. The kubelet rotates it |
| `spiffe.enabled` | Mount the SPIFFE Workload API socket at `/run/spire/sockets` without `identity: spiffe`, for the `spiffe` credential source alone. Default `false`; `identity: spiffe` mounts it regardless |
| `spiffe.socketHostPath` | Reach the socket through a `hostPath` to this directory instead of the `csi.spiffe.io` CSI volume. Empty uses the driver. Refused when nothing mounts the socket |
| `spiffe.tokenFile` | Under `identity: spiffe`, read the JWT-SVID from this file (written by spiffe-helper) → `HOOP_SIDECAR_IDENTITY_TOKEN_FILE`, instead of the socket. Mount the file with `extraVolumes` |
| `credentials.secretMounts` | List of `{name, secretName, mountPath, defaultMode}`: one Secret volume and read-only mount each, for the files a lane's credential pool names. `defaultMode` default `0400`. All three names required; a `name` used twice, by another mount or an `extraVolumes` entry, is refused |
| `kerberos.ccache.hostPath`, `kerberos.ccache.secretName` | The Kerberos credential cache the `kerberos` credential source reads: a node path or a Secret (mounted `0400`). One of the two, or neither |
| `kerberos.ccache.mountPath` | Where the cache lands, read-only. Default `/run/krb5` |
| `analytics.enabled` | Usage analytics to Segment. `false` → `HOOP_SIDECAR_ANALYTICS=off`. Default `true` |
| `analytics.sidecarId` | Stable install identity → `HOOP_SIDECAR_ID`. Default: the release's full name. Hashed before it is sent |
| `analytics.hostId` | Machine identity → `HOOP_HOST_ID`. Default: the node name via the downward API. Hashed before it is sent |
| `analytics.installSource` | The hoop template that installed the sidecar → `HOOP_SIDECAR_INSTALL_SOURCE`. Default empty: no property. Values: `managed-agents-http`, `managed-agents-kubernetes`, `openai-agents-http`, `openai-agents-kubernetes`, `agentcore-http`, `agentcore-kubernetes`, `agentcore-postgres`; anything else is sent as `other` |
| `extraSecret` | Extra environment variables, as a Secret |
| `existingSecret` | A Secret in the namespace the chart references but does not manage. Loaded last: `HOOP_LICENSE` and `HOOP_SIDECAR_TOKEN` there override `license` and `controlPlane.token`, so neither has to sit in the release values |
| `service.enabled` | A Service for the admin port, 19000 only. Default `true` |
| `laneServices` | Map of Services publishing lane ports. One Service per entry; empty by default |
| `service.type` | Default `ClusterIP` |
| `probe.port` | Where the probes go. Default `19000`, the admin port; setting it skips the render check on `config.admin.listen` |
| `probe.initialDelaySeconds`, `probe.periodSeconds` | Probe timing |
| `probe.startupPath`, `probe.startupPeriodSeconds`, `probe.startupFailureThreshold` | The startup probe, always on. Default `/healthz`, every 5 s, 120 failures. The admin server binds only after the first control plane handshake, which the relay retries for up to 5 minutes while the plane is down; keep the budget above that, or the kubelet restarts a relay that is still retrying. ICA deployments set `/readyz` |
| `service.annotations` | Annotations on the Service |
| `extraVolumes` / `extraVolumeMounts` | For what the config references by path: CA files, credentials |
| `nameOverride`, `fullnameOverride` | Change the name chart-owned resources are built from |
| `replicas` | Default `1` |
| `deploymentStrategy` | Default `RollingUpdate` |
| `resources` | CPU/memory requests and limits |
| `nodeSelector`, `tolerations`, `affinity` | Pod assignment |
| `runtimeClassName` | Pod RuntimeClass. Empty by default. `nvidia` for the `-ica-gpu` image on nodes where the NVIDIA runtime is not the containerd default; see `deploy/ica-sidecar/examples/gpu/` |
| `podAnnotations`, `deploymentAnnotations` | Annotations |
| `podLabels` | Extra labels on the pod template, not the selector. A key the chart sets itself is refused |
| `serviceAccount.create`, `serviceAccount.name`, `serviceAccount.annotations` | Service account. `name` with `create: false` points at an existing one (GKE Workload Identity) |

The chart reads the config document only to check that admin is on 19000.
Everything the
relay does — protocols, guardrails, masking, audit, PII entities, AI analysis
— is decided in that document. Its schema is in `sidecar/README.md`, with
worked examples under `deploy/docker-compose/*/sidecar/config.yaml`.

Validate a config change before it reaches a pod:

```bash
hoop start sidecar --config my-config.yaml --validate
```

## The image

`hoophq/hoopsidecar` publishes these flavours of `Dockerfile.sidecar`:

| Tag | Base |
|---|---|
| `<version>`, and `latest` | Ubuntu 24.04 LTS + the `hoop` binary |
| `<version>-distroless` | distroless static + the `hoop` binary |
| `<version>-ica` | Ubuntu 24.04 LTS + `hoop-inspect` with the Citrix ICA engine, tesseract, ONNX Runtime and the NER model |
| `<version>-ica-gpu` | The ICA engine on TurboOCR and CUDA NER. Linux amd64 only, and published only for releases where the GPU runtime asset is configured (`deploy/ica-sidecar/GPU.md`). Needs a GPU node pool, `resources.limits.nvidia.com/gpu` and `/readyz` probes: `deploy/ica-sidecar/examples/gpu/` is a complete values file |

The Ubuntu flavour carries no suffix — it is the image, and `latest` points at
it. It keeps a shell, so the default is the flavour you can `kubectl exec` into.
distroless has no package manager and no shell, reports zero OS-package CVEs and
is about two thirds the size; it is the only flavour that is named.

The chart sets no `command`. It expects the image's own entrypoint to run the
relay and to read the config at `/etc/hoop-inspect/config.yaml` — the path the
chart mounts and passes in `HOOP_SIDECAR_CONFIG`.

The relay binary also ships inside the images you already pull, as
`hoop start sidecar` from 1.149.0: `hoophq/hoopdev`, `hoophq/hoop` and
`hoophq/hoopagent`. None of them *defaults* to the relay — hoopdev and
hoopagent start an agent — so running one here means putting the command back
in the Deployment:

```yaml
command: ["hoop", "start", "sidecar"]
```

`command:` and not a bare `args:`: those images carry no ENTRYPOINT, so `args:`
replaces CMD entirely and runs nothing. Their invocation contract is in
`Dockerfile.agent`.

## Rolling pods when the config changes

The Deployment carries checksums of everything this chart renders, so editing
`config` rolls the pods on `helm upgrade` by itself.

`existingConfigMap` is the case that needs your help. That object lives outside
the release: the chart cannot see its contents, so its checksum here never
changes and `helm upgrade` produces a byte-identical pod template.

A rule-only edit does not need one. The relay watches its config file (a
stat every ten seconds), and the kubelet updates a mounted ConfigMap in place
on its sync period, so an edit to guardrails, masking, pii, OPA, a
listener's analyzer block or the `license` key reaches the running pods
without a rollout; the log says `config file configuration applied`. The
chart mounts the directory, not a `subPath`, because a `subPath` file is
never updated.

Everything else — listeners, audit, admin, log_level, the top-level analyzer
section — is bound at startup. The relay logs `restart to apply it` and
keeps serving the document it booted with until the pod is replaced.
`configRevision` is the handle for that. Put anything that changes with the
content in it, and change it in the same commit that changes the ConfigMap:

```yaml
existingConfigMap: my-sidecar-config
configRevision: "sha256-9f2b1c"
```

Or generate it at install time:

```bash
helm upgrade ... \
  --set configRevision=$(kubectl get cm my-sidecar-config -o yaml | sha256sum | cut -c1-16)
```

With `config` you do not need it — the rendered checksum already does the job —
but it still applies, so it doubles as a way to force a rollout on demand. A
GitOps tool that annotates the pods for you (Reloader, Argo CD) makes it
unnecessary. Without any of these,
`kubectl rollout restart deploy/<release>-hoopsidecar` is the manual equivalent.

`existingSecret` has the same gap, with no in-place path: its variables are
read when the pod starts, and the chart cannot see the Secret change. After
rotating `HOOP_SIDECAR_TOKEN` or `HOOP_LICENSE` there, change `configRevision`
(or run the restart above) so the pods pick the new values up.

## Rotating the license without a restart

`license` is an environment variable, so changing it rolls the pods. To keep
them up, mount the license from a Secret.

Point `license` at the mounted path. The relay
stats the file every ten seconds and puts a replaced document in force; the
kubelet updates the mounted Secret on its sync period. Mount the directory,
not a `subPath`, which is never updated.

```yaml
license: /run/secrets/hoop-license/license.json
extraVolumes:
  - name: hoop-license
    secret:
      secretName: hoop-sidecar-license
extraVolumeMounts:
  - name: hoop-license
    mountPath: /run/secrets/hoop-license
    readOnly: true
```

```bash
kubectl create secret generic hoop-sidecar-license \
  --from-file=license.json=./license.json --dry-run=client -o yaml | kubectl apply -f -
```

Under a control plane that owns the license, set it in the control plane;
a mounted file is ignored.

## Environment variables

Ten come from the Secret `sidecar-config`, plus `SPIFFE_ENDPOINT_SOCKET`
when the socket is mounted. Four are set directly on the container because
they default to downward-API fields, which a Secret cannot express:

| Variable | From |
|---|---|
| `HOOP_SIDECAR_CONFIG` | Set to the mount path when `config` or `existingConfigMap` is used |
| `HOOP_LICENSE` | `license` |
| `HOOP_CONTROL_PLANE_URL` | `controlPlane.url` |
| `HOOP_SIDECAR_TOKEN` | `controlPlane.token` |
| `HOOP_SIDECAR_IDENTITY_TYPE` | `controlPlane.identity`: empty, `kubernetes`, `gcp` or `spiffe` |
| `HOOP_SIDECAR_IDENTITY_TOKEN_FILE` | `/var/run/hoop-sidecar/token` under `identity: kubernetes`; `spiffe.tokenFile` under `identity: spiffe`; else empty |
| `HOOP_SIDECAR_IDENTITY_AUDIENCE` | `controlPlane.identityAudience` under `identity: gcp` or `spiffe`, else empty. Empty means the control plane URL |
| `SPIFFE_ENDPOINT_SOCKET` | `unix:///run/spire/sockets/agent.sock`, only when the socket is mounted (`identity: spiffe` or `spiffe.enabled`) |
| `HOOP_SIDECAR_ANALYTICS` | `off` when `analytics.enabled: false`, else empty |
| `HOOP_SIDECAR_ID` | `analytics.sidecarId`, defaulting to the release's full name |
| `HOOP_SIDECAR_INSTALL_SOURCE` | `analytics.installSource`, else empty |
| `HOOP_HOST_ID` | `analytics.hostId`, defaulting to `fieldRef: spec.nodeName` on the container |
| `POD_UID`, `POD_NAME`, `POD_NAMESPACE` | Always set from `metadata.uid`, `metadata.name`, `metadata.namespace`. A lane with `identity: {type: kubernetes}` binds a client's projected token to this pod through `POD_UID` |

Add anything else through `extraSecret`, which becomes a second `envFrom`
Secret — an analyzer provider's API key, for instance.

## Usage analytics

A release build reports anonymous usage to Segment: that the process
started, the shape of its config, how much traffic it judged, why it
stopped. Counts only — no statement text, identity, rule name, prompt or
address. The full event list is under "Usage analytics" in
`sidecar/README.md`; `analytics.enabled: false` switches it off.

Two identities ride on every event, both hashed before they leave the pod.
A pod's hostname is its name and changes on every rollout, so left to
itself each deploy would look like a new sidecar on a new host — and
Segment bills per distinct id per month. The chart defaults both ids to
something that survives a rollout: `HOOP_SIDECAR_ID` to the release's full
name, so one release is one profile however often it rolls, and
`HOOP_HOST_ID` to the node name, so sidecars can be counted per node.
Under `controlPlane.token` the relay uses the token as its identity and
ignores `HOOP_SIDECAR_ID`.

## Credentials referenced by path

Mount secrets holding a credential with `defaultMode: 0400`. Kubernetes writes
secret files `0644` by default and the relay refuses to read a credential at
that mode, naming it:

```yaml
extraVolumes:
  - name: vertex-key
    secret:
      secretName: hoop-sidecar-llm
      defaultMode: 0400        # required
extraVolumeMounts:
  - name: vertex-key
    mountPath: /run/secrets/vertex
    readOnly: true
```

A grpc lane whose `descriptors` are `gs://` URLs reads them as a GCP
identity. On GKE, Workload Identity needs no secret: point
`serviceAccount` at the Google account holding `roles/storage.objectViewer`
on the bucket.

```yaml
serviceAccount:
  create: true
  annotations:
    iam.gke.io/gcp-service-account: hoop-sidecar@PROJECT.iam.gserviceaccount.com
```

Off GKE, hand the sidecar a service account key either inline, through the
gateway's own variable so one Secret serves both processes, or as a mounted
file under the standard ADC variable:

```yaml
extraSecret:
  GOOGLE_APPLICATION_CREDENTIALS_JSON: '{"type":"service_account", ...}'
```

```yaml
extraVolumes:
  - name: gcs-reader
    secret:
      secretName: hoop-sidecar-gcs
      defaultMode: 0400
extraVolumeMounts:
  - name: gcs-reader
    mountPath: /run/secrets/gcs
    readOnly: true
extraSecret:
  GOOGLE_APPLICATION_CREDENTIALS: /run/secrets/gcs/key.json
```

The inline variable outranks the file; set but malformed, it is an error
rather than a fallthrough to another identity.

## Differences from the agent chart

Two, both deliberate:

- **`deploymentStrategy` defaults to `RollingUpdate`**, not `Recreate`. This
  process sits in the data path between a client and its database; `Recreate`
  would close every connection on every config change with nothing listening
  in between. Replicas hold no shared state and no shared static key, so
  raising `replicas` is safe.
- **`extraVolumes` / `extraVolumeMounts` exist.** The config document
  references CA files and credentials by path, so the chart has to be able to
  put them there.

The `spiffe` block is not the agent chart's. SPIFFE there authenticates an
agent to the gateway; here it is the Workload API socket, read to prove the
pod to a control plane (`controlPlane.identity: spiffe`) or to present an
X509-SVID to a database (the `spiffe` credential source).

## Credential swap on a lane

A lane that terminates the client's login and authenticates upstream with a
credential of its own (`identity` and `credentials` on a listener; see
"Identity" and "Credentials" in `sidecar/README.md`) reads that credential
from files. The chart puts them there:

```yaml
credentials:
  secretMounts:
    - {name: appdb-ro, secretName: appdb-ro, mountPath: /run/secrets/appdb-ro}
    - {name: appdb-rw, secretName: appdb-rw, mountPath: /run/secrets/appdb-rw}
config:
  credentials:
    secret_files: {dir: /run/secrets}
  listeners:
    - name: appdb
      protocol: postgres
      listen: '0.0.0.0:15432'
      upstream: appdb.default.svc.cluster.local:5432
      downstream_tls: {cert_file: /etc/hoop-inspect/tls/tls.crt, key_file: /etc/hoop-inspect/tls/tls.key}
      identity: {type: jwt, issuer: https://login.acme.com}
      credentials:
        pool:
          - {name: ro, source: secret_files, user_file: /run/secrets/appdb-ro/user, password_file: /run/secrets/appdb-ro/password}
          - {name: rw, source: secret_files, user_file: /run/secrets/appdb-rw/user, password_file: /run/secrets/appdb-rw/password}
        select:
          rules:
            - {when: {identity.groups: dba}, credential: rw}
            - {credential: ro}
```

Every entry is mounted read-only at `defaultMode: 0400`; the relay refuses a
credential file anyone else can read. `extraVolumes` can do the same, but it
cannot forget the mode this way.

A `kerberos` pool entry reads a credential cache: `kerberos.ccache.hostPath`
for one a node-level sssd or kinit keeps fresh, `kerberos.ccache.secretName`
for a long-lived one, either at `kerberos.ccache.mountPath`
(`/run/krb5`). A keytab is a file: mount it with `credentials.secretMounts`
and name it in `config.credentials.kerberos.keytab`.

A `spiffe` pool entry needs the Workload API socket. `identity: spiffe`
mounts it; a sidecar that authenticates to the control plane another way sets
`spiffe.enabled: true`.

A lane with `identity: {type: kubernetes}` accepts a client's projected
service account token and binds it to this pod through `POD_UID`, which the
chart always sets.

What a GitOps reconciler sends the control plane for such a sidecar — lanes,
Slack channels — is in `RECONCILER.md` beside this file.

## Service account identity

With `controlPlane.identity`, no token is created before deploy. An admin adds
one sidecar service account entry per cluster in the control plane
(`POST /api/sidecar-service-accounts`), and every release whose service
account matches its pattern enrolls on its first handshake:

```yaml
serviceAccount:
  create: true
  name: hoop-sidecar        # the name the entry's pattern matches
controlPlane:
  url: https://hoop.example.com
  identity: kubernetes
```

The sidecar's name comes from the entry's template, for example
`gke-eu-{1}` with pattern `system:serviceaccount:ws-*:hoop-sidecar` makes
`gke-eu-acme` for namespace `ws-acme`. Restarts, rollouts and replicas reach
the same sidecar; it is never created twice. A sidecar deleted in the
control plane stays deleted until an admin clears its name.

When the control plane cannot verify the token (not a JWT, an issuer no
entry names, a bad signature, an expired token, or keys it could not fetch),
the pod logs a 401 that says only `the service account token failed
verification`. The reason is in the control plane log, with the issuer.

### SPIFFE

`identity: spiffe` proves the pod with a JWT-SVID from the SPIRE agent on the
node. The entry's pattern then matches the SPIFFE ID
(`spiffe://<trust-domain>/ns/<namespace>/sa/<service-account>` under the
SPIRE Kubernetes workload registrar) and its issuer is the trust domain:

```yaml
controlPlane:
  url: https://hoop.example.com
  identity: spiffe
  identityAudience: hoop-org-acme   # the audience the SVID is minted for
spiffe:
  socketHostPath: ''                # csi.spiffe.io; or the agent's directory
```

The relay reads the socket at `SPIFFE_ENDPOINT_SOCKET`, which the chart
sets. A SPIRE agent reaches the pod either through the CSI driver
(`csi.spiffe.io`, the default) or through a `hostPath` to the directory the
DaemonSet agent binds; the first needs no privilege on the pod.

With spiffe-helper beside the relay writing the JWT-SVID to a file, set
`spiffe.tokenFile` to that path and mount it with `extraVolumes`.

Moving a sidecar from `identity: kubernetes` to `spiffe` changes its issuer.
The binding below is per issuer: clear it with
`DELETE /api/sidecars/<name>/identity` and the next handshake rebinds.

### Several organizations on one control plane

The control plane maps one (issuer, audience) pair to one organization. Two
organizations whose sidecars run in one cluster, or both use
`identity: gcp`, share an issuer. With the default audience (the URL) the
second organization cannot add its entry. Give each organization its own
audience, and put the same value in its sidecar service account entry:

```yaml
controlPlane:
  url: https://hoop.example.com
  identity: kubernetes
  identityAudience: hoop-org-acme
```

One organization on a control plane leaves `identityAudience` empty.

### A sidecar keeps the first service account that reached it

The first service account that reaches a sidecar binds to it. Replicas,
restarts and rollouts present the same account, so they reach it too. A
different service account whose entry renders the same sidecar name gets a
401 until an admin clears the binding with
`DELETE /api/sidecars/<name>/identity`; the next service account to reach
the sidecar then binds to it.

A sidecar registered with `controlPlane.token` has no binding. To move it to
`controlPlane.identity`, set `adopt_existing_sidecars: true` on the sidecar
service account entry. Without it the control plane refuses the identity.
The first service account to reach the sidecar binds to it, and the token
keeps working.
