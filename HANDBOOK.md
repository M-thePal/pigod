# pigod handbook

pigod turns a Raspberry Pi into a VPN gateway for the home LAN. Devices that use the Pi as their gateway and DNS go through the VPN, except Iranian destinations, which go straight to the ISP ("Iran smart routing"). This file is the source of truth for the installed system. Update it with every change. `deploy/deploy.sh` copies it to `/usr/local/share/doc/pigod/HANDBOOK.md` on the Pi.

The previous system (shell scripts + Node dashboard on `papi`) is kept in `legacy/` for reference only. Do not deploy it.

## 1. Secrets

This file holds no secrets. On the Pi, every secret is root-only (`0600` inside `0700` directories):

| File | Content |
| --- | --- |
| `/etc/pigod/secrets/surfshark.json` | Surfshark EAP id/secret, OpenVPN user/password, WireGuard private key |
| `/etc/pigod/secrets/repath.uri` | `repath://` config of client `pi-hmd` (contains its private key) |
| `/etc/pigod/secrets/vless.json` | parsed VLESS + Reality link of the personal server `riven` |
| `/etc/pigod/fanbot.env` | Telegram bot token (bot made only for this Pi), bot access password |
| `/var/lib/pigod-web/auth.json` | dashboard password as PBKDF2-SHA256 hash (owner `pigod-web`) |
| `/run/pigod/openvpn.auth`, `/run/pigod/sing-box.json`, `/etc/swanctl/conf.d/pigod.conf` | generated at runtime from the above |

On the Mac: `secrets/` (git-ignored) holds `vless-riven.url` and the extracted 2026-10-21 papi backup used for the import. Never print these files into a chat or log.

## 2. Hardware, OS, access

| Item | Value |
| --- | --- |
| Device | Raspberry Pi 3 Model B+ (the old Pi, OS reinstalled 2026-10-29) |
| OS | Debian 13 (trixie), Raspberry Pi OS, kernel 6.18, aarch64, `multi-user.target` |
| Hostname / user | `pi` / `pi` (passwordless sudo), SSH key only, no root login |
| SSH | `ssh pi@192.168.1.82` or `ssh pi@pi.local` (alias `pi` in `~/.ssh/config`) |
| Power | `get_throttled` shows past under-voltage (`0xd0008` after boot). This Pi corrupted its SD card before because of power. Use a good 5 V / 2.5 A supply. |

`papi` (the other Pi, user `parastou`) is still running somewhere else with the old system and the old Telegram bot. The two do not share anything any more.

## 3. Network

```text
Internet ── router 192.168.1.1 (DHCP OFF) ── LAN 192.168.1.0/24
                                              ├── Pi eth0 192.168.1.82 (static, NetworkManager profile pigod-eth0)
                                              └── clients: DHCP from the Pi (192.168.1.100–199, 12 h), gateway + DNS = 192.168.1.82
```

