#!/usr/bin/env python3
"""Probe Surfshark endpoints over the direct ISP path without touching the active tunnel.

Every socket is bound to the Pi's LAN address and carries the Iran-bypass fwmark,
so it is routed via the main table (ISP) and never matches the IPsec policy.
Run as root:  vpn_probe.py <ip> [<ip> ...]
"""
import os
import socket
import struct
import sys
import time

SRC = "192.168.31.82"
MARK = 0x495241
SO_MARK = 36


def sock(kind):
    s = socket.socket(socket.AF_INET, kind)
    s.setsockopt(socket.SOL_SOCKET, SO_MARK, MARK)
    s.bind((SRC, 0))
    return s


def tcp(ip, port):
    s = sock(socket.SOCK_STREAM)
    s.settimeout(4)
    t = time.monotonic()
    try:
        s.connect((ip, port))
        return f"open {1000 * (time.monotonic() - t):.0f}ms"
    except socket.timeout:
        return "timeout"
    except OSError as e:
        return e.strerror or str(e)
    finally:
        s.close()


def ike_sa_init(ip, port):
    """Send a minimal IKEv2 IKE_SA_INIT (AES-CBC-256/SHA2-256/Curve25519) and wait for a reply."""
    spi_i = os.urandom(8)

    def transform(ttype, tid, attrs=b"", last=False):
        body = struct.pack("!BBH", ttype, 0, tid) + attrs
        return struct.pack("!BBH", 0 if last else 3, 0, 4 + len(body)) + body

    keylen = struct.pack("!HH", 0x800E, 256)
    transforms = (
        transform(1, 12, keylen)   # ENCR_AES_CBC 256
        + transform(2, 12)         # PRF_HMAC_SHA2_256
        + transform(3, 12)         # AUTH_HMAC_SHA2_256_128
        + transform(4, 31, last=True)  # DH Curve25519
    )
    proposal_body = struct.pack("!BBBB", 1, 1, 0, 4) + transforms
    proposal = struct.pack("!BBH", 0, 0, 4 + len(proposal_body)) + proposal_body
    sa = struct.pack("!BBH", 34, 0, 4 + len(proposal)) + proposal               # next: KE
    ke_body = struct.pack("!HH", 31, 0) + os.urandom(32)
    ke = struct.pack("!BBH", 40, 0, 4 + len(ke_body)) + ke_body                  # next: Nonce
    nonce = struct.pack("!BBH", 0, 0, 4 + 32) + os.urandom(32)
    payloads = sa + ke + nonce
    header = spi_i + bytes(8) + struct.pack("!BBBBII", 33, 0x20, 34, 0x08, 0, 28 + len(payloads))
    packet = header + payloads
    if port == 4500:
        packet = bytes(4) + packet  # non-ESP marker

    s = sock(socket.SOCK_DGRAM)
    s.settimeout(3)
    try:
        for _ in range(2):
            t = time.monotonic()
            s.sendto(packet, (ip, port))
            try:
                data, _ = s.recvfrom(4096)
            except socket.timeout:
                continue
            if port == 4500:
                data = data[4:]
            ms = 1000 * (time.monotonic() - t)
            if len(data) >= 28 and data[:8] == spi_i:
                return f"reply {ms:.0f}ms ({len(data)}B)"
            return f"unexpected reply {len(data)}B"
        return "no reply"
    finally:
        s.close()


def ping(ip):
    rc = os.system(f"ping -q -c 3 -W 2 -m {MARK} -I {SRC} {ip} >/tmp/.probe_ping 2>&1")
    out = open("/tmp/.probe_ping").read()
    line = [l for l in out.splitlines() if "packets transmitted" in l]
    return line[0].split(",")[2].strip() if line else f"rc={rc}"


for ip in sys.argv[1:]:
    print(f"{ip:16} ping[{ping(ip)}] "
          f"tcp1443[{tcp(ip, 1443)}] tcp443[{tcp(ip, 443)}] "
          f"ike500[{ike_sa_init(ip, 500)}] ike4500[{ike_sa_init(ip, 4500)}]", flush=True)
