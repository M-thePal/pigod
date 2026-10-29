#!/bin/sh
# Moves credentials and selections from an extracted legacy backup (the old
# rpi-vpn layout) into pigod's layout on the Pi. Nothing secret is printed.
#   deploy/import-secrets.sh BACKUP_DIR [ssh-target] [vless-url-file]
set -eu
src=$(cd "$1" && pwd)
target=${2:-pi}
vless=${3:-}
root=$(cd "$(dirname "$0")/.." && pwd)
out=$(mktemp -d "${TMPDIR:-/tmp}/pigod-secrets.XXXXXX")
chmod 700 "$out"
trap 'rm -rf "$out"' EXIT

python3 - "$src" "$out" <<'PY'
import json, os, re, shutil, sys, time
src, out = sys.argv[1:]
p = lambda *a: os.path.join(src, *a)

def mk(path, mode=0o700):
    os.makedirs(os.path.join(out, path), exist_ok=True)
    os.chmod(os.path.join(out, path), mode)

def write(path, data, mode=0o600):
    full = os.path.join(out, path)
    os.makedirs(os.path.dirname(full), exist_ok=True)
    with open(full, "w") as f:
        f.write(data)
    os.chmod(full, mode)

mk("etc/pigod/secrets")
sec = open(p("etc/swanctl/conf.d/90-surfshark-secrets.conf")).read()
eap_id = re.search(r"^\s*id\s*=\s*(\S+)", sec, re.M).group(1)
eap_secret = re.search(r'^\s*secret\s*=\s*"?([^"\n]+)"?', sec, re.M).group(1).strip()
user, pw = open(p("etc/rpi-vpn/profiles/openvpn/auth.txt")).read().split("\n")[:2]
wgkey = open(p("etc/rpi-vpn/profiles/wireguard/private.key")).read().strip()
write("etc/pigod/secrets/surfshark.json", json.dumps({
    "eap_id": eap_id, "eap_secret": eap_secret,
    "openvpn_user": user.strip(), "openvpn_password": pw.strip(),
    "wireguard_private_key": wgkey, "wireguard_address": "10.14.0.2/16",
}, indent=2) + "\n")

mk("etc/pigod/surfshark", 0o755)
mk("etc/pigod/surfshark/openvpn", 0o700)
shutil.copy(p("etc/rpi-vpn/profiles/surfshark-clusters.json"), os.path.join(out, "etc/pigod/surfshark/clusters.json"))
shutil.copy(p("etc/swanctl/x509ca/surfshark_ikev2.crt"), os.path.join(out, "etc/pigod/surfshark/ikev2-ca.crt"))
mk("etc/swanctl/x509ca", 0o755)
shutil.copy(p("etc/swanctl/x509ca/surfshark_ikev2.crt"), os.path.join(out, "etc/swanctl/x509ca/ikev2-ca.crt"))
d = p("etc/rpi-vpn/profiles/openvpn/tcp")
for f in os.listdir(d):
    if f.endswith("_tcp.ovpn"):
        shutil.copy(os.path.join(d, f), os.path.join(out, "etc/pigod/surfshark/openvpn", f))
        os.chmod(os.path.join(out, "etc/pigod/surfshark/openvpn", f), 0o600)

def first(path):
    try:
        return open(p(path)).read().split()[0]
    except (OSError, IndexError):
        return ""
mk("var/lib/pigod")
write("var/lib/pigod/state.json", json.dumps({
    "mode": "vless",
    "ikev2_host": first("etc/rpi-vpn/profiles/ikev2-selected"),
    "wireguard_host": first("etc/rpi-vpn/profiles/wireguard/selected"),
    "openvpn_host": first("etc/rpi-vpn/profiles/openvpn/selected").removesuffix("_tcp.ovpn"),
    "smart_routing": os.path.exists(p("etc/rpi-vpn/smart-routing-enabled")),
}, indent=2) + "\n")