- **Whole-LAN gateway since 2026-10-29.** The Pi serves DHCP (`dhcp.enabled` in `deploy/site.json`, leases in `/var/lib/pigod-dns/leases`); the router's DHCP is off. Never run both. If the Pi is down, turn the router's DHCP back on. Every deploy and mode switch drops the LAN for a few seconds.
- **IPv6:** eth0 has SLAAC addresses from the router so RePath can use its IPv6 paths (`[2a0e:bfc7:1400:1832::1]:2053`). The Pi's own IPv6 output is limited to the `repath6` set (nft chain `out6`). dnsmasq announces the Pi as the **high-preference** IPv6 router and DNS (`ra-param=eth0,high,30,180`), so clients send IPv6 to the Pi, where a `prohibit` route (rule 100 `iif eth0 lookup 230`) refuses it and they fall back to IPv4 through the VPN (a refused attempt takes about 4 s on macOS). If the Pi is down, clients go back to the router's IPv6 after 180 s.
- **Modem:** Irancell TD-i40 A1 (TD-LTE), panel `http://192.168.1.1`. It used one /64 for both WAN and LAN without ND proxy, so LAN IPv6 never worked; the prefix also changes on every LTE reconnect. DHCP-PD was enabled on 2026-10-29 (owner's choice to keep it); after the reboot Irancell delegated no prefix, so the LAN has no global IPv6 now.
- **2026-10-29 finding:** the router advertises IPv6 but forwards nothing. From the Pi, even hop 1 gives no answer to google/cloudflare/RePath IPv6, with forwarding on or off. Until the router's IPv6 WAN works, RePath runs over IPv4 only; its IPv6 sockets stay idle.
- `wlan0` is for emergency management only (nftables never serves DNS/DHCP there). No Wi-Fi profile is set up yet: the local network `Kotlet` needs its password.
- IPv4 only. IPv6 is disabled on the Pi, and dnsmasq strips AAAA answers, so clients that use the Pi's DNS stay on IPv4.
- The DHCP fallback profile `Wired connection 1` still exists with autoconnect off. `deploy/network.sh` changes the address with a 3-minute automatic rollback.

## 4. Architecture

A single Go binary, `/usr/local/bin/pigod`, built on the Mac:

| Command | Unit | Runs as | Job |
| --- | --- | --- | --- |
| `pigod agent` | `pigod-agent.service` | root | Owns everything network-related: tunnels, nftables, policy routing, DNS upstreams, health checks, failover, Iran list, metrics, control API on `/run/pigod/agent.sock` (root:pigod 0660) |
| `pigod web :9090` | `pigod-web.service` | `pigod-web` (group `pigod`), sandboxed | Dashboard. Talks to the agent through the socket only. |
| `pigod ctl …` | – | root | Command-line client of the same API |
| `dnsmasq` | `pigod-dns.service` | dnsmasq | DNS forwarder on eth0 + lo; upstreams in `/run/pigod-dns/servers` |
| `fanbot.py` | `pigod-fanbot.service` | `pigod-fan` (group gpio) | PWM fan on GPIO 17 + Telegram control + CEnT-S@HOME seat alerts |
| charon | `strongswan.service` | root | IKEv2 daemon, driven by the agent through `swanctl` |

The network never depends on the dashboard. If `pigod-agent` stops, it tears everything down and turns off `ip_forward`, so LAN clients are blocked (fail closed). If it crashes, systemd restarts it within 3 s, and a watchdog restarts it if its loop hangs.

### Modes

| Mode | How | DNS upstream | MSS |
| --- | --- | --- | --- |
| `repath` | `pigod-repath` (built from the owner's `RePath/core`) on TUN `repath0` (10.111.0.2/30); UDP (port 2053) + Reality multipath to production 150.40.117.60; all server IPv4 addresses pinned | 1.1.1.1, 8.8.8.8 | – |
| `vless` | sing-box 1.14.3 TUN `vless0` (172.19.0.1/30) to `riven` 5.61.28.229:443, VLESS + Reality | 1.1.1.1, 8.8.8.8 | – |
| `ikev2` | strongSwan, EAP-MSCHAPv2, virtual IP on eth0, SNAT to it | Surfshark 162.252.172.57, 149.154.159.92 | 1310 |
| `openvpn-tcp` | openvpn child process, `tun0` | Surfshark | 1200 |
| `wireguard` | kernel `wg0`, 10.14.0.2/16, MTU 1280 | Surfshark | 1240 |
| `direct` | ISP, masquerade | ISP 10.10.10.10, 10.255.255.254 | – |

### Routing (IPv4)

```text
rule  60  fwmark 0x50524f (PRO)  lookup 221   probes of a tunnel before the LAN moves onto it
rule  70  to <endpoint>          lookup main  the tunnel never routes into itself
rule  75  fwmark 0x495241 (IRA)  lookup main  Iranian destinations, direct sockets (DoH, IKE probe)
rule  80  fwmark 0x525049 (RPI)  lookup 220   LAN Internet traffic
rule  90  lookup main suppress_prefixlength 0  connected/host routes (LAN, tunnel subnets)
rule 100  to 192.168.1.0/24      lookup main
rule 220  lookup 220                          the Pi's own traffic
table 220: active path + "unreachable default metric 32767" (fail closed)
```

nftables table `inet pigod`: DNS redirect for LAN clients, IRA/RPI marking (set `iran`), a forward chain with default drop (per-mode rules in `lan_out` / `lan_return` / `vpn_nat`), MSS clamps, a `clients` set for the dashboard, and masquerade for all IRA-marked traffic. That last rule also covers the Pi's own Iranian traffic, which is rerouted after a tunnel source address was chosen (the old system got this wrong).

`rp_filter` is 0 everywhere, including tunnels created later (sysctl glob, and the agent also sets it on each new link). With systemd's default of 2, tunnel replies are dropped while table 220 is closed.

### Connection lifecycle

1. Wait until eth0 has 192.168.1.82.
2. Resolve the server with pinned DNS-over-HTTPS over the direct path, then pin the endpoint (rule 70).
3. Start the tunnel and verify it carries HTTPS through table 221 (targets are IP literals, so no DNS is involved). Only after that does the LAN move: table 220 route, forward/NAT rules, DNS.
   IKEv2: endpoints first get a 2-second IKE_SA_INIT probe; up to 3 that answer are tried; the last good endpoint goes first.
4. Health check every 5 s: if the receive counter grew, the tunnel is OK; otherwise, and at least every 30 s anyway, an active HTTPS probe runs. Two failures in a row mean the tunnel is dead.
5. Recovery:
   - **IKEv2:** temporary Direct at once, then a failover search. The selected server and then the failover list are each tested end to end in an isolated network namespace (a private charon, a real 500 KB download). The first one that works is connected. If none works, the search repeats every 3 minutes.
   - **VLESS / OpenVPN / WireGuard:** retries with backoff (10–30 s). After 3 failures: temporary Direct, retry every 3 minutes. The retry is verified through table 221, so Direct keeps working during it.
   The owner's chosen mode (`/var/lib/pigod/state.json`) is never changed by failover.
6. Owner switches (dashboard or `ctl mode`) are transactional: only the chosen server is tried, and if it fails (up to 100 s), the previous choice is restored.

Measured 2026-10-29: VLESS connect 9 s, IKEv2 10 s, Direct 2 s. With the IKEv2 endpoint blackholed: degraded at +20 s, temporary Direct at +41 s, a verified London endpoint at +59 s.

## 5. Dashboard

`http://192.168.1.82:9090/` (or `pi.local:9090`), user `admin`, LAN only, no TLS. `GET /healthz` needs no login. HTTP Basic auth uses a PBKDF2 hash and a cache of verified headers, and locks a client out for 10 minutes after 10 failures. POST requests must be same-origin. Security headers and CSP are set. Live updates use Server-Sent Events (`/api/events`, one shared agent call every 3 s), with polling as a fallback. The files are embedded in the binary (`internal/web/static`), with no build step.

The dashboard shows: connection state (Protected / Temporarily direct / Unstable / Connecting / Direct), public IP, tunnel IP, latency (HTTPS time to first byte over the live path), and uptime. A route list (personal server, Surfshark IKEv2 / OpenVPN TCP / WireGuard, Direct) opens a confirm sheet with a location search. For IKEv2, the sheet also lists the failover servers with their last isolated test, a Test button for each, and Test all. The page also shows a progress banner, the Iran smart-routing switch, Pi resources with a power warning, throughput, devices that used the gateway in the last 10 minutes, how to point a device at the gateway, a filterable activity log, and a password change form (12–72 printable ASCII characters).

## 6. Operations

```bash
sudo pigod ctl status
sudo pigod ctl mode vless                     # or ikev2 [host] | openvpn-tcp [host] | wireguard [host] | direct
sudo pigod ctl restart
sudo pigod ctl locations vienna
sudo pigod ctl smart on|off
sudo pigod ctl test cz-prg.prod.surfshark.com # isolated test, live tunnel untouched
sudo pigod ctl test-all && sudo pigod ctl health
sudo pigod ctl fallback host1 host2 ...       # replace the IKEv2 failover order
sudo pigod ctl vless import < link.txt        # new personal server link (type=tcp, security=reality only)
sudo pigod ctl repath import < pi-hmd.repath  # RePath config (the Mac copy: ~/.config/repath/friends/pi-hmd.repath)
sudo pigod ctl iran-update
sudo pigod ctl logs 100
sudo pigod ctl diagnostics                    # snapshot written after failures
journalctl -u pigod-agent -u pigod-dns -u pigod-web -u pigod-fanbot -f
```

Logs persist across reboots (journald, at most 48 MB) so a boot problem can be read afterwards.

## 7. Build and deploy (from the Mac)

```bash
deploy/deploy.sh pi                     # build linux/arm64, copy, run install.sh (installs missing apt packages)
WITH_VENDOR=1 deploy/deploy.sh pi       # also ship sing-box (deploy/vendor) and build pigod-repath from ../RePath/core
deploy/import-secrets.sh secrets/papi-2026-10-21 pi secrets/vless-riven.url   # one-time credential import
```

Site settings (address, router, ISP DNS, DHCP, failover order) live in `deploy/site.json`. `install.sh` never changes the IP address. Use `deploy/network.sh ADDRESS/PREFIX ROUTER` (detached, with rollback), then confirm with `sudo systemctl stop pigod-net-rollback.timer` from the new address. Vendored binaries are in git-ignored `deploy/vendor/`: sing-box 1.14.3 linux-arm64, SHA-256 `29dae24d…174e` of the release tarball, verified against the GitHub release digest. Codex CLI 0.165.0 (musl aarch64, digest-verified) is at `~/.local/bin/codex`, linked from `/usr/local/bin/codex`. It is not logged in yet (`codex login --device-auth`).

## 8. Fan bot

The fan follows the temperature curve: on at 59 °C, off at 57 °C, full speed at 75 °C, 25–100 % duty, smoothed. Telegram commands are `/on`, `/off` (8 hours, then auto), `/auto`, `/speed N` and `/status`, plus the same as keyboard buttons. The mode (including an "off until" time or a manual speed) is saved in `/var/lib/pigod-fanbot/fan-state.json` and restored after restarts; `install.sh` restarts the bot only when `fanbot.py` changed. A chat must send the access password once; authorized chats were carried over from papi. The bot also checks the CEnT-S@HOME calendar every 30 minutes and announces new seats in Persian. Telegram traffic leaves through the VPN like all of the Pi's own traffic, so the bot waits while the Pi is fail-closed or on temporary Direct.

## 9. Known limitations (2026-10-29)

- **OpenVPN TCP does not work on this ISP:** TCP connects, but the TLS handshake never starts (DPI). The mode is kept for other networks.
- **WireGuard gets no replies** to handshakes (0 B received). Either UDP to Surfshark is blocked here, or the WireGuard key from papi is no longer registered with Surfshark. Generating a new key in the Surfshark account would tell which.
- An IKEv2 endpoint can pass the isolated test and then degrade within minutes. The 30-second active probe now catches stalls, but recovery still takes about a minute.
- Emergency Wi-Fi is not configured.
- **HDMI output does not work** (found 2026-10-30): the EDID, the hot-plug line (flaky when the cable is moved) and the chip registers (PHY on, transmitter and video enabled) are fine, but no picture reaches a display with two cables, two TV ports and another monitor, even with output forced in firmware. It is either the connector's video pins or the output stage. The Pi is managed over SSH, the dashboard and `pi-remote` instead.
- **If the Pi drops off the network** (2026-10-30: a loose LAN cable after a power-adapter swap): turn the modem's DHCP back on to restore the house's internet, then turn the Pi's DHCP off before handing DHCP back to it.
- Dashboard: HTTP Basic auth on the LAN, no TLS. Never port-forward 9090.

## 9a. Remote management (pd management network)

A WireGuard hub on **pd-vps** (`5.61.28.229`, Iranian VPS, SSH port 2233, alias `pd-vps`) links the Pis and the owner's devices on `10.99.0.0/24`, from anywhere, including during international outages (the hub is domestic):

| Peer | Address |
| --- | --- |
| pd-vps (hub, UDP 51820) | 10.99.0.1 |
| pi-hmd (this Pi) | 10.99.0.2 |
| papi | 10.99.0.3 (joins with `secrets/mgmt/papi-setup.sh`, run once on papi) |
| Mac | 10.99.0.10 |
| phone (Matin-s-A55) | 10.99.0.11 |

- **On the hub:**
  - `wg-quick@mgmt0` runs the interface, with the key inline in `/etc/wireguard/mgmt0.conf`.
  - `pd-mgmt-firewall.service` turns on forwarding for mgmt0 only (global `ip_forward` stays 0) and loads table `inet pd_mgmt`: peer-to-peer only, no Internet through the hub. These live in a separate unit because Ubuntu's AppArmor profile for wg-quick blocks sysctl and nft in PostUp.
  - chisel (443, 9000, 127.0.0.1:2222), ntfy (47801) and sshd (2233) on the same VPS are untouched.
- **On this Pi:** `wg-quick@mgmt0` (`/etc/wireguard/mgmt0.conf`, keepalive 25 s), independent of pigod: its tunnels never touch `mgmt0`. pd-vps's IP is inside the Iran list, so the Pi reaches it over the ISP even when the VPN is down; rule 90 keeps replies to 10.99.0.0/24 in the main table.
- **From the Mac:** `ssh pi-remote` / `ssh papi-remote` jump through pd-vps, with no WireGuard app needed. For the dashboard, run `ssh -L 9090:127.0.0.1:9090 pi-remote` and open `http://127.0.0.1:9090`, which keeps the password off the hub, since the hub can see unencrypted traffic. With the WireGuard app (config `secrets/mgmt/mac.conf`, phone: `secrets/mgmt/phone-qr.png`), 10.99.0.x is reachable directly.
- **Exit through this Pi:** a peer whose profile sends `0.0.0.0/0` (phone profile `pi-hmd-exit`: `secrets/mgmt/phone-exit.conf` / `phone-exit-qr.png`, DNS 10.99.0.2, `::/0` included so IPv6 cannot leak) browses exactly like a device at home: RePath, Iran smart routing, the Pi's DNS. How it works:
  - On the hub, `Table = off` plus pi-hmd's peer owning `0.0.0.0/0`, and a policy rule `iif mgmt0 lookup 199` (table 199: `default dev mgmt0`). Only traffic arriving on mgmt0 is sent to the Pi; the hub's own routing is untouched.
  - In pigod, `extra_clients: [{iface: mgmt0, net: 10.99.0.0/24}]` in `site.json` makes mgmt0 a client network everywhere the LAN is one (DNS redirect, marking, forward/NAT rules, dashboard device list, dnsmasq `interface=mgmt0`).
  - Verified 2026-10-30 with a client simulated on the hub: egress 150.40.117.60 (RePath), time.ir direct with HTTP 200.
- Keys and configs live in `secrets/mgmt/` on the Mac (git-ignored).

## 9b. RePath

RePath is the owner's own protocol (`~/dev/personal/RePath`). `repath/` here is a separate Go module, `pigod-repath`, that imports `github.com/RePath-Net/core` through a `replace` to `../../RePath/core`. It reads the `repath://` file, runs `core.Start` and serves the TUN, leaving routing to pigod. The Pi's client is `pi-hmd`, added on production (150.40.117.60) as a user of `repath-bot` with an empty `sent_uri`, so the bot never messages it, and its key is kept in `allow.keys` across the bot's rewrites. Backups on the server: `/var/lib/repath-bot/*.bak-pi-hmd-*`. **79.137.197.209 is staging; do not touch it.**

## 10. Change log

| Date | Change | Verification |
| --- | --- | --- |
| 2026-10-30 | Power: a weak adapter caused under-voltage (12 events in 10 min); the 33 W Xiaomi adapter shows `0x0`. A reboot left the house offline (loose LAN cable), so the modem DHCP was used for a while and DHCP was then moved back to the Pi. Journal made persistent. HDMI diagnosed as hardware. | Mac and phone leases from the Pi again, egress 150.40.117.60, Google and time.ir 200. |
| 2026-10-30 | Fan bot keeps its mode across restarts (deploys had reset "off for 8 h" to auto twice). | Restart test: off, its end time, expiry back to auto and manual speed all restored; live bot restored "off until 10:29". |
| 2026-10-30 | Exit through the Pi for remote WireGuard peers (`extra_clients`, hub table 199); LAN clients may now reach tunnel servers directly (`endpoints` set). | Simulated mgmt client: egress 150.40.117.60, time.ir 200; SSH from the Mac to the RePath server works. |
| 2026-10-30 | Remote management: WireGuard hub `mgmt0` on pd-vps (10.99.0.0/24) with this Pi as 10.99.0.2; Mac/phone configs; papi setup script; SSH aliases `pd-vps`, `pi-remote`, `papi-remote`. | Pi handshake with the hub, 50 ms ping; pd-vps reaches the Pi on 22 and 9090; `ssh pi-remote` works through the jump host; chisel/ntfy/ssh on pd-vps still active. |
| 2026-10-29 | IPv6 on eth0 for RePath, the Pi's own IPv6 limited to the RePath server, client IPv6 refused via a high-preference RA plus a prohibit route. | Mac picks the Pi as its IPv6 router (pref high); client and Pi IPv6 to other hosts refused; RePath opens IPv6 sockets, but the router does not forward IPv6 at all (no reply even at hop 1). |
| 2026-10-29 | Whole-LAN gateway: DHCP moved from the router to the Pi. RePath added as the top mode (client `pi-hmd` on production) and made the active mode. | Mac got its lease from the Pi and routes through it; RePath connected in 3 s, egress 150.40.117.60, Google and time.ir 200, 1 MB at ~1 MB/s. |
| 2026-10-29 | Rebuilt from scratch as **pigod** (Go agent + dashboard + ctl, Python fan bot) on the old Pi 3B+ with a fresh Debian 13, for the 192.168.1.0/24 network as an opt-in gateway. Credentials, OpenVPN profiles, Surfshark catalog, Iran list, fan bot chats and dashboard password imported from the 2026-10-21 papi backup. New Telegram bot made for this Pi. | VLESS, IKEv2 and Direct connected; Iran sites direct, other sites through the tunnel; switch rollback; blackhole failover; isolated server test with cleanup; dashboard auth/CSRF/SSE; desktop, 375 px, light and dark; cold reboot came back to VLESS on its own. |
