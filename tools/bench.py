#!/usr/bin/env python3
"""Download benchmark from the Pi with CPU sampling.

  bench.py vpn <bytes>      download via the active VPN (Pi's default policy routing)
  bench.py direct <bytes>   download via the ISP (Iran-bypass fwmark, LAN source)
"""
import socket
import ssl
import sys
import threading
import time

HOST = "speed.cloudflare.com"
SO_MARK = 36


def cpu_sample():
    with open("/proc/stat") as f:
        parts = [int(x) for x in f.readline().split()[1:]]
    idle = parts[3] + parts[4]
    softirq = parts[6]
    return sum(parts), idle, softirq


def main():
    path, size = sys.argv[1], int(sys.argv[2])
    raw = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    if path == "direct":
        raw.setsockopt(socket.SOL_SOCKET, SO_MARK, 0x495241)
        raw.bind(("192.168.31.82", 0))
    raw.settimeout(20)
    ip = socket.gethostbyname(HOST)
    raw.connect((ip, 443))
    s = ssl.create_default_context().wrap_socket(raw, server_hostname=HOST)
    s.sendall(f"GET /__down?bytes={size} HTTP/1.1\r\nHost: {HOST}\r\nUser-Agent: bench\r\nConnection: close\r\n\r\n".encode())

    peak = {"busy": 0.0, "softirq": 0.0}
    done = threading.Event()

    def sampler():
        prev = cpu_sample()
        while not done.wait(1):
            cur = cpu_sample()
            total = cur[0] - prev[0] or 1
            peak["busy"] = max(peak["busy"], 100 * (1 - (cur[1] - prev[1]) / total))
            peak["softirq"] = max(peak["softirq"], 100 * (cur[2] - prev[2]) / total)
            prev = cur

    threading.Thread(target=sampler, daemon=True).start()
    got = 0
    t0 = time.monotonic()
    try:
        while True:
            chunk = s.recv(65536)
            if not chunk:
                break
            got += len(chunk)
    except socket.timeout:
        pass
    dt = time.monotonic() - t0
    done.set()
    print(f"{path:6} {got / 1e6:6.1f} MB in {dt:5.1f}s = {got * 8 / dt / 1e6:6.2f} Mbit/s  "
          f"peak CPU {peak['busy']:.0f}% (softirq {peak['softirq']:.0f}%, 4 cores)")


main()
