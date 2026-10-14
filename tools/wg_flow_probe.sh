#!/bin/sh
# Fresh isolated WireGuard flow per run; sends N pings of one size, prints per-packet result.
# Usage: wg_flow_probe.sh <endpoint-ip> <server-pubkey> <size> <count>
set -u
ip=$1; pub=$2; size=$3; count=$4; ns=vpntest; dev=wgtest; mark=${FWMARK:-0x495241}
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
line=""
i=1
while [ $i -le "$count" ]; do
    if ip netns exec "$ns" ping -q -c 1 -W 1 -s "$size" 1.1.1.1 >/dev/null 2>&1; then line="$line+"; else line="$line."; fi
    i=$((i+1))
done
echo "size $size: $line"
