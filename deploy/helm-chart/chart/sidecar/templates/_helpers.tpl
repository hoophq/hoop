{{/*
Release-aware names. The sidecar chart is installed once per upstream it
fronts — the README says as many times as you have upstreams — so every
chart-owned resource carries the release name. Two installs in one namespace
must not fight over a Deployment called "hoopsidecar".

The base is the literal "hoopsidecar" rather than .Chart.Name, which is
"hoopsidecar-chart" and would read as a duplicate in every resource name. A
release named after the chart collapses to the bare name, so
`helm install hoopsidecar ...` still produces "hoopsidecar" and not
"hoopsidecar-hoopsidecar".
*/}}
{{- define "hoopsidecar.name" -}}
{{- default "hoopsidecar" .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "hoopsidecar.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := include "hoopsidecar.name" . -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Selector labels. The instance label is what isolates one release from another:
without it a second install's Deployment selects the first install's pods, and
its Service sends a client's Postgres session to the wrong upstream.

These go into the Deployment's selector, which is IMMUTABLE once applied. They
are settled now, before the chart's first release, and must not be edited after
one: a changed selector makes `helm upgrade` fail on an existing install.
*/}}
{{- define "hoopsidecar.selectorLabels" -}}
app.kubernetes.io/name: {{ include "hoopsidecar.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "hoopsidecar.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "hoopsidecar.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{/*
The ServiceAccount the pod runs as. `serviceAccount.name` names one this chart
does not create — the shape GKE Workload Identity wants, which is how an
analyzer reaches Vertex with no credential on disk.
*/}}
{{- define "hoopsidecar.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "hoopsidecar.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- .Values.serviceAccount.name | default "" -}}
{{- end -}}
{{- end -}}

{{/*
Names of the resources this chart owns. The ConfigMap is the exception the
caller may override: `existingConfigMap` names one somebody else made, so it is
used verbatim and never rewritten through fullname.
*/}}
{{- define "hoopsidecar.configMapName" -}}
{{- if .Values.existingConfigMap -}}
{{- .Values.existingConfigMap -}}
{{- else -}}
{{- printf "%s-config" (include "hoopsidecar.fullname" .) -}}
{{- end -}}
{{- end -}}

{{- define "hoopsidecar.envSecretName" -}}
{{- printf "%s-env" (include "hoopsidecar.fullname" .) -}}
{{- end -}}

{{- define "hoopsidecar.extraEnvSecretName" -}}
{{- printf "%s-extra-env" (include "hoopsidecar.fullname" .) -}}
{{- end -}}

{{/*
Where the rendered config document is mounted. One place, because the mount,
the volume and HOOP_SIDECAR_CONFIG all have to agree.
*/}}
{{- define "hoopsidecar.configDir" -}}/etc/hoop-inspect{{- end -}}
{{- define "hoopsidecar.configFile" -}}config.yaml{{- end -}}
{{- define "hoopsidecar.configPath" -}}
{{ include "hoopsidecar.configDir" . }}/{{ include "hoopsidecar.configFile" . }}
{{- end -}}

{{/*
Where the probes go: `probe.port` when set, else the admin port, 19000.
admin.listen serves only /healthz, /readyz and the token-gated ICA drain, so
probing it exposes nothing; the read routes live on admin.api_listen.
*/}}
{{- define "hoopsidecar.probePort" -}}
{{- $p := .Values.probe.port -}}
{{- if not $p -}}19000
{{- else if kindIs "string" $p -}}{{ $p }}
{{- else -}}{{ int64 $p }}
{{- end -}}
{{- end -}}

{{/*
Whether a config file is mounted at all. False in control-plane mode, where
the handshake supplies the running config and there is no file to point at.
*/}}
{{- define "hoopsidecar.hasConfigFile" -}}
{{- if or .Values.config .Values.existingConfigMap -}}true{{- end -}}
{{- end -}}

