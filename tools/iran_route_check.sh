#!/bin/sh
# For popular Iranian domains: resolve via the gateway's DNS (VPN upstream) and
# via the ISP resolver (router), and report whether each answer is in the
# iran_ipv4 set (i.e. would go direct) or would go through the VPN.
# Run on the Pi as root.
domains="digikala.com aparat.com snapp.ir divar.ir torob.com filimo.com namava.ir varzesh3.com tapsi.ir zarinpal.com shaparak.ir bmi.ir bankmellat.ir my.irancell.ir mci.ir eitaa.com rubika.ir bale.ai soroush-app.ir sheypoor.com alibaba.ir snappfood.ir digipay.ir cafebazaar.ir myket.ir tamin.ir my.gov.ir sana.adliran.ir isna.ir khabaronline.ir tgju.org arvancloud.ir"

in_set() {
    nft get element inet rpi_vpn_gateway iran_ipv4 "{ $1 }" >/dev/null 2>&1 && echo DIRECT || echo VPN
}

first_a() {
    python3 - "$1" "$2" <<'PY'
import socket, struct, sys, random
name, server = sys.argv[1], sys.argv[2]
tid = random.randint(0, 65535)
q = struct.pack("!HHHHHH", tid, 0x0100, 1, 0, 0, 0)
for label in name.split("."):
    q += bytes([len(label)]) + label.encode()
q += b"\0" + struct.pack("!HH", 1, 1)
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
if server == "192.168.31.1":
    s.setsockopt(socket.SOL_SOCKET, 36, 0x495241)
s.settimeout(4)
try:
    s.sendto(q, (server, 53))
    data = s.recv(4096)
except OSError:
    print("-"); sys.exit()
an = struct.unpack("!H", data[6:8])[0]
off = 12
while data[off]:
    off += data[off] + 1
off += 5
for _ in range(an):
    if data[off] & 0xC0 == 0xC0:
        off += 2
    else:
        while data[off]:
            off += data[off] + 1
        off += 1
    rtype, _, _, rlen = struct.unpack("!HHIH", data[off:off + 10])
    off += 10
    if rtype == 1:
        print(socket.inet_ntoa(data[off:off + 4])); sys.exit()
    off += rlen
print("-")
PY
}

printf '%-18s %-16s %-7s %-16s %-7s\n' domain via-pi-dns route via-isp-dns route
for d in $domains; do
    a=$(first_a "$d" 127.0.0.1)
    b=$(first_a "$d" 192.168.31.1)
    ra=-; rb=-
    [ "$a" != - ] && ra=$(in_set "$a")
    [ "$b" != - ] && rb=$(in_set "$b")
    printf '%-18s %-16s %-7s %-16s %-7s\n' "$d" "$a" "$ra" "$b" "$rb"
done
