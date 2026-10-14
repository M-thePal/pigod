#!/bin/sh
# Full WireGuard tunnel test inside an isolated network namespace.
# The wg UDP socket is created in the main namespace with the Iran-bypass
# fwmark (direct ISP path); the interface itself lives in netns "vpntest",
# so no route, rule or DNS setting of the live gateway is touched.
# Usage: wg_netns_test.sh <endpoint-ip> <server-pubkey> [seconds]
set -u
ip=$1
pub=$2
secs=${3:-30}
mark=${FWMARK:-0x495241}
ns=vpntest
dev=wgtest

cleanup() {
    ip link del "$dev" 2>/dev/null
    ip netns exec "$ns" ip link del "$dev" 2>/dev/null
    ip netns del "$ns" 2>/dev/null
    rm -rf "/etc/netns/$ns"
}
trap cleanup EXIT INT TERM
cleanup

ip netns add "$ns"
mkdir -p "/etc/netns/$ns"
printf 'nameserver 162.252.172.57\nnameserver 149.154.159.92\n' >"/etc/netns/$ns/resolv.conf"

ip link add "$dev" type wireguard
wg set "$dev" fwmark "$mark" private-key /etc/rpi-vpn/profiles/wireguard/private.key \
    peer "$pub" endpoint "$ip:51820" allowed-ips 0.0.0.0/0 persistent-keepalive 25
ip link set "$dev" netns "$ns"
ip -n "$ns" link set lo up
ip -n "$ns" address add 10.14.0.2/16 dev "$dev"
ip -n "$ns" link set "$dev" mtu 1280 up
ip -n "$ns" route add default dev "$dev"

x() { ip netns exec "$ns" "$@"; }

echo "--- endpoint $ip"
x ping -q -c 3 -W 3 162.252.172.57 | grep -E 'transmitted'
hs=$(x wg show "$dev" latest-handshakes | awk '{print $2}')
if [ "${hs:-0}" -gt 0 ]; then echo "handshake: OK ($(( $(date +%s) - hs ))s ago)"; else echo "handshake: NONE"; fi
x curl -s -m 15 -o /dev/null -w 'https small: %{http_code} %{time_total}s\n' https://www.cloudflare.com/cdn-cgi/trace
x curl -s -m 15 https://ipinfo.io/json | grep -E '"(ip|city|country)"' | tr -d '\n '; echo
x curl -s -m 25 -o /dev/null -w 'download: %{http_code} %{size_download}B %{speed_download}B/s\n' https://speed.cloudflare.com/__down?bytes=5000000

echo "--- sustained ${secs}s (DPI often cuts after a delay)"
end=$(( $(date +%s) + secs ))
ok=0; fail=0
while [ "$(date +%s)" -lt "$end" ]; do
    if x curl -s -m 5 -o /dev/null https://www.cloudflare.com/cdn-cgi/trace; then ok=$((ok+1)); else fail=$((fail+1)); fi
    sleep 2
done
echo "requests ok=$ok fail=$fail"
x wg show "$dev" transfer
