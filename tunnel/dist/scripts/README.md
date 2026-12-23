# tunnel/dist/scripts

The [hsh release](https://github.com/hoophq/hsh/releases) bundles the CLI,
the privileged daemon and these scripts. The daemon handles service setup.

## Files

| File           | Role                                                    |
|----------------|---------------------------------------------------------|
| `install.sh`   | Locates the sibling `hsh-tunneld`, self-elevates with `sudo`, runs `hsh-tunneld install`, prints next-steps. POSIX `/bin/sh` (works on dash/busybox). |
| `uninstall.sh` | Same shape, runs `hsh-tunneld uninstall`. Looks at `/usr/local/bin/hsh-tunneld` first so it works after the tarball directory is gone. |

## Tarball layout

```
hsh-linux-x64/
  hsh                   # unprivileged CLI (Bun binary)
  hsh-tunneld           # privileged daemon (Go binary)
  install.sh            # this directory
  uninstall.sh
  LICENSE
  README.md             # user-facing docs (separate from this file)
```

The scripts use `$(dirname "$0")` to locate `hsh-tunneld`, so the layout
above is the minimum — additional files in the same directory are
ignored.

## Local test recipe

Use a disposable Linux host. The test needs a privileged Ubuntu container
with systemd as PID 1 and write access to the host cgroup mount. With that
image tagged `hsh-systemd-smoke:24.04`, run from the repo root:

```bash
mkdir -p /tmp/tarball
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /tmp/tarball/hsh-tunneld ./tunnel/cmd/hsh-tunneld
cp tunnel/dist/scripts/{install,uninstall}.sh /tmp/tarball/
chmod +x /tmp/tarball/{install,uninstall}.sh
docker run --rm --privileged --cgroupns=host \
  --tmpfs /run --tmpfs /run/lock \
  -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
  -v /tmp/tarball:/opt/tarball:ro \
  -v "$PWD/tunnel/dist/scripts/test:/opt/test:ro" \
  --name hsh-install-test -d hsh-systemd-smoke:24.04
docker exec hsh-install-test bash /opt/test/run-smoke.sh
docker stop hsh-install-test
```

[run-smoke.sh](test/run-smoke.sh) checks install, status and uninstall.
