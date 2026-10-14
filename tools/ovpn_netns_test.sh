#!/bin/sh
# Full OpenVPN TCP tunnel test inside an isolated network namespace.
# openvpn runs in the main namespace with the Iran-bypass fwmark (direct ISP
# path) and --ifconfig-noexec/--route-noexec, so it never touches the live
# gateway's addresses or routes; its tun device is then moved into netns.
# Usage: ovpn_netns_test.sh <profile-host> [seconds]
set -u
host=$1
secs=${2:-30}
ns=vpntest
dev=tunprobe
log=/run/ovpn-probe.log
profile=/etc/rpi-vpn/profiles/openvpn/tcp/${host}_tcp.ovpn

cleanup() {

    [ -n "${pid:-}" ] && { kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; }
    ip netns del "$ns" 2>/dev/null
    ip link del "$dev" 2>/dev/null
}
trap cleanup EXIT INT TERM
ip netns del "$ns" 2>/dev/null

openvpn --config "$profile" --auth-user-pass /etc/rpi-vpn/profiles/openvpn/auth.txt \
    --auth-nocache --mark 0x495241 --dev "$dev" --dev-type tun \
    --ifconfig-noexec --route-noexec --route-nopull --pull-filter ignore redirect-gateway \
    --script-security 0 --verb 3 --log "$log" &
pid=$!

t0=$(date +%s)
while ! grep -q 'Initialization Sequence Completed' "$log" 2>/dev/null; do
    if [ $(( $(date +%s) - t0 )) -ge 75 ] || ! kill -0 "$pid" 2>/dev/null; then
        echo "--- $host: tunnel NOT established within 75s; log tail:"
        grep -vE 'auth|AUTH|password' "$log" | tail -12
        exit 1
    fi
    sleep 1
done
echo "--- $host: tunnel up in $(( $(date +%s) - t0 ))s ($(grep -oE 'link remote: \[AF_INET\][0-9.:]+' "$log" | tail -1))"

local_ip=$(grep -oE 'ifconfig [0-9.]+ [0-9.]+' "$log" | tail -1 | awk '{print $2}')
netmask=$(grep -oE 'ifconfig [0-9.]+ [0-9.]+' "$log" | tail -1 | awk '{print $3}')
ip netns add "$ns"
mkdir -p "/etc/netns/$ns"
printf 'nameserver 162.252.172.57\nnameserver 149.154.159.92\n' >"/etc/netns/$ns/resolv.conf"
ip link set "$dev" netns "$ns"
ip -n "$ns" link set lo up
ip -n "$ns" address add "$local_ip/$(python3 -c "import ipaddress;print(ipaddress.IPv4Network('0.0.0.0/$netmask').prefixlen)")" dev "$dev"
ip -n "$ns" link set "$dev" mtu 1500 up
ip -n "$ns" route add default dev "$dev"

x() { ip netns exec "$ns" "$@"; }
x curl -s -m 15 https://ipinfo.io/json | grep -E '"(ip|city|country)"' | tr -d '\n '; echo
x curl -s -m 25 -o /dev/null -w 'download: %{http_code} %{size_download}B %{speed_download}B/s\n' 'https://speed.cloudflare.com/__down?bytes=5000000'
end=$(( $(date +%s) + secs )); ok=0; fail=0
while [ "$(date +%s)" -lt "$end" ]; do
    if x curl -s -m 5 -o /dev/null https://www.cloudflare.com/cdn-cgi/trace; then ok=$((ok+1)); else fail=$((fail+1)); fi
    sleep 2
done
echo "sustained ${secs}s: ok=$ok fail=$fail"
rm -rf "/etc/netns/$ns" "$log"
