#!/usr/bin/env bash
#
# The base stack plus a control plane and one sidecar it manages. Both push
# OTLP to the collector, the collector pushes to Prometheus, Prometheus
# evaluates telemetry/alerts.yml and Alertmanager holds what fires.
#
#   ./control-plane/run.sh            build hoop, bring everything up, seed the plane
#   ./control-plane/run.sh stop-cp    stop the control plane: the fleet alert fires
#   ./control-plane/run.sh start-cp   start it again
#   ./control-plane/run.sh revoke     delete the managed sidecar: its token stops working
#   ./control-plane/run.sh alerts     the alerts Alertmanager holds
#   ./control-plane/run.sh down       tear down, including volumes, the binary, the token and the password
#
# CONTROL_PLANE_PORT (default 18009) is the control plane's port on the host.
# COMPOSE_FILE and COMPOSE_PROJECT_NAME work as in compose; a COMPOSE_FILE of
# your own must list docker-compose.yml and this overlay first.
#
# Needs Go (the hoop binary builds on the host, because libhoop and
# libhoop-ica are private modules), docker, curl and python3.

set -euo pipefail
cd "$(dirname "$0")/.."
stack=$(pwd)
root=$(cd ../../.. && pwd)

export COMPOSE_FILE=${COMPOSE_FILE:-docker-compose.yml:control-plane/docker-compose.control-plane.yml}
export CONTROL_PLANE_PORT=${CONTROL_PLANE_PORT:-18009}
api=http://127.0.0.1:$CONTROL_PLANE_PORT
state=control-plane/.state
sidecar=envoy-stack-managed

c_ok()   { printf '\033[32m  ok\033[0m  %s\n' "$*"; }
c_step() { printf '\n\033[1;36m==>\033[0m \033[1m%s\033[0m\n' "$*"; }
die()    { printf '\033[31mfail\033[0m %s\n' "$*" >&2; exit 1; }
compose() { docker compose --profile managed "$@"; }

build() {
    c_step "hoop binary for linux, from $root"
    local arch goprivate
    arch=$(docker version --format '{{.Server.Arch}}')
    # `go env` reads the environment and `go env -w`; default only when both are empty.
    goprivate=$(go env GOPRIVATE)
    mkdir -p control-plane/bin
    (cd "$root/client" &&
        GOPRIVATE="${goprivate:-github.com/hoophq/libhoop,github.com/hoophq/libhoop-ica}" \
            CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build \
            -ldflags "-X github.com/hoophq/hoop/common/version.version=0.0.0-envoy-stack-$(git -C "$root" rev-parse --short HEAD)" \
            -o "$stack/control-plane/bin/hoop" .)
    c_ok "control-plane/bin/hoop ($arch)"
}

# admin_password prints the admin password of this stack. The first run
# makes a random one in $state/admin-password (mode 0600, git-ignored); a
# fixed one would let any web page you visit log in to this plane.
admin_password() {
    if [[ ! -s $state/admin-password ]]; then
        mkdir -p "$state"
        (umask 077 && python3 -c 'import secrets; print(secrets.token_urlsafe(24))' >"$state/admin-password")
    fi
    cat "$state/admin-password"
}

# admin_token prints a session token: it registers the admin on a fresh
# plane, and logs in on one that has it.
admin_token() {
    local password path t
    password=$(admin_password)
    for path in register login; do
        # The body goes on stdin: an argument shows the password in ps.
        t=$(printf '{"email":"admin@example.com","password":"%s","name":"Admin"}' "$password" |
            curl -s -D - -o /dev/null -H 'content-type: application/json' --data-binary @- \
                "$api/api/localauth/$path" | sed -nE 's/^[Tt]oken: (.*)\r?$/\1/p' | tr -d '\r')
        [[ -n "$t" ]] && { printf '%s' "$t"; return; }
    done
    die "no admin token from $api/api/localauth with the password in $state/admin-password"
}

seed() {
    c_step "Seeding the control plane: admin, session events, sidecar $sidecar"
    local auth
    auth="authorization: Bearer $(admin_token)"
    if [[ -s $state/sidecar.env ]] && curl -sf -o /dev/null -H "$auth" "$api/api/sidecars/$sidecar"; then
        c_ok "reusing sidecar $sidecar and its token"
        return
    fi
    curl -sf -o /dev/null -X PUT -H "$auth" -H 'content-type: application/json' -d '{"enabled":true}' \
        "$api/api/feature-flags/experimental.sidecar_session_events"
    c_ok "experimental.sidecar_session_events on: the sidecar sends session event batches"
    # A plane that lost its database keeps no sidecar; one that kept it has
    # a sidecar whose token is lost with the state directory.
    curl -s -o /dev/null -X DELETE -H "$auth" "$api/api/sidecars/$sidecar"
    mkdir -p "$state"
    python3 -c 'import json,sys; print(json.dumps({"name": sys.argv[2], "configuration": json.load(open(sys.argv[1]))}))' \
        control-plane/sidecar-config.json "$sidecar" |
        curl -sf -X POST -H "$auth" -H 'content-type: application/json' -d @- "$api/api/sidecars" |
        python3 -c 'import json,sys; print("HOOP_SIDECAR_TOKEN=" + json.load(sys.stdin)["token"])' \
            >"$state/sidecar.env.new"
    chmod 600 "$state/sidecar.env.new"
    mv "$state/sidecar.env.new" "$state/sidecar.env"
    c_ok "created $sidecar; its token is in $state/sidecar.env"
}

case "${1:-up}" in
up)
    need() { command -v "$1" >/dev/null || die "missing required tool: $1"; }
    need go; need docker; need curl; need python3
    build
    # The base bring-up with this overlay in COMPOSE_FILE: certs, the
    # hoop-inspect image, then every service but the profile `managed`.
    ./run.sh
    seed
    c_step "Starting the managed sidecar and its traffic"
    compose up -d --wait managed-sidecar traffic
    c_ok "control plane $api (admin@example.com, password in $state/admin-password)"
    c_ok "alertmanager :9093, prometheus :9090 (Status > Target health is empty), grafana :3000"
    cat <<'EOF'

ready: the control plane and the sidecar it manages push OTLP; nothing is scraped.

  ./control-plane/run.sh stop-cp    HoopSidecarsCannotReachControlPlane fires in about 2 min
  ./control-plane/run.sh start-cp   it resolves 2 min after the last failed heartbeat
  ./control-plane/run.sh revoke     HoopControlPlaneHandshakesFailing fires on the next heartbeat
  ./control-plane/run.sh alerts     what Alertmanager holds
EOF
    ;;
stop-cp)
    compose stop control-plane
    c_ok "control plane stopped at $(date +%H:%M:%S); the managed lane keeps serving"
    ;;
start-cp)
    compose up -d --wait control-plane
    c_ok "control plane started at $(date +%H:%M:%S)"
    ;;
revoke)
    curl -sf -o /dev/null -X DELETE -H "authorization: Bearer $(admin_token)" "$api/api/sidecars/$sidecar"
    rm -f "$state/sidecar.env"
    c_ok "deleted $sidecar at $(date +%H:%M:%S): the control plane rejects its next heartbeat"
    ;;
alerts)
    compose exec -T alertmanager amtool alert query --alertmanager.url=http://127.0.0.1:9093
    ;;
down)
    COMPOSE_PROFILES=managed ./run.sh down
    rm -rf control-plane/bin "$state"
    ;;
*)
    sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'
    exit 2
    ;;
esac
