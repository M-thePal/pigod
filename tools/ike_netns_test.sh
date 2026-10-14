#!/bin/sh
# Full Surfshark IKEv2 tunnel test with a private strongSwan instance inside an
# isolated network + mount namespace (own /run, own xfrm state, own routes).
# The live gateway only gets: a veth pair, one ip rule for the veth subnet,
# a separate nft table for marking/NAT, and two tagged accept rules in the
# gateway forward chain. All are removed on exit.
# Usage: ike_netns_test.sh <endpoint-ip> <server-hostname> [seconds]
set -u
ip=$1
host=$2
secs=${3:-20}
ns=ikeprobe
work=/var/tmp/ikeprobe
tag=pigod-probe

cleanup() {
    ip netns pids "$ns" 2>/dev/null | xargs -r kill 2>/dev/null
    sleep 1
    ip netns del "$ns" 2>/dev/null
    ip link del vprobe0 2>/dev/null
    while ip rule del pref 60 2>/dev/null; do :; done
    nft delete table inet pigod_probe 2>/dev/null
    for h in $(nft -a list chain inet rpi_vpn_gateway forward 2>/dev/null | awk -v t="\"$tag\"" '$0 ~ t {print $NF}'); do
        nft delete rule inet rpi_vpn_gateway forward handle "$h"
    done
    rm -rf "$work" "/etc/netns/$ns"
}
trap cleanup EXIT INT TERM
cleanup

# --- isolated network path: netns -> veth -> main ns (direct ISP mark) -> eth0
ip netns add "$ns"
ip link add vprobe0 type veth peer name vprobe1
ip link set vprobe1 netns "$ns"
ip address add 10.199.0.1/30 dev vprobe0
ip link set vprobe0 up
ip -n "$ns" address add 10.199.0.2/30 dev vprobe1
ip -n "$ns" link set vprobe1 up
ip -n "$ns" link set lo up
ip -n "$ns" route add default via 10.199.0.1
ip rule add pref 60 to 10.199.0.0/30 lookup main

nft -f - <<EOF
table inet pigod_probe {
    chain pre {
        type filter hook prerouting priority mangle - 5; policy accept;
        iifname "vprobe0" meta mark set 0x495241
    }
    chain post {
        type nat hook postrouting priority srcnat - 5; policy accept;
        oifname "eth0" ip saddr 10.199.0.0/30 masquerade random
    }
}
EOF
nft insert rule inet rpi_vpn_gateway forward iifname vprobe0 oifname eth0 accept comment "\"$tag\""
nft insert rule inet rpi_vpn_gateway forward iifname eth0 oifname vprobe0 ct state established,related accept comment "\"$tag\""

# --- private strongSwan configuration
mkdir -p "$work/swanctl/conf.d" "$work/swanctl/x509ca" "/etc/netns/$ns"
printf 'nameserver 162.252.172.57\nnameserver 149.154.159.92\n' >"/etc/netns/$ns/resolv.conf"
cp /etc/swanctl/x509ca/surfshark_ikev2.crt "$work/swanctl/x509ca/"
sed -E -e "s/^( *local_addrs *= *).*/\1 10.199.0.2/" \
       -e "s/^( *remote_addrs *= *).*/\1 $ip/" \
       -e "s/^( *id *= *).*/\1 $host/" \
       -e "s/^( *esp_proposals *= *).*/\1 ${ESP:-default}/" \
       /etc/swanctl/conf.d/20-surfshark-ikev2.conf >"$work/swanctl/conf.d/20.conf"
cp /etc/swanctl/conf.d/90-surfshark-secrets.conf "$work/swanctl/conf.d/90.conf"
printf 'include conf.d/*.conf\n' >"$work/swanctl/swanctl.conf"
chmod -R go-rwx "$work"
cat >"$work/strongswan.conf" <<EOF
charon-systemd {
    load_modular = yes
    plugins {
        include /etc/strongswan.d/charon/*.conf
        error-notify { load = no }
        lookip { load = no }
        resolve { load = no }
    }
    filelog {
        probe {
            path = /run/charon-probe.log
            default = 1
            ike = 1
            time_format = %T
        }
    }
}
EOF

# --- everything below runs in the netns with a private tmpfs /run
ip netns exec "$ns" unshare --mount --propagation private sh -s "$work" "$secs" "$host" "${QUICK:-0}" "$ip" <<'INNER'
work=$1; secs=$2; host=$3; quick=$4; ip=$5
mount -t tmpfs none /run
STRONGSWAN_CONF=$work/strongswan.conf /usr/sbin/charon-systemd &
for i in $(seq 1 20); do [ -S /run/charon.vici ] && break; sleep 0.5; done
SWANCTL_DIR=$work/swanctl swanctl --load-all --noprompt >/dev/null || { echo "swanctl load failed"; cat /run/charon-probe.log; exit 1; }
t0=$(date +%s)
if [ "$quick" = 1 ]; then
    if swanctl --initiate --child surfshark-ipv4 --timeout 20 >/run/initiate.out 2>&1; then
        r=$(curl -s -m 15 -o /dev/null -w '%{http_code} %{size_download} %{speed_download}' 'https://speed.cloudflare.com/__down?bytes=1000000')
        set -- $r
        if [ "$1" = 200 ] && [ "$2" = 1000000 ]; then st=WORKS; else st=BLOCKED_DATA; fi
        printf '%s\t%s\t%s\t%s KB/s\n' "$st" "$host" "$ip" "$(( ${3%.*} / 1024 ))"
    else
        printf '%s\t%s\t%s\t-\n' IKE_FAILED "$host" "$ip"
    fi
    exit 0
fi
if swanctl --initiate --child surfshark-ipv4 --timeout 40 >/run/initiate.out 2>&1; then
    echo "--- $host: IKEv2 tunnel UP in $(( $(date +%s) - t0 ))s"
else
    echo "--- $host: IKEv2 tunnel FAILED after $(( $(date +%s) - t0 ))s"
    grep -E 'IKE_SA_INIT|IKE_AUTH|EAP|retransmit|giving up|NAT|failed|received|sending packet' /run/initiate.out | grep -vE 'secret|password' | tail -15
    exit 1
fi
curl -s -m 15 https://ipinfo.io/json | grep -E '"(ip|city|country)"' | tr -d '\n '; echo
curl -s -m 25 -o /dev/null -w 'download: %{http_code} %{size_download}B %{speed_download}B/s\n' 'https://speed.cloudflare.com/__down?bytes=5000000'
end=$(( $(date +%s) + secs )); ok=0; fail=0
while [ "$(date +%s)" -lt "$end" ]; do
    if curl -s -m 5 -o /dev/null https://www.cloudflare.com/cdn-cgi/trace; then ok=$((ok+1)); else fail=$((fail+1)); fi
    sleep 2
done
echo "sustained ${secs}s: ok=$ok fail=$fail"
swanctl --list-sas --raw 2>/dev/null | grep -oE 'bytes-(in|out)=[0-9]+' | tr '\n' ' '; echo
INNER
