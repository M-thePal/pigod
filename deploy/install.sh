#!/bin/sh
# Installs or upgrades pigod from a staging directory on the Pi (run as root).
# Network addressing is NOT changed here; see network.sh.
set -eu
stage=$(cd "$(dirname "$0")" && pwd)
cd "$stage"

need="strongswan-swanctl charon-systemd libcharon-extra-plugins libcharon-extauth-plugins \
libstrongswan-extra-plugins libstrongswan-standard-plugins wireguard-tools openvpn dnsmasq-base \
nftables curl tcpdump python3-gpiozero python3-lgpio"
missing=$(for p in $need; do dpkg -s "$p" >/dev/null 2>&1 || echo "$p"; done)
if [ -n "$missing" ]; then
    # shellcheck disable=SC2086 # one argument per package
    DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends $missing
fi

getent group pigod >/dev/null || groupadd --system pigod
id -u pigod-web >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --user-group pigod-web
id -u pigod-fan >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --user-group pigod-fan
usermod -aG pigod pigod-web
getent group gpio >/dev/null && usermod -aG gpio pigod-fan

install -d -m 0755 /etc/pigod /usr/local/lib/pigod /usr/local/share/doc/pigod
install -d -m 0700 /etc/pigod/secrets /var/lib/pigod
install -d -m 0755 /etc/pigod/surfshark

install -m 0755 pigod /usr/local/bin/pigod.new && mv /usr/local/bin/pigod.new /usr/local/bin/pigod
[ -f sing-box ] && { install -m 0755 sing-box /usr/local/bin/sing-box.new && mv /usr/local/bin/sing-box.new /usr/local/bin/sing-box; }
[ -f libcronet.so ] && install -m 0644 libcronet.so /usr/local/bin/libcronet.so
[ -f pigod-repath ] && { install -m 0755 pigod-repath /usr/local/bin/pigod-repath.new && mv /usr/local/bin/pigod-repath.new /usr/local/bin/pigod-repath; }
# Restart the fan bot only when its code changed (its mode survives restarts anyway).
fanbot_changed=1
cmp -s fanbot.py /usr/local/lib/pigod/fanbot.py && fanbot_changed=0
install -m 0644 fanbot.py /usr/local/lib/pigod/fanbot.py
install -m 0644 pigod.json /etc/pigod/pigod.json
install -m 0644 dnsmasq.conf /etc/pigod/dnsmasq.conf
install -m 0644 dns-direct /etc/pigod/dns-direct
[ -f HANDBOOK.md ] && install -m 0644 HANDBOOK.md /usr/local/share/doc/pigod/HANDBOOK.md
[ -f health-seed.tsv ] && install -m 0644 health-seed.tsv /etc/pigod/surfshark/health-seed.tsv

install -m 0644 etc/sysctl-pigod.conf /etc/sysctl.d/60-pigod.conf
install -m 0644 etc/strongswan-pigod.conf /etc/strongswan.d/charon/zz-pigod.conf
install -d /etc/systemd/journald.conf.d && install -m 0644 etc/journald-pigod.conf /etc/systemd/journald.conf.d/10-pigod.conf
install -m 0644 etc/sshd-pigod.conf /etc/ssh/sshd_config.d/10-pigod.conf
install -m 0644 etc/nm-pigod.conf /etc/NetworkManager/conf.d/90-pigod.conf
printf 'nf_conntrack\nwireguard\n' >/etc/modules-load.d/pigod.conf
modprobe nf_conntrack 2>/dev/null || true
modprobe wireguard 2>/dev/null || true

# The Pi resolves through its own forwarder.
if ! grep -q '^nameserver 127.0.0.1$' /etc/resolv.conf 2>/dev/null || [ -L /etc/resolv.conf ]; then
    rm -f /etc/resolv.conf
    printf '# Managed by pigod: local pigod-dns forwarder\nnameserver 127.0.0.1\noptions timeout:2 attempts:2\n' >/etc/resolv.conf
fi

# IPv6 on eth0 (SLAAC from the router) for RePath; the agent limits its use.
if nmcli -g ipv6.method connection show pigod-eth0 2>/dev/null | grep -qx disabled; then
    nmcli connection modify pigod-eth0 ipv6.method auto ipv6.ignore-auto-dns yes ipv6.addr-gen-mode stable-privacy
    nmcli device reapply eth0 || true
fi

for u in systemd/*.service; do install -m 0644 "$u" "/etc/systemd/system/$(basename "$u")"; done

# Appliance profile: no desktop, no services that are not needed.
systemctl set-default multi-user.target >/dev/null
for s in lightdm bluetooth rpcbind.socket rpcbind nfs-blkmap cups cups-browsed nftables ModemManager; do
    systemctl disable --now "$s" >/dev/null 2>&1 || true
done

sysctl --system >/dev/null
systemctl daemon-reload
systemctl restart systemd-journald
sshd -t && systemctl reload ssh
systemctl reload NetworkManager || true
systemctl enable strongswan.service pigod-dns.service pigod-agent.service pigod-web.service >/dev/null
[ -s /etc/pigod/fanbot.env ] && systemctl enable pigod-fanbot.service >/dev/null
systemctl restart strongswan.service
systemctl restart pigod-dns.service
systemctl restart pigod-agent.service
if [ -s /var/lib/pigod-web/auth.json ]; then systemctl restart pigod-web.service; fi
if [ -s /etc/pigod/fanbot.env ] && { [ "$fanbot_changed" = 1 ] || ! systemctl is-active --quiet pigod-fanbot.service; }; then
    systemctl restart pigod-fanbot.service
fi
echo "pigod installed: $(/usr/local/bin/pigod version)"
