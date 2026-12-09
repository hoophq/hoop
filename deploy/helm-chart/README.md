# Hoop Helm Chart

- Website: https://hoop.dev
- Documentation: https://hoop.dev/docs

[Helm](https://helm.sh) must be installed to use this chart.
Please refer to Helm's [documentation](https://helm.sh/docs/) to get started.

Start with the sidecar chart. Add the control plane chart to manage a fleet. Install the gateway and agent charts only for what the sidecar does not cover: human access with per-user RBAC, session recording, runbooks, RDP or AWS SSM. See "Use the gateway when the sidecar does not cover it" in the [repository README](../../README.md).

## Installing the sidecar

`hoopsidecar-chart` deploys the inspection relay: it decodes the wire protocol
between a client and a database or API, evaluates each statement against
policy, records an audit trail, and masks sensitive values on the way back. It
is independent of the gateway and agent charts: install it on its own, as many
times as you have upstreams to front.

Everything the relay does is decided by the config document under `config:`.
There is no startable default, so the chart refuses to render a Deployment that
could not start: a config naming no listeners, an admin server on a port other
than 19000, a control plane with no token. See
[chart/sidecar/README.md](./chart/sidecar/README.md) for the full reference.

```sh
cat - > ./sidecar-values.yaml <<EOF
config:
  # Required, and on 19000: the chart probes /healthz there.
  admin:
    listen: '0.0.0.0:19000'
  audit:
    file: '-'          # stdout, for the container log pipeline
  mask:
    rules:
      - {name: emails, entities: [EMAIL_ADDRESS], strategy: redact}
  guardrails:
    rules:
      - {name: no-destructive-sql, type: operation, operations: [drop, delete, truncate], message: destructive statements are not permitted}
  listeners:
    - name: appdb
      protocol: postgres
      listen: '0.0.0.0:15432'
      upstream: appdb.default.svc.cluster.local:5432
EOF
```

```sh
VERSION=$(curl -s https://releases.hoop.dev/release/latest.txt)
helm upgrade --install hoopsidecar \
  https://releases.hoop.dev/release/$VERSION/hoopsidecar-chart-$VERSION.tgz \
  -f sidecar-values.yaml
```

Validate a config change before it reaches a pod. This takes the config
document itself: everything nested under `config:` above, with that key
stripped: not the values file:

```sh
hoop start sidecar --config sidecar-config.yaml --validate
```

Only the admin port is declared on the pod. Publish lane ports with
`laneServices`, one Kubernetes Service per entry, or put a proxy such as Envoy
in front. See [chart/sidecar/README.md](./chart/sidecar/README.md).

Every resource is named after its release, so installing the chart once per
upstream in the same namespace is safe.

## Installing the control plane

`hoopcontrolplane-chart` deploys the control plane: the gateway, started with
`hoop start control-plane`. It is the same process as `hoop start gateway`;
sidecars reach it over HTTP, so the Service publishes 8009 only. The chart
renders a fixed set of environment keys and ignores the rest; that set is the
frozen contract of existing installs. See
[chart/controlplane/README.md](./chart/controlplane/README.md) for the full
reference and the list of keys it does not render.

It needs an external PostgreSQL: `pglite://` is refused, being single-node and
one connection at a time.

```sh
cat - > ./controlplane-values.yaml <<EOF
config:
  POSTGRES_DB_URI: 'postgres://<user>:<pwd>@<db-host>:5432/<dbname>'
  API_URL: 'https://cp.yourdomain.tld'
  IDP_ISSUER: 'https://idp-issuer-url'
  IDP_CLIENT_ID: 'client-id'
  IDP_CLIENT_SECRET: 'client-secret'

# Expose it through the Gateway API. Requires the CRDs; without them, set
# service.type: LoadBalancer instead.
gatewayApi:
  enabled: true
  gateway:
    gatewayClassName: istio
    listeners:
    - name: http
      hostname: cp.yourdomain.tld
      port: 80
      protocol: HTTP
      allowedRoutes:
        namespaces: {from: Same}
  httpRoute:
    hostnames: [cp.yourdomain.tld]
EOF
```

```sh
VERSION=$(curl -s https://releases.hoop.dev/release/latest.txt)
helm upgrade --install hoopcontrolplane \
  https://releases.hoop.dev/release/$VERSION/hoopcontrolplane-chart-$VERSION.tgz \
  -f controlplane-values.yaml
```

`replicas` defaults to 1 and the chart warns above that. Each replica opens its
own Slack socket-mode connection and nothing elects an owner between them, so
with Slack configured for an organization, reviews are posted once per replica
and an approval click may be handled by a replica that is not holding the
waiting session. Raise it only when no organization here uses Slack.

Register a sidecar in the UI, copy the token it shows once, and install
`hoopsidecar-chart` with `controlPlane.url` and `controlPlane.token`.

## Gateway and agent (fallback)

### Installing the gateway

Installing latest version of hoop. For different version check out the [releases page](https://github.com/hoophq/hoop/releases)

> Please refer to [gateway configuration reference](https://hoop.dev/docs/configuring/gateway)
> and [Kubernetes configuration](https://hoop.dev/docs/self-hosting/kubernetes) for more information.

The example below are the minimal requirements to deploy the gateway:

```sh
cat - > ./values.yaml <<EOF
# gateway base configuration
config:
  POSTGRES_DB_URI: 'postgres://<user>:<pwd>@<db-host>:<port>/<dbname>'
  API_URL: 'https://hoopdev.yourdomain.tld'
  IDP_CLIENT_ID: 'client-id'
  IDP_CLIENT_SECRET: 'client-secret'
  IDP_ISSUER: 'https://idp-issuer-url'
EOF
```

```sh
VERSION=$(curl -s https://releases.hoop.dev/release/latest.txt)
helm upgrade --install hoop \
  https://releases.hoop.dev/release/$VERSION/hoop-chart-$VERSION.tgz \
  -f values.yaml
```

#### Credentials from an existing Secret

To keep credentials out of the values file (GitOps, sealed-secrets,
external-secrets), create a Secret in the release namespace and name it in
`existingSecret`. The chart does not create or manage it.

```sh
kubectl create secret generic hoop-gateway-credentials \
  --from-literal=POSTGRES_DB_URI='postgres://<user>:<pwd>@<db-host>:<port>/<dbname>' \
  --from-literal=IDP_CLIENT_SECRET='client-secret'
```

```yaml
existingSecret: hoop-gateway-credentials
config:
  API_URL: 'https://hoopdev.yourdomain.tld'
  IDP_CLIENT_ID: 'client-id'
  IDP_ISSUER: 'https://idp-issuer-url'
```

The gateway and the default agent load every key of the Secret after the
chart's own `hoop-config` Secret, so a key in the Secret wins. With
`existingSecret` set, the chart no longer requires `POSTGRES_DB_URI`, `API_URL`
or `IDP_CLIENT_SECRET` in `config`, and it does not check that they are in the
Secret. Run `kubectl rollout restart deployment/hoopgateway` after you change
the Secret. With `idpFederatedToken.enabled`, leave `IDP_CLIENT_SECRET`, and
an `IDP_URI` that holds a secret, out of the Secret. `postgres.enabled` deploys a test database with a fixed password in
the manifest: use an external database instead.

#### Entra ID without a client secret

The gateway can authenticate its OIDC client with a Kubernetes service account
token in place of `IDP_CLIENT_SECRET` (workload identity federation). There is
no client secret to expire or rotate: Kubernetes renews the token, and the
gateway reads it again on each token request.

1. Get the cluster OIDC issuer. On AKS, enable it with
   `az aks update -g <rg> -n <cluster> --enable-oidc-issuer`, then read it with
   `az aks show -g <rg> -n <cluster> --query oidcIssuerProfile.issuerUrl -o tsv`.
2. Add a federated credential to the app registration:

   ```sh
   az ad app federated-credential create --id <client-id> --parameters '{
     "name": "hoopgateway",
     "issuer": "<cluster-oidc-issuer>",
     "subject": "system:serviceaccount:<namespace>:hoopgateway",
     "audiences": ["api://AzureADTokenExchange"]
   }'
   ```

3. Install with these values and no `IDP_CLIENT_SECRET`:

   ```yaml
   config:
     IDP_ISSUER: 'https://login.microsoftonline.com/<tenant-id>/v2.0'
     IDP_CLIENT_ID: '<client-id>'
   idpFederatedToken:
     enabled: true
   serviceAccount:
     create: true
   ```

The chart mounts a projected service account token and sets
`IDP_CLIENT_ASSERTION_FILE` to it. The kubelet rotates the token and the gateway
reads it again on each token request. Outside this chart, set
`IDP_CLIENT_ASSERTION_FILE` to the path of a token file yourself.

To move a release upgraded with `--reuse-values`, clear the old secret and create
the service account in the same upgrade, so the token subject matches the
federated credential:

```sh
helm upgrade <release> <chart> --reuse-values \
  --set idpFederatedToken.enabled=true \
  --set config.IDP_CLIENT_SECRET= \
  --set serviceAccount.create=true
```

An OIDC configuration saved at Settings → Authentication overrides these values.
To use the token there, select "Federated token" and keep the path
`/var/run/secrets/hoop/idp/token`. The gateway accepts only the path in
`IDP_CLIENT_ASSERTION_FILE`, which `idpFederatedToken.enabled` sets.

### Installing the agent

Please refer to [agent configuration reference](https://hoop.dev/docs/setup/kubernetes) for more information.

```sh
VERSION=$(curl -s https://releases.hoop.dev/release/latest.txt)
helm upgrade --install hoopagent https://releases.hoop.dev/release/$VERSION/hoopagent-chart-$VERSION.tgz \
    --set 'config.HOOP_KEY='
```

### Installing the clean (AGPL/SSPL-free) gateway line

`hoop-ng-chart` and `hoopagent-ng-chart` are drop-in equivalents of
`hoop-chart` and `hoopagent-chart` that default their images to the clean-only
`hoophq/hoop-ng` and `hoophq/hoopdev-ng` repositories. Those repositories have
no dirty history, so a deployment can never accidentally pull an image that
contains AGPL/SSPL packages. They accept the same values as the base charts
(nested under the `hoop-chart:` / `hoopagent-chart:` key).

> `hoop-ng-chart` / `hoopagent-ng-chart` are the packaged artifact names only;
> the installed Helm release name (`hoop` / `hoopagent` below) is unchanged, so
> switching an existing install to the clean line is an in-place upgrade.

```sh
VERSION=$(curl -s https://releases.hoop.dev/release/latest.txt)
# gateway
helm upgrade --install hoop \
  https://releases.hoop.dev/release/$VERSION/hoop-ng-chart-$VERSION.tgz \
  -f values.yaml
# agent
helm upgrade --install hoopagent \
  https://releases.hoop.dev/release/$VERSION/hoopagent-ng-chart-$VERSION.tgz \
  --set 'hoopagent-chart.config.HOOP_KEY='
```

## Development

To add new configuration(s)

1. Go to `./chart/gateway|agent/templates/secrets-config.yaml`
2. Add any relevant environment variables
3. Edit `./chart/gateway|agent/values.yaml` and add defaults or any necessary comment

Test it by running

```sh
helm template ./chart/<component>/ -f yourvalues.yaml
```

Use helm lint to see if everything is ok

```sh
helm lint ./chart/<component>/ -f yourvalues.yaml
```