nft = open(p("var/lib/rpi-vpn/iran-ipv4.nft")).read()
cidrs = re.findall(r"\d+\.\d+\.\d+\.\d+/\d+", nft)
write("var/lib/pigod/iran-ipv4.txt", "\n".join(cidrs) + "\n")
mtime = time.gmtime(os.path.getmtime(p("var/lib/rpi-vpn/iran-ipv4.nft")))
write("var/lib/pigod/iran-ipv4.json", json.dumps({"count": len(cidrs), "updated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", mtime), "source": "RIPE NCC (imported)"}))

env = dict(l.split("=", 1) for l in open(p("etc/fan-telegram-bot.env")).read().splitlines() if "=" in l)
write("etc/pigod/fanbot.env", f"TELEGRAM_BOT_TOKEN={env['TELEGRAM_BOT_TOKEN']}\nFAN_BOT_PASSWORD={env['FAN_BOT_PASSWORD']}\nFAN_GPIO=17\n")
mk("var/lib/pigod-fanbot")
for f in ("authorized-chat-ids.json", "cent-seat-state.json"):
    if os.path.exists(p("var/lib/fan-telegram-bot", f)):
        shutil.copy(p("var/lib/fan-telegram-bot", f), os.path.join(out, "var/lib/pigod-fanbot", f))

dash = dict(l.split("=", 1) for l in open(p("etc/rpi-vpn/dashboard.env")).read().splitlines() if "=" in l)
write("web-password", dash["DASHBOARD_PASSWORD"].strip().strip("'\"") + "\n")
print(f"prepared: surfshark credentials, {len(os.listdir(d))} OpenVPN profiles, {len(cidrs)} Iran prefixes, fan bot, dashboard password")
PY

[ -n "$vless" ] && cp "$vless" "$out/vless-url" && chmod 600 "$out/vless-url"

COPYFILE_DISABLE=1 tar --no-xattrs --no-mac-metadata -C "$out" -czf - . | ssh "$target" 'set -e
umask 077
t=$(mktemp -d)
tar -xzf - -C "$t"
sudo sh -s "$t" <<"EOS"
set -e
t=$1
cd "$t"
cp -R etc/pigod/. /etc/pigod/
install -d -m 0755 /etc/swanctl/x509ca && install -m 0644 etc/swanctl/x509ca/ikev2-ca.crt /etc/swanctl/x509ca/ikev2-ca.crt
install -d -m 0700 /var/lib/pigod
[ -s /var/lib/pigod/state.json ] || install -m 0600 var/lib/pigod/state.json /var/lib/pigod/state.json
install -m 0600 var/lib/pigod/iran-ipv4.txt var/lib/pigod/iran-ipv4.json /var/lib/pigod/
chown -R root:root /etc/pigod /var/lib/pigod
chmod 0700 /etc/pigod/secrets /etc/pigod/surfshark/openvpn
chmod 0600 /etc/pigod/secrets/* /etc/pigod/fanbot.env /etc/pigod/surfshark/openvpn/*
chmod 0644 /etc/pigod/surfshark/clusters.json /etc/pigod/surfshark/ikev2-ca.crt
install -d -m 0700 /var/lib/pigod-fanbot
cp var/lib/pigod-fanbot/* /var/lib/pigod-fanbot/ 2>/dev/null || true
id -u pigod-fan >/dev/null 2>&1 && chown -R pigod-fan:pigod-fan /var/lib/pigod-fanbot
install -d -m 0700 /var/lib/pigod-web
id -u pigod-web >/dev/null 2>&1 && chown pigod-web:pigod-web /var/lib/pigod-web && \
    runuser -u pigod-web -- /usr/local/bin/pigod web --set-password <web-password
if [ -s vless-url ] && [ -S /run/pigod/agent.sock ]; then /usr/local/bin/pigod ctl vless import <vless-url; fi
EOS
rc=$?
rm -rf "$t"
exit $rc'
echo "secrets imported to $target"
