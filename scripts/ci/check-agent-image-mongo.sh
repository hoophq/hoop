#!/usr/bin/env bash
# Fail when the agent-tools base pinned in Dockerfile.dev cannot produce both
# agent images, or when the mongo wrapper picks the wrong shell on one of them
# (ENG-1212).
#
# release.yml builds hoophq/hoopdev-ng from "<pin>-clean" and skips it with a
# warning when that tag does not exist. A pin without a clean variant left
# hoopdev-ng unpublished from 2026-07 to 2026-11. The clean base has no legacy
# MongoDB 5.0 shell, so the wrapper must run mongosh there. The check runs
# `mongo --version` and one query against a MongoDB server on each base.
#
# Usage: scripts/ci/check-agent-image-mongo.sh   (from the repo root)
# Needs: docker, access to Docker Hub.

set -euo pipefail

REPO=hoophq/agent-tools
WRAPPER=rootfs/opt/hoop/bin/mongo

tag="$(awk -F= '/^ARG[[:space:]]+AGENT_TOOLS_TAG=/{print $2; exit}' Dockerfile.dev)"
[ -n "$tag" ] || { echo "FAIL: no ARG AGENT_TOOLS_TAG in Dockerfile.dev" >&2; exit 1; }

dev_from="$(awk '/^FROM[[:space:]]/{print $2; exit}' scripts/dev/Dockerfile)"
[ "$dev_from" = "$REPO:$tag" ] || {
  echo "FAIL: scripts/dev/Dockerfile uses $dev_from, Dockerfile.dev pins $REPO:$tag" >&2; exit 1; }

fail=0

# check <image> <expected first line pattern> [env...]
check() {
  local image="$1" want="$2"; shift 2
  local out
  if ! out="$(docker run --rm -e HOOP_SESSION_ID=ci "$@" \
      -v "$PWD/$WRAPPER:/opt/hoop/bin/mongo:ro" --entrypoint /opt/hoop/bin/mongo \
      "$image" --version 2>&1)"; then
    echo "FAIL: $image ${*:-}: mongo --version failed: $out" >&2; fail=1; return
  fi
  if ! head -n1 <<<"$out" | grep -Eq "$want"; then
    echo "FAIL: $image ${*:-}: want /$want/, got: $(head -n1 <<<"$out")" >&2; fail=1; return
  fi
  echo "ok: $image ${*:-}: $(head -n1 <<<"$out")"
}

LEGACY='^MongoDB shell version v5\.'
MONGOSH='^[0-9]+\.[0-9]+\.[0-9]+$'

for image in "$REPO:$tag" "$REPO:$tag-clean"; do
  docker pull -q "$image" >/dev/null || {
    echo "FAIL: $image is not published; release.yml cannot build from it" >&2; exit 1; }
done

check "$REPO:$tag"       "$LEGACY"
check "$REPO:$tag"       "$MONGOSH" -e HOOP_EXEC_MONGOSH_RUNTIME=1
check "$REPO:$tag-clean" "$MONGOSH"
check "$REPO:$tag-clean" "$MONGOSH" -e HOOP_EXEC_MONGOSH_RUNTIME=1

# The default command of a MongoDB connection (`mongo --quiet <uri>`, script on
# stdin) must return a query result on both images.
net="agent-image-mongo-$$"
cleanup() { docker rm -f "$net-db" >/dev/null 2>&1 || true; docker network rm "$net" >/dev/null 2>&1 || true; }
trap cleanup EXIT
docker network create "$net" >/dev/null
docker run -d --name "$net-db" --network "$net" mongo:7 >/dev/null
for _ in $(seq 1 30); do
  docker exec "$net-db" mongosh --quiet --eval 'db.runCommand({ping:1}).ok' >/dev/null 2>&1 && break
  sleep 1
done

query() {
  local image="$1" out
  if ! out="$(echo 'db.ci.drop(); db.ci.insertOne({marker:"eng1212"}); db.ci.find()' |
      docker run --rm -i --network "$net" -e HOOP_SESSION_ID=ci \
      -v "$PWD/$WRAPPER:/opt/hoop/bin/mongo:ro" --entrypoint /opt/hoop/bin/mongo \
      "$image" --quiet "mongodb://$net-db:27017/test" 2>&1)"; then
    echo "FAIL: $image: query failed: $out" >&2; fail=1; return
  fi
  if ! grep -q 'marker.*eng1212' <<<"$out"; then
    echo "FAIL: $image: query returned no document: $out" >&2; fail=1; return
  fi
  echo "ok: $image: query returned the document"
}
query "$REPO:$tag"
query "$REPO:$tag-clean"

exit "$fail"
