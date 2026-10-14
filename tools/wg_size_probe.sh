#!/bin/sh
# Same isolated netns WireGuard setup; probes which inner packet sizes survive.
# Usage: wg_size_probe.sh <endpoint-ip> <server-pubkey>
set -u
ip=$1; pub=$2; ns=vpntest; dev=wgtest; mark=${FWMARK:-0x495241}
cleanup() { ip link del "$dev" 2>/dev/null; ip netns del "$ns" 2>/dev/null; }
trap cleanup EXIT INT TERM
cleanup
ip netns add "$ns"
ip link add "$dev" type wireguard
wg set "$dev" fwmark "$mark" private-key /etc/rpi-vpn/profiles/wireguard/private.key \
    peer "$pub" endpoint "$ip:51820" allowed-ips 0.0.0.0/0
ip link set "$dev" netns "$ns"
ip -n "$ns" address add 10.14.0.2/16 dev "$dev"
ip -n "$ns" link set "$dev" mtu 1420 up
ip -n "$ns" route add default dev "$dev"
for s in 8 56 200 500 900 1200 1350; do
    r=$(ip netns exec "$ns" ping -q -c 4 -i 0.5 -W 2 -s "$s" 1.1.1.1 | grep -oE '[0-9]+ received')
    echo "icmp payload $s: $r of 4"
done
ip netns exec "$ns" wg show "$dev" transfer
