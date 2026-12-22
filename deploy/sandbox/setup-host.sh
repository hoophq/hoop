#!/usr/bin/env bash
# Turns a fresh Ubuntu 24.04 VM into a remote sandbox host. Run it as root
# from the deploy/sandbox folder copied to the VM. It takes no secret and is
# safe to run again. See README.md.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: sudo ./setup-host.sh --hoop-binary <path> [options]

  --hoop-binary <path>      hoop for this VM's architecture (linux-amd64 or linux-arm64)
  --iap-instance <name>     VM name developers tunnel to with Google IAP
  --iap-zone <zone>         zone of that VM
  --iap-project <project>   project of that VM
  --address <name-or-ip>    address developers use without IAP (repeatable)
  --sidecar-config <path>   Hoop Sidecar config for database resources (optional)
  --image <ref>             sandbox image tag to build (default hoophq/sandbox-claude:local)
  --service-user <name>     account that runs the services (default hoop)
EOF
}

HOOP_BINARY="" IMAGE="hoophq/sandbox-claude:local" SVC_USER="hoop"
INIT_ARGS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --hoop-binary) HOOP_BINARY="$2"; shift 2 ;;
    --image) IMAGE="$2"; shift 2 ;;
    --service-user) SVC_USER="$2"; shift 2 ;;
    --iap-instance|--iap-zone|--iap-project|--address) INIT_ARGS+=("$1" "$2"); shift 2 ;;
    --sidecar-config) INIT_ARGS+=("$1" "$(realpath "$2")"); shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

HERE="$(cd "$(dirname "$0")" && pwd)"
[ "$(id -u)" = 0 ] || { echo "run as root: sudo $0 ..." >&2; exit 1; }
[ -n "$HOOP_BINARY" ] && [ -x "$HOOP_BINARY" ] || { echo "--hoop-binary must name an executable hoop" >&2; exit 1; }
[ -f "$HERE/claude/Dockerfile" ] || { echo "run from the deploy/sandbox folder: $HERE/claude/Dockerfile is missing" >&2; exit 1; }

# shellcheck source=/dev/null
. /etc/os-release
[ "${ID:-}" = ubuntu ] && [ "${VERSION_ID:-}" = 24.04 ] || echo "warning: tested on Ubuntu 24.04 only, this is ${PRETTY_NAME:-unknown}" >&2
kernel="$(uname -r)"; major="${kernel%%.*}"; minor="${kernel#*.}"; minor="${minor%%.*}"
if [ "$major" -lt 6 ] || { [ "$major" -eq 6 ] && [ "$minor" -lt 2 ]; }; then
  echo "kernel $kernel is older than 6.2 (Landlock ABI 3)" >&2; exit 1
fi

echo "== packages"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq docker.io git ca-certificates >/dev/null
systemctl enable --now docker >/dev/null

echo "== service account $SVC_USER"
if ! id "$SVC_USER" >/dev/null 2>&1; then
  useradd --system --create-home --home-dir "/var/lib/$SVC_USER" --shell /bin/bash "$SVC_USER"
fi
usermod -aG docker "$SVC_USER"
loginctl enable-linger "$SVC_USER"
SVC_UID="$(id -u "$SVC_USER")"
# The user manager must see the docker group, so restart it after usermod.
systemctl restart "user@$SVC_UID.service"
for _ in $(seq 1 30); do [ -S "/run/user/$SVC_UID/bus" ] && break; sleep 1; done

echo "== hoop"
install -m 755 "$HOOP_BINARY" /usr/local/bin/hoop
/usr/local/bin/hoop version 2>/dev/null | head -1 || true

echo "== sandbox image $IMAGE"
docker build -q -t "$IMAGE" "$HERE/claude" >/dev/null

echo "== host services"
# Saved flags from an earlier run are kept; flags given here replace them.
sudo -iu "$SVC_USER" env XDG_RUNTIME_DIR="/run/user/$SVC_UID" /usr/local/bin/hoop sandbox host init --image "$IMAGE" ${INIT_ARGS[@]+"${INIT_ARGS[@]}"}

cat <<EOF

Done. Admin commands run as $SVC_USER:
  sudo -iu $SVC_USER hoop sandbox host status
  sudo -iu $SVC_USER hoop sandbox host enroll <developer> --request <line>
  sudo -iu $SVC_USER hoop sandbox host remove <developer>
EOF
