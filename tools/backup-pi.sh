#!/bin/sh
# Daily pull of the gateway's configuration and state to this Mac (keeps 30 copies).
# Archives contain VPN credentials: the folder is mode 0700 and git-ignored.
set -eu
dest=/Users/matin/dev/personal/pigod/backups
mkdir -p "$dest"
chmod 700 "$dest"
out="$dest/papi-$(date +%Y-%m-%d).tgz"
ssh -o BatchMode=yes -o ConnectTimeout=15 papi 'cd / && sudo tar --exclude=var/lib/rpi-vpn/backups -czf - \
    etc/rpi-vpn etc/swanctl etc/wireguard etc/nftables.conf etc/nftables.d \
    etc/sysctl.d etc/strongswan.d etc/sudoers.d etc/systemd/system etc/ssh/sshd_config.d \
    etc/systemd/journald.conf.d etc/avahi/avahi-daemon.conf etc/NetworkManager/system-connections \
    etc/fan-telegram-bot.env usr/local/libexec/rpi-vpn usr/local/sbin usr/local/bin usr/local/lib/pigod \
    opt/rpi-vpn-dashboard/server.mjs opt/rpi-vpn-dashboard/public opt/rpi-vpn-dashboard/package.json \
    opt/rpi-vpn-dashboard/package-lock.json var/lib/rpi-vpn var/lib/fan-telegram-bot 2>/dev/null' >"$out.part"
[ -s "$out.part" ] && tar -tzf "$out.part" >/dev/null
mv "$out.part" "$out"
chmod 600 "$out"
ls -1t "$dest"/papi-*.tgz | tail -n +31 | xargs -r rm -f
echo "backup ok: $out ($(du -h "$out" | cut -f1))"
