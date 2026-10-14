#!/bin/sh
# Fresh isolated WireGuard flow; fast burst then timed pings to tell count-based vs time-based blocking.
set -u
ip=$1; pub=$2; ns=vpntest; dev=wgtest; mark=${FWMARK:-0x495241}
cleanup() { ip link del "$dev" 2>/dev/null; ip netns del "$ns" 2>/dev/null; }
trap cleanup EXIT INT TERM
cleanup
ip netns add "$ns"
ip link add "$dev" type wireguard
wg set "$dev" fwmark "$mark" listen-port $((20000 + $$ % 20000)) private-key /etc/rpi-vpn/profiles/wireguard/private.key \
    peer "$pub" endpoint "$ip:51820" allowed-ips 0.0.0.0/0
ip link set "$dev" netns "$ns"
ip -n "$ns" address add 10.14.0.2/16 dev "$dev"
ip -n "$ns" link set "$dev" mtu 1420 up
ip -n "$ns" route add default dev "$dev"
ip netns exec "$ns" ping -c 1 -W 3 1.1.1.1 >/dev/null 2>&1   # handshake + first packet
t0=$(date +%s)
echo "fast burst (40 pings, 0.05s apart): $(ip netns exec "$ns" ping -q -c 40 -i 0.05 -W 1 1.1.1.1 | grep -oE '[0-9]+ received')"
echo "after burst, +$(( $(date +%s) - t0 ))s: $(ip netns exec "$ns" ping -q -c 3 -W 1 1.1.1.1 | grep -oE '[0-9]+ received') of 3"
