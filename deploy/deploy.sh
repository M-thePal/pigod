#!/bin/sh
# Builds pigod on the Mac and installs it on the Pi.
#   deploy/deploy.sh [ssh-target]      (default: pi)
# Binaries that are not built here (sing-box) are taken from deploy/vendor/.
set -eu
target=${1:-pi}
root=$(cd "$(dirname "$0")/.." && pwd)
stage=$(mktemp -d "${TMPDIR:-/tmp}/pigod-stage.XXXXXX")
trap 'rm -rf "$stage"' EXIT

cd "$root"
version=$(git describe --always --dirty 2>/dev/null || echo dev)
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$stage/pigod" ./cmd/pigod

python3 - "$root/deploy/site.json" "$stage" <<'PY'
import json, sys
site = json.load(open(sys.argv[1]))
stage = sys.argv[2]
json.dump(site, open(f"{stage}/pigod.json", "w"), indent=2)
open(f"{stage}/dns-direct", "w").write("".join(f"server={s}\n" for s in site["direct_dns"]))
lines = [
    "# Rendered by pigod deploy. LAN DNS forwarder; upstreams follow the active route.",
    f"interface={site['iface']}",
    "interface=lo",
] + [f"interface={e['iface']}" for e in site.get("extra_clients", [])] + [
    "except-interface=wlan0",
    f"listen-address=127.0.0.1,{site['address']}",
    "bind-dynamic",
    "no-resolv",
    "servers-file=/run/pigod-dns/servers",
    "all-servers",
    "domain-needed",
    "bogus-priv",
    "stop-dns-rebind",
    "rebind-localhost-ok",
    "filter-AAAA",
    "cache-size=10000",
    "use-stale-cache=86400",
    "max-ttl=5",
    "neg-ttl=60",
    "log-facility=-",
    "pid-file=",
]
d = site.get("dhcp", {})
if d.get("enabled"):
    lines += [
        "dhcp-authoritative",
        f"dhcp-range={d['start']},{d['end']},12h" if not d.get("lease") else f"dhcp-range={d['start']},{d['end']},{d['lease']}",
        f"dhcp-option=option:router,{site['address']}",
        f"dhcp-option=option:dns-server,{site['address']}",
        "dhcp-leasefile=/var/lib/pigod-dns/leases",
        "log-dhcp",
    ]
if site.get("ipv6_ra"):
    # The Pi announces itself as the preferred IPv6 router (and DNS) so client
    # IPv6 reaches it and is refused there instead of bypassing the VPN.
    lines += [
        "enable-ra",
        f"dhcp-range=::,constructor:{site['iface']},ra-only,64,1h",
        f"ra-param={site['iface']},high,30,180",
    ]
open(f"{stage}/dnsmasq.conf", "w").write("\n".join(lines) + "\n")
PY

cp fanbot/fanbot.py deploy/install.sh "$stage/"
cp -R deploy/systemd deploy/etc "$stage/"
[ -f HANDBOOK.md ] && cp HANDBOOK.md "$stage/"
[ -f deploy/health-seed.tsv ] && cp deploy/health-seed.tsv "$stage/"
if [ "${WITH_VENDOR:-0}" = 1 ]; then
    cp deploy/vendor/sing-box "$stage/"
    [ -f deploy/vendor/libcronet.so ] && cp deploy/vendor/libcronet.so "$stage/"
    (cd repath && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$stage/pigod-repath" .)
fi

echo "deploying $version to $target"
COPYFILE_DISABLE=1 tar --no-xattrs --no-mac-metadata -C "$stage" -czf - . | ssh "$target" 'rm -rf /tmp/pigod-stage && mkdir -p /tmp/pigod-stage && tar -xzf - -C /tmp/pigod-stage && sudo sh /tmp/pigod-stage/install.sh; rc=$?; rm -rf /tmp/pigod-stage; exit $rc'
