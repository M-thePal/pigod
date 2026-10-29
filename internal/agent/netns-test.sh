# Isolated IKEv2 server test (run by pigod-agent as root).
# Args: IFACE IP HOST WORKDIR
# The live gateway only gets, for the duration of the test: a veth pair, one
# ip rule (pref 50) for the veth /30, a separate nft table for marking/NAT and
# two tagged accept rules in the pigod forward chain. All are removed on exit.
# Prints one line: WORKS|BLOCKED_DATA|IKE_FAILED <host> <ip> <KB/s|->
set -u
ifn=$1 ip=$2 host=$3 work=$4
ns=pigodprobe
tag=pigod-probe

cleanup() {
    ip netns pids "$ns" 2>/dev/null | xargs -r kill 2>/dev/null
    sleep 0.3
    ip netns del "$ns" 2>/dev/null
    ip link del pgprobe0 2>/dev/null
    while ip rule del pref 50 2>/dev/null; do :; done
    nft delete table inet pigod_probe 2>/dev/null
    for h in $(nft -a list chain inet pigod forward 2>/dev/null | awk -v t="\"$tag\"" '$0 ~ t {print $NF}'); do
        nft delete rule inet pigod forward handle "$h"
    done
    rm -rf "/etc/netns/$ns"
}
trap cleanup EXIT INT TERM
cleanup

ip netns add "$ns"
ip link add pgprobe0 type veth peer name pgprobe1
ip link set pgprobe1 netns "$ns"
ip address add 10.199.0.1/30 dev pgprobe0
ip link set pgprobe0 up
ip -n "$ns" address add 10.199.0.2/30 dev pgprobe1
ip -n "$ns" link set pgprobe1 up
ip -n "$ns" link set lo up
ip -n "$ns" route add default via 10.199.0.1
ip rule add pref 50 to 10.199.0.0/30 lookup main

nft -f - <<EOF
table inet pigod_probe {
    chain pre {
        type filter hook prerouting priority mangle - 5; policy accept;
        iifname "pgprobe0" meta mark set 0x495241
    }
    chain post {
        type nat hook postrouting priority srcnat - 5; policy accept;
        oifname "$ifn" ip saddr 10.199.0.0/30 masquerade random
    }
}
EOF
nft insert rule inet pigod forward iifname pgprobe0 oifname "$ifn" accept comment "\"$tag\""
nft insert rule inet pigod forward iifname "$ifn" oifname pgprobe0 ct state established,related accept comment "\"$tag\""

mkdir -p "/etc/netns/$ns"
printf 'nameserver 162.252.172.57\nnameserver 149.154.159.92\n' >"/etc/netns/$ns/resolv.conf"

# A private /run keeps the probe charon's sockets away from the live daemon.
ip netns exec "$ns" unshare --mount --propagation private sh -s "$work" "$host" "$ip" <<'INNER'
work=$1; host=$2; ip=$3
mount -t tmpfs none /run
STRONGSWAN_CONF=$work/strongswan.conf /usr/sbin/charon-systemd >/dev/null 2>&1 &
for i in $(seq 1 40); do [ -S /run/charon.vici ] && break; sleep 0.25; done
SWANCTL_DIR=$work/swanctl swanctl --load-all --noprompt >/dev/null 2>&1
if swanctl --initiate --child surfshark-ipv4 --timeout 15 >/dev/null 2>&1; then
    r=$(curl -s --connect-timeout 5 -m 12 -o /dev/null -w '%{http_code} %{size_download} %{speed_download}' \
        'https://speed.cloudflare.com/__down?bytes=500000')
    set -- $r
    if [ "${1:-0}" = 200 ] && [ "${2:-0}" = 500000 ]; then
        printf 'WORKS %s %s %s\n' "$host" "$ip" "$(( ${3%.*} / 1024 ))"
    else
        printf 'BLOCKED_DATA %s %s -\n' "$host" "$ip"
    fi
else
    printf 'IKE_FAILED %s %s -\n' "$host" "$ip"
fi
INNER
