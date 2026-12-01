#!/usr/bin/env bash
# Deploys a released soar-server to a host running deploy/soar.service. See DEPLOY.md.
#
#   deploy/deploy.sh HOST VERSION    build VERSION (a tag, e.g. v0.2.6), stage it, swap, restart
#   deploy/deploy.sh HOST rollback   put back the binary the last deploy replaced
#
# HOST is anything ssh accepts (root@203.0.113.7). Set GOARCH for a non-amd64 host, and YES=1
# to skip the confirmation before the restart.
set -euo pipefail

usage() { sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }
[ $# -eq 2 ] || usage
host=$1 version=$2
bin=/usr/local/bin/soar-server
arch=${GOARCH:-amd64}

remote() { ssh -o BatchMode=yes "$host" "$@"; }

# Waits for the service to come up on the binary just installed, and says whether it did.
started() {
  remote "sleep 3; systemctl is-active --quiet soar.service &&
    [ \"\$(sha256sum < /proc/\$(systemctl show soar.service -p MainPID --value)/exe)\" = \"\$(sha256sum < $bin)\" ] &&
    journalctl -u soar.service --no-pager --since -10s | grep -q 'msg=serving'"
}

if [ "$version" = rollback ]; then
  remote "test -x $bin.prev" || { echo "no $bin.prev on $host to roll back to" >&2; exit 1; }
  remote "install -m 755 $bin.prev $bin && systemctl restart soar.service"
  if started; then
    echo "rolled back; soar.service is serving"
  else
    echo "soar.service didn't come back: check journalctl -u soar.service" >&2
    exit 1
  fi
  exit 0
fi

case $version in v[0-9]*) ;; *) echo "VERSION must be a release tag such as v0.2.6" >&2; exit 2 ;; esac

# Build through the module proxy, so the binary's build info records the exact version
# (go version -m), unlike a build from a local checkout.
work=$(mktemp -d)
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
echo "building soar-server $version for linux/$arch"
(cd "$work" && GOOS=linux GOARCH=$arch CGO_ENABLED=0 GOFLAGS=-trimpath GOBIN='' GOPATH="$work/gopath" \
  go install "github.com/getlantern/soar/cmd/soar-server@$version")
built=$(find "$work/gopath/bin" -type f -name soar-server | head -1)
go version -m "$built" | grep -E $'\tmod\t'
sum=$(shasum -a 256 "$built" | cut -d' ' -f1)

echo "staging $bin.$version on $host"
scp -q -o BatchMode=yes "$built" "$host:$bin.$version"
remote "chmod 755 $bin.$version && [ \"\$(sha256sum < $bin.$version | cut -d' ' -f1)\" = $sum ] && $bin.$version -h 2>&1 | grep -q -- -zone" ||
  { echo "the staged binary doesn't match the build, or doesn't run on $host" >&2; exit 1; }

echo "running now: $(remote "sha256sum $bin | cut -c1-16") (since $(remote "systemctl show soar.service -p ActiveEnterTimestamp --value"))"
echo "new:         ${sum:0:16} ($version)"
if [ "${YES:-}" != 1 ]; then
  read -r -p "Restart soar.service on $host? Live sessions are dropped and clients reconnect. [y/N] " ok
  [ "$ok" = y ] || { echo "staged only; nothing restarted"; exit 0; }
fi

remote "cp -p $bin $bin.prev && install -m 755 $bin.$version $bin && systemctl restart soar.service"
if started; then
  echo "soar.service is serving $version; the previous binary is $bin.prev"
  remote "systemctl status soar.service --no-pager | sed -n '3,7p'"
else
  echo "soar.service didn't come up on $version; rolling back" >&2
  remote "install -m 755 $bin.prev $bin && systemctl restart soar.service"
  if started; then
    echo "rolled back to the previous binary" >&2
  else
    echo "the rollback didn't come up either: check journalctl -u soar.service" >&2
  fi
  exit 1
fi