{{/*
Where the projected service account token lands under
controlPlane.identity: kubernetes. Its own directory, never the default
service account mount: that token's audience is the API server, and the
control plane must refuse it.
*/}}
{{- define "hoopsidecar.identityTokenDir" -}}/var/run/hoop-sidecar{{- end -}}
{{- define "hoopsidecar.identityTokenPath" -}}{{ include "hoopsidecar.identityTokenDir" . }}/token{{- end -}}

{{/*
The SPIFFE Workload API socket. /run/spire/sockets/agent.sock is where the
SPIRE agent binds by default and what its CSI driver projects, so the chart
names it once for the mount, the env and the README.
*/}}
{{- define "hoopsidecar.spiffeSocketDir" -}}/run/spire/sockets{{- end -}}
{{- define "hoopsidecar.spiffeSocket" -}}unix://{{ include "hoopsidecar.spiffeSocketDir" . }}/agent.sock{{- end -}}

{{/*
Whether the socket is mounted, for the spiffe credential source.
*/}}
{{- define "hoopsidecar.mountsSpiffe" -}}
{{- if eq (toString .Values.spiffe.enabled) "true" -}}true{{- end -}}
{{- end -}}

{{/*
Whether the Kerberos credential cache is mounted.
*/}}
{{- define "hoopsidecar.mountsKrb5" -}}
{{- with .Values.kerberos.ccache -}}
{{- if or .hostPath .secretName -}}true{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Whether a Secret holding a credential is mounted. A hostPath cache does not
count: fsGroup does not change a hostPath.
*/}}
{{- define "hoopsidecar.mountsCredentialSecret" -}}
{{- $ccache := .Values.kerberos.ccache | default dict -}}
{{- if or .Values.credentials.secretMounts $ccache.secretName -}}true{{- end -}}
{{- end -}}

{{/*
The pod securityContext. The image runs as uid 10001 and the kubelet writes
Secret files as root: fsGroup 10001 lets it read a credential mount, as 0440.
*/}}
{{- define "hoopsidecar.podSecurityContext" -}}
{{- $ctx := deepCopy (.Values.podSecurityContext | default dict) -}}
{{- if and (include "hoopsidecar.mountsCredentialSecret" .) (not (hasKey $ctx "fsGroup")) -}}
{{- $_ := set $ctx "fsGroup" 10001 -}}
{{- end -}}
{{- with $ctx -}}
{{- toYaml . -}}
{{- end -}}
{{- end -}}

{{/*
Whether the pod has any volume at all, so an install that needs none keeps
the pod template it had.
*/}}
{{- define "hoopsidecar.hasVolumes" -}}
{{- if or (include "hoopsidecar.hasConfigFile" .) .Values.extraVolumes .Values.extraVolumeMounts (eq .Values.controlPlane.identity "kubernetes") (include "hoopsidecar.mountsSpiffe" .) (include "hoopsidecar.mountsKrb5" .) .Values.credentials.secretMounts -}}true{{- end -}}
{{- end -}}

{{/*
The audience env is read by gcp, which mints its own token. A projected
token's audience is set on the volume instead.
*/}}
{{- define "hoopsidecar.audienceEnv" -}}
{{- if eq .Values.controlPlane.identity "gcp" -}}{{ .Values.controlPlane.identityAudience }}{{- end -}}
{{- end -}}

{{/*
The token file env: the projected token under kubernetes.
*/}}
{{- define "hoopsidecar.tokenFileEnv" -}}
{{- if eq .Values.controlPlane.identity "kubernetes" -}}
{{- include "hoopsidecar.identityTokenPath" . -}}
{{- end -}}
{{- end -}}

{{/*
The identity token's audience. A control plane serving several
organizations maps each (issuer, audience) pair to one organization, so each
one sets its own; a single organization leaves it empty and gets the URL.
*/}}
{{- define "hoopsidecar.identityAudience" -}}
{{- .Values.controlPlane.identityAudience | default .Values.controlPlane.url -}}
{{- end -}}

