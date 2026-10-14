#!/bin/sh
# Activates the rpi-vpn gateway stack on the new Pi (papi) after the old Pi
# is powered off and the Ethernet cable has been moved to this Pi.
set -eu

if [ "$(cat /sys/class/net/eth0/carrier 2>/dev/null)" != 1 ]; then
    echo 'eth0 has no link; plug the Ethernet cable in first' >&2
    exit 1
fi

if ping -c 2 -W 1 192.168.31.82 >/dev/null 2>&1 && ! ip -4 -o address show dev eth0 | grep -q ' 192\.168\.31\.82/'; then
    echo '192.168.31.82 is still answering on the LAN; power off the old Pi first' >&2
    exit 1
fi

# Avahi: Ethernet only; pi.local is published by rpi-vpn-mdns.service.
sed -i \
    -e 's/^#\?allow-interfaces=.*/allow-interfaces=eth0/' \
    -e 's/^#\?publish-addresses=.*/publish-addresses=no/' \
    -e 's/^#\?publish-workstation=.*/publish-workstation=no/' \
    /etc/avahi/avahi-daemon.conf

sysctl -q --system

systemctl daemon-reload
systemctl enable nftables.service strongswan.service avahi-daemon.service \
    rpi-vpn-network.service rpi-vpn-rps.service rpi-vpn-gateway.service \
    rpi-vpn-lan.service rpi-vpn-watchdog.service rpi-vpn-dashboard.service \
    rpi-vpn-mdns.service rpi-vpn-iran-routes.timer rpi-vpn-diagnostics.timer

systemctl start rpi-vpn-network.service
systemctl restart nftables.service
systemctl restart strongswan.service avahi-daemon.service
systemctl start rpi-vpn-rps.service rpi-vpn-gateway.service rpi-vpn-lan.service \
    rpi-vpn-watchdog.service rpi-vpn-dashboard.service rpi-vpn-mdns.service \
    rpi-vpn-iran-routes.timer rpi-vpn-diagnostics.timer

sleep 20
systemctl --no-pager --plain list-units 'rpi-vpn-*' nftables.service strongswan.service avahi-daemon.service
ip -br address show eth0
ip route
cat /etc/rpi-vpn/mode
