#!/bin/sh
# Moves eth0 to the static gateway address with an automatic rollback.
# Run as root, detached (the SSH session drops when the address changes):
#   nohup sh network.sh ADDRESS/PREFIX ROUTER >/tmp/pigod-network.log 2>&1 &
# Then confirm from the new address within 3 minutes:
#   sudo systemctl stop pigod-net-rollback.timer
set -eu
addr=$1 router=$2
old=$(nmcli -g GENERAL.CONNECTION device show eth0)

nmcli connection delete pigod-eth0 >/dev/null 2>&1 || true
nmcli connection add type ethernet ifname eth0 con-name pigod-eth0 \
    ipv4.method manual ipv4.addresses "$addr" ipv4.gateway "$router" \
    ipv4.ignore-auto-dns yes ipv4.route-metric 100 \
    ipv6.method disabled connection.autoconnect yes connection.autoconnect-priority 100 >/dev/null

# Rollback: if not cancelled within 180 s, go back to the previous profile.
systemctl stop pigod-net-rollback.timer >/dev/null 2>&1 || true
systemd-run --unit pigod-net-rollback --on-active=180 /bin/sh -c \
    "nmcli connection modify pigod-eth0 connection.autoconnect no; nmcli connection modify '$old' connection.autoconnect yes; nmcli connection up '$old'" >/dev/null

sleep 2
nmcli connection up pigod-eth0
# Keep DHCP as a dormant fallback only.
nmcli connection modify "$old" connection.autoconnect no || true
echo "switched to $addr; confirm by stopping pigod-net-rollback.timer"
