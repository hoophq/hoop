#!/usr/bin/env bash
#
# Verifies Kerberos S4U against a real KDC: a Samba domain controller in a
# container. The service account gets a ticket for each person from one
# keytab, and the target's keytab opens it.
#
#   ./kerberos-s4u-check.sh
#
# Needs Docker and Go. The container is removed on exit.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NAME="hoop-s4u-check-$$"
DIR="$(mktemp -d)"

cleanup() {
    docker rm -f "$NAME" >/dev/null 2>&1 || true
    rm -rf "$DIR"
}
trap cleanup EXIT

step() { printf '\n\033[1;36m==>\033[0m \033[1m%s\033[0m\n' "$*"; }

step "Start a Samba domain controller for EXAMPLE.TEST"

# SYS_ADMIN: the provision writes security.* attributes on sysvol.
docker run -d --name "$NAME" --hostname dc --cap-add SYS_ADMIN \
    -p 127.0.0.1::88/tcp debian:trixie sleep infinity >/dev/null

docker exec -i "$NAME" bash -s <<'PROVISION'
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive

quiet() { "$@" >/tmp/out 2>&1 || { cat /tmp/out >&2; exit 1; }; }

quiet apt-get update
quiet apt-get install -y --no-install-recommends \
    samba-ad-dc samba-ad-provision samba-dsdb-modules winbind krb5-user ldb-tools

rm -f /etc/samba/smb.conf
quiet samba-tool domain provision --realm=EXAMPLE.TEST --domain=EXAMPLE \
    --server-role=dc --dns-backend=NONE --adminpass='Passw0rd.admin'

for user in alice bob carol svc-hoop svc-pg; do
    quiet samba-tool user create "$user" "Passw0rd.$user"
done

# carol logs in with a UPN whose suffix is not the realm.
cat >/tmp/upn.ldif <<'LDIF'
dn: CN=carol,CN=Users,DC=example,DC=test
changetype: modify
replace: userPrincipalName
userPrincipalName: carol.jones@corp.example
LDIF
quiet ldbmodify -H /var/lib/samba/private/sam.ldb /tmp/upn.ldif

# The KDC issues a ticket to an account only when the account has an SPN,
# and S4U2Self asks for a ticket to svc-hoop.
quiet samba-tool spn add hoop/sidecar.example.test svc-hoop
quiet samba-tool spn add postgres/db.example.test svc-pg
quiet samba-tool spn add postgres/other.example.test svc-pg

quiet samba-tool delegation for-any-protocol svc-hoop on
quiet samba-tool delegation add-service svc-hoop postgres/db.example.test

quiet samba-tool domain exportkeytab /tmp/service.keytab --principal=svc-hoop
quiet samba-tool domain exportkeytab /tmp/target.keytab --principal=postgres/db.example.test

quiet samba -D

cat >/tmp/krb5.conf <<'CONF'
[libdefaults]
 default_realm = EXAMPLE.TEST
 dns_lookup_kdc = false
[realms]
 EXAMPLE.TEST = {
  kdc = 127.0.0.1
 }
CONF

for _ in $(seq 1 30); do
    if KRB5_CONFIG=/tmp/krb5.conf kinit -c /tmp/cc -kt /tmp/service.keytab svc-hoop@EXAMPLE.TEST >/tmp/kinit 2>&1; then
        exit 0
    fi
    sleep 1
done

echo "the KDC did not start" >&2
cat /tmp/kinit >&2
exit 1
PROVISION

docker cp -q "$NAME:/tmp/service.keytab" "$DIR/service.keytab"
docker cp -q "$NAME:/tmp/target.keytab" "$DIR/target.keytab"

cat >"$DIR/krb5.conf" <<CONF
[libdefaults]
 default_realm = EXAMPLE.TEST
 dns_lookup_kdc = false
 udp_preference_limit = 1
[realms]
 EXAMPLE.TEST = {
  kdc = $(docker port "$NAME" 88/tcp | head -1)
 }
CONF

step "Get and verify a ticket for each person"

cd "$HERE/../../identity/krb5"
CGO_ENABLED=0 HOOP_TEST_S4U_DIR="$DIR" go test -count=1 -v -run 'TestS4UAgainstARealKDC$' .