{{/*
The projected token's lifetime as an integer, or "" when the value is not
one. A values file parses every number as float64, so a whole float counts;
it is printed through int64 so a large value never renders as 1e+06.
*/}}
{{- define "hoopsidecar.identityTokenExpiration" -}}
{{- $exp := .Values.controlPlane.tokenExpirationSeconds | default 3600 -}}
{{- if kindIs "string" $exp -}}
{{- if regexMatch "^[1-9][0-9]*$" $exp -}}{{ $exp }}{{- end -}}
{{- else if or (kindIs "int" $exp) (kindIs "int64" $exp) -}}
{{- $exp -}}
{{- else if kindIs "float64" $exp -}}
{{- if eq $exp (float64 (int64 $exp)) -}}{{ int64 $exp }}{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Refuse to render a Deployment that cannot start, with the message the relay
itself would print on the restart nobody is watching.
*/}}
{{- define "hoopsidecar.validate" -}}
{{- /*
The image reference lives only in values.yaml (AWS Marketplace rewrites it
there). A release made when the templates held the defaults has no image
values, and `helm upgrade --reuse-values` keeps exactly those: without this
guard it would render ":" as the image.
*/ -}}
{{- if not (and .Values.image .Values.image.repository .Values.image.tag) -}}
{{- fail "image.repository and image.tag must both be set. An upgrade with --reuse-values from a release whose chart kept the image defaults in its templates carries no image values: upgrade with --reset-then-reuse-values, or set image.repository and image.tag" -}}
{{- end -}}
{{- if and .Values.config .Values.existingConfigMap -}}
{{- fail "set either config or existingConfigMap, not both: the chart would render a ConfigMap it then does not mount" -}}
{{- end -}}
{{- if not (or (include "hoopsidecar.hasConfigFile" .) .Values.controlPlane.url) -}}
{{- fail "no config file was given and no control plane is configured: set config, existingConfigMap or controlPlane.url" -}}
{{- end -}}
{{/*
podLabels are added after the chart's own labels. One that repeats a chart
label key would emit a duplicate key in the pod template, and one that
changed a selector label would detach the pods from their Deployment.
*/}}
{{- range $key, $_ := .Values.podLabels -}}
{{- if has $key (list "app.kubernetes.io/name" "app.kubernetes.io/instance" "app.kubernetes.io/version" "app.kubernetes.io/managed-by" "helm.sh/chart") -}}
{{- fail (printf "podLabels.%s is set by the chart itself: pick another key" $key) -}}
{{- end -}}
{{- end -}}
{{- $cp := .Values.controlPlane -}}
{{- if and $cp.identity (not (has $cp.identity (list "kubernetes" "gcp"))) -}}
{{- fail (printf "controlPlane.identity is %q: use kubernetes or gcp, or leave it empty" $cp.identity) -}}
{{- end -}}
{{- if and $cp.token $cp.identity -}}
{{- fail "set controlPlane.token or controlPlane.identity, not both: the relay refuses two credentials" -}}
{{- end -}}
{{- /* existingSecret may carry HOOP_SIDECAR_TOKEN; the chart cannot read it. */ -}}
{{- if and $cp.url (not (or $cp.token $cp.identity .Values.existingSecret)) -}}
{{- fail "controlPlane.url is set but no credential is: set controlPlane.token, controlPlane.identity, or existingSecret with HOOP_SIDECAR_TOKEN" -}}
{{- end -}}
{{- if and (or $cp.token $cp.identity) (not $cp.url) -}}
{{- fail "a control plane credential is set but no control plane is configured: set controlPlane.url or drop the credential" -}}
{{- end -}}
{{- if and $cp.identityAudience (not $cp.identity) -}}
{{- fail "controlPlane.identityAudience is set but controlPlane.identity is not: only a service account identity token has an audience" -}}
{{- end -}}
{{- if eq $cp.identity "kubernetes" -}}
{{- $exp := include "hoopsidecar.identityTokenExpiration" . -}}
{{- if not $exp -}}
{{- fail (printf "controlPlane.tokenExpirationSeconds is %v: it must be an integer number of seconds, 600 or more (the Kubernetes minimum)" $cp.tokenExpirationSeconds) -}}
{{- end -}}
{{- if lt (atoi $exp) 600 -}}
{{- fail (printf "controlPlane.tokenExpirationSeconds is %s: Kubernetes refuses a projected token that expires in less than 600 seconds; set 600 or more" $exp) -}}
{{- end -}}
{{- end -}}
{{- if and .Values.spiffe.socketHostPath (not (include "hoopsidecar.mountsSpiffe" .)) -}}
{{- fail "spiffe.socketHostPath is set but nothing mounts the socket: set spiffe.enabled: true" -}}
{{- end -}}
{{- if and .Values.spiffe.socketHostPath (not (hasPrefix "/" .Values.spiffe.socketHostPath)) -}}
{{- fail (printf "spiffe.socketHostPath is %q: a hostPath is absolute" .Values.spiffe.socketHostPath) -}}
{{- end -}}
{{/*
Every credential mount needs all three names, and a volume name used twice,
by another mount, by a chart-owned volume or by an extraVolumes entry, is an
apply-time error the chart can refuse now.
*/}}
{{- $seen := dict -}}
{{- range $i, $v := .Values.extraVolumes -}}
{{- with $v.name -}}{{- $_ := set $seen . (printf "extraVolumes[%d]" $i) -}}{{- end -}}
{{- end -}}
{{- range $i, $m := .Values.credentials.secretMounts -}}
{{- if not (and $m.name $m.secretName $m.mountPath) -}}
{{- fail (printf "credentials.secretMounts[%d]: name, secretName and mountPath are all required" $i) -}}
{{- end -}}
{{- if not (hasPrefix "/" $m.mountPath) -}}
{{- fail (printf "credentials.secretMounts[%d].mountPath is %q: a mount path is absolute" $i $m.mountPath) -}}
{{- end -}}
{{- if has $m.name (list "sidecar-config-volume" "sidecar-identity" "sidecar-spiffe" "sidecar-krb5-ccache") -}}
{{- fail (printf "credentials.secretMounts[%d].name %q is a volume the chart mounts itself: pick another name" $i $m.name) -}}
{{- end -}}
{{- if hasKey $seen $m.name -}}
{{- fail (printf "credentials.secretMounts[%d].name %q is also the name of %s: a pod refuses two volumes with one name" $i $m.name (get $seen $m.name)) -}}
{{- end -}}
{{- $_ := set $seen $m.name (printf "credentials.secretMounts[%d]" $i) -}}
{{- end -}}
{{- with .Values.kerberos.ccache -}}
{{- if and .hostPath .secretName -}}
{{- fail "set kerberos.ccache.hostPath or kerberos.ccache.secretName, not both: one cache is mounted" -}}
{{- end -}}
{{- if and (or .hostPath .secretName) (not (hasPrefix "/" (.mountPath | default ""))) -}}
{{- fail (printf "kerberos.ccache.mountPath is %q: a mount path is absolute" .mountPath) -}}
{{- end -}}
{{- if and .hostPath (not (hasPrefix "/" .hostPath)) -}}
{{- fail (printf "kerberos.ccache.hostPath is %q: a hostPath is absolute" .hostPath) -}}
{{- end -}}
{{- end -}}
{{/*
The probes poll the admin port, so a config that omits or moves admin is a
pod that never goes ready. Caught here, at render. Only checkable when the
chart can see the config: under controlPlane.url or existingConfigMap this is
the operator's to get right. probe.port moves the probes and skips the check.
*/}}
{{- if and .Values.config (not .Values.probe.port) -}}
{{- $listen := "" -}}
{{- if .Values.config.admin -}}
{{- $listen = .Values.config.admin.listen | default "" -}}
{{- end -}}
{{- if not $listen -}}
{{- fail "config.admin.listen is not set: the chart probes /healthz on 19000, and the admin server is disabled when its listen address is empty. Set it to '0.0.0.0:19000'" -}}
{{- end -}}
{{- if not (hasSuffix ":19000" $listen) -}}
{{- fail (printf "config.admin.listen is %q but this chart probes /healthz on 19000. Use '0.0.0.0:19000'" $listen) -}}
{{- end -}}
{{- end -}}
{{- end -}}
