# Raspberry Pi VPN Gateway System Handbook

> **Maintenance contract:** This file is the handoff and source-of-truth document for the installed gateway. Every change to networking, VPN profiles, routing, DNS/DHCP, services, dashboard code, credentials handling, or deployment must update the **Current state**, **File map**, and **Change log** sections as appropriate. After editing, copy this file to `/home/pi/Desktop/RASPBERRY-PI-VPN-SYSTEM.md` on the Raspberry Pi and verify both copies have the same SHA-256 hash.

Last verified on the Raspberry Pi: **2026-10-21 23:50 +03:30** (papi)

## 1. Purpose and operating model

This Raspberry Pi is an IPv4 VPN gateway for the home LAN. Devices that receive their DHCP lease from the Pi use the Pi as both their default gateway and DNS server. The Pi can send traffic through Surfshark using IKEv2, WireGuard, or OpenVPN TCP, through the owner's personal VLESS + Reality server (`riven`, via sing-box), or use the ISP directly. Protocol and Surfshark location can be changed from a lightweight local dashboard.

Iran Smart Routing is enabled. Iranian IPv4 destinations bypass the VPN and use the ISP; other Internet traffic uses the selected VPN. The networking layer is independent of the dashboard, so routing and VPN recovery continue if the dashboard is stopped.

## 2. Security and secrets

This handbook intentionally contains **no passwords, VPN credentials, private keys, or cookies**. Ask the owner for SSH/dashboard credentials when needed. Never print or copy the contents of the secret files listed below into an AI conversation or a log.

Secret files are root-owned and mode `0600`:

- `/etc/rpi-vpn/dashboard.env` — dashboard bind settings and Basic Auth password.
- `/etc/swanctl/conf.d/20-surfshark-ikev2.conf` — IKEv2 identity/secret and selected endpoint.
- `/etc/wireguard/wg0.conf` — generated WireGuard configuration.
- `/etc/rpi-vpn/profiles/wireguard/private.key` — WireGuard private key.
- `/etc/rpi-vpn/profiles/openvpn/auth.txt` — OpenVPN credentials.
- `/etc/rpi-vpn/profiles/vless/sing-box.json` — VLESS UUID and Reality key for the personal server. On the Mac the source link is `secrets/vless-riven.url` (gitignored, never commit).

`/home/pi/.codex/auth.json` is owned by `pi`, mode `0600`, and contains reusable ChatGPT account tokens. Treat it like a password: never log, copy into documentation, or include it in backups shared with others.

SSH targets:

```text
pi@pi.local
pi@192.168.31.82
raspberry-pi-vpn (owner's Mac SSH alias)
```

The dashboard uses HTTP Basic Auth on the trusted LAN only. Username is `admin`; the password is stored only in `/etc/rpi-vpn/dashboard.env`. There is no TLS, Internet exposure, or router port-forward for the dashboard.

## 3. Hardware and OS

| Item | Current value |
| --- | --- |
| Device | Raspberry Pi 3 Model B Plus Rev 1.3 |
| OS | Debian GNU/Linux 13 (trixie) |
| Kernel | `6.18.39+rpt-rpi-v8` |
| Architecture | `aarch64` |
| Root storage | 14 GiB; 50% used at last verification |
| RAM | 905 MiB |
| Ethernet link | 100 Mb/s, full duplex |
| Power state | `get_throttled` alternated between `0xd0000` and `0xd0005` during verification; active undervoltage/throttling was intermittent and all historical flags remain set |

The Pi recorded repeated active undervoltage/throttling throughout the maintenance session, with `get_throttled` alternating between `0xd0000` and `0xd0005` without software intervention. Kernel logs also contain an SD-card high-speed-mode failure and filesystem orphan cleanup after an unclean shutdown. A stable 5 V power supply and cable remain required; software cannot correct power instability or guarantee uptime/storage integrity while it continues.

Relevant package versions:

- Node.js `20.19.2`
- OpenVPN `2.6.14`
- strongSwan/charon and swanctl `6.0.1`
- nftables `1.1.3`
- dnsmasq `2.91`
- tcpdump `4.99.5`
- wireguard-tools `1.0.20210914`
- Codex CLI `0.155.1` (Linux ARM64 standalone release)

## 4. Network topology

```text
Internet
   |
Xiaomi Mi Router 4A (model R4AC)
LAN/management: 192.168.31.1/24
router DHCP: disabled after gateway cutover
   |
   | Ethernet, same LAN used on both sides (router-on-a-stick)
   |
Raspberry Pi eth0: 192.168.31.82/24 (static)
DHCP + DNS + NAT + policy routing + VPN
   |
LAN clients: 192.168.31.100-199
gateway and DNS supplied by DHCP: 192.168.31.82
```

Interface roles:

- `eth0` is the required and primary gateway interface. All LAN DHCP, DNS, forwarding, VPN endpoint access, monitoring counters, and dashboard binding use it.
- `wlan0` is reserved for **emergency management only**, not a gateway interface. The earlier runtime-only Wi-Fi profile disappeared after reboot and was not present at last verification. Recreate it only after obtaining the Wi-Fi password from the owner; nftables still prevents DHCP and DNS service on Wi-Fi.
- `lo` is loopback.
- IKEv2 installs a dynamic virtual IPv4 address directly on `eth0` while active; IKEv2 mode was active at last verification.
- WireGuard uses `wg0`; OpenVPN uses `tun0`; VLESS uses the sing-box TUN `vless0` (`172.19.0.1/30`, MTU 1400). These exist only while their protocol is active.

Static Ethernet settings are managed by the persistent NetworkManager connection `rpi-vpn-eth0`:

```text
IPv4 method: manual
address: 192.168.31.82/24
gateway: 192.168.31.1
autoconnect: yes
autoconnect priority: 100
```

The fallback connection `Wired connection 1` is stored persistently but has autoconnect disabled. `/usr/local/libexec/rpi-vpn/network-dhcp-rollback` enables and activates it only for deliberate emergency recovery while router DHCP is temporarily enabled. `rpi-vpn-network.service` runs before the gateway stack and reasserts the static profile on every boot.

Do not change the Ethernet address, router DHCP state, or both routing sides at the same time. Any risky network change needs an automatic rollback and a confirmed emergency access path.

## 5. Current state

At the last verification:

| Item | Value |
| --- | --- |
| Desired/active mode | `vless` / `vless` (personal server `riven`) |
| VPN health | `connected` |
| Selected IKEv2 location | Armenia — Yerevan |
| Selected IKEv2 host | `am-evn.prod.surfshark.com` (seven cached public endpoints) |
| Selected WireGuard host | `at-vie.prod.surfshark.com` |
| Selected OpenVPN TCP profile | `at-vie.prod.surfshark.com_tcp.ovpn` |
| Public VPN IP | `104.28.214.201` via riven (Cloudflare range; the VPS egresses through WARP) — dynamic, diagnostic only |
| IKEv2 virtual IP | `10.6.1.172` |
| Smart Routing | enabled |
| Iranian IPv4 prefixes | 1,742 |
| Iran list source | RIPE NCC delegated statistics |
| Dashboard | `http://pi.local:9090/` or `http://192.168.31.82:9090/` |
| Dashboard health | `http://192.168.31.82:9090/healthz` returns `{"ok":true}` without auth |
| Old dashboard port | `8080` is intentionally closed; stale tabs/bookmarks must use `9090` |
| Ethernet profile | persistent `rpi-vpn-eth0`; static route metric 100 |
| Router DHCP | disabled (`ignore=1` verified through the router API) |
| Pi DHCP | authoritative; cold-boot start completed with zero restarts |
| Active DHCP leases | 7 (dynamic; dashboard count matched the lease file) |

Dynamic IP values, server load, latency, memory, temperature, and client count must be rechecked rather than treated as configuration.

## 6. DHCP and DNS

`rpi-vpn-lan.service` runs dnsmasq only on `eth0` and `127.0.0.1` using `/etc/rpi-vpn/dnsmasq.conf`.

The Xiaomi router DHCP server must remain disabled. Running it together with dnsmasq creates competing leases: some clients receive `.1` as gateway/DNS while others receive `.82`, which causes inconsistent routing and bypasses the Pi. The router's `.82` reservation may remain as an emergency safeguard if router DHCP is intentionally re-enabled during recovery.

- DHCP range: `192.168.31.100` through `192.168.31.199`
- Netmask: `255.255.255.0`
- Lease time: 12 hours
- Advertised router: `192.168.31.82`
- Advertised DNS: `192.168.31.82`
- Lease file: `/var/lib/rpi-vpn/dnsmasq.leases`
- A management-client reservation maps MAC `82:ba:c0:eb:78:4f` to `192.168.31.108`.
- DNS requests from Ethernet LAN clients are redirected to the Pi by nftables, even if a client tries another port-53 resolver.
- AAAA answers are filtered, so the gateway is intentionally IPv4-only.
- dnsmasq cache size is 1,000; short TTLs reduce stale answers during protocol changes.
- VPN mode upstream DNS: Surfshark resolvers `162.252.172.57` and `149.154.159.92`.
- Direct mode upstream DNS: the preserved baseline in `/var/lib/rpi-vpn/resolv.direct`.
- Active dnsmasq upstream file: `/run/rpi-vpn-dnsmasq.servers`.

## 7. VPN and routing design

### Mode control

The persistent requested mode is `/etc/rpi-vpn/mode`; runtime mode and health are under `/run/rpi-vpn/`. Valid modes are:

- `ikev2`
- `wireguard`
- `openvpn-tcp`
- `vless` — personal VLESS + Reality server (sing-box TUN `vless0`; no Surfshark location; DNS upstreams `1.1.1.1`/`8.8.8.8` through the tunnel)
- `direct`

`/usr/local/sbin/rpi-vpn-mode` performs the switch, waits up to 100 seconds for health, and automatically restores the previous mode if a VPN mode fails. Direct is an explicit emergency fail-open choice: it never rolls back to a broken VPN merely because an external reachability probe fails.

`rpi-vpn-watchdog.service` owns connection lifecycle. It:

1. Requires `eth0` to have `192.168.31.82`.
2. Removes stale protocols and rules.
3. Resolves and pins a direct route to the VPN endpoint; IKEv2 cycles through a persistent pool of public IPs for the selected location.
4. Starts the selected protocol.
5. Installs the appropriate table-220 route, NAT, MSS clamp, and DNS mode.
6. Checks tunnel ICMP, HTTPS, and DNS every 30 seconds and requires three consecutive failures before teardown.
7. Captures diagnostics, rotates IKEv2 endpoints, and reconnects with exponential backoff capped at 30 seconds; IKE initiation is bounded to 15 seconds.

### Policy routing

Main route: `default via 192.168.31.1 dev eth0`.

Policy table `220` carries the selected VPN path and always includes an unreachable fallback. In active IKEv2 mode, the default uses the IKEv2 virtual source address on `eth0`; WireGuard uses `wg0`; OpenVPN uses `tun0`; Direct uses the router on `eth0`.

Important marks and rule priorities:

- `0x495241` (`IRA`) at priority 75: Iranian destinations use the main/ISP table.
- `0x525049` (`RPI`) at priority 80: other LAN Internet traffic uses table 220.
- Local subnets `192.168.31.0/24` and `192.168.10.0/24` are forced to the main table at priorities 100 and 110.
- VPN endpoint host routes stay in the main table so a tunnel never routes into itself.
- The catch-all table-220 rule routes the Pi's own non-bypassed traffic through the selected mode.

### nftables

Persistent rules are in the `inet rpi_vpn_gateway` table loaded through `nftables.service`. The table provides:

- Ethernet DNS redirection to local dnsmasq.
- Input restrictions so DHCP/DNS are not served through emergency Wi-Fi or IPsec inbound traffic; IPsec guards match every nonzero active XFRM reqid instead of assuming a fixed value.
- Iran/non-Iran packet marking.
- A default-drop forwarding chain with explicit return-traffic rules.
- Protocol-specific, bidirectional MSS clamping on forwarded TCP handshakes: IKEv2 `1310`, WireGuard `1240`, and OpenVPN TCP `1200`.
- Protocol-specific SNAT/masquerade.
- Inline packet/byte counters on the important forward, drop, MSS, return, SNAT, and masquerade paths.
- Interval set `iran_ipv4` for smart routing.

The Iran set is generated from `https://ftp.ripe.net/pub/stats/ripencc/delegated-ripencc-latest`. The updater validates minimum record, address, and prefix counts before atomically replacing the cached nft commands. The cache survives network outages and is reloaded at boot. The daily timer has a randomized delay.

## 8. Services and timers

All of the following were enabled and healthy at last verification unless marked as on-demand:

| Unit | Responsibility |
| --- | --- |
| `rpi-vpn-network.service` | Creates/reasserts persistent static Ethernet before the gateway stack starts. |
| `rpi-vpn-gateway.service` | Arms fail-closed nftables forwarding and enables IPv4 forwarding. |
| `rpi-vpn-watchdog.service` | Multi-protocol connection supervisor and automatic reconnect. |
| `rpi-vpn-openvpn.service` | On-demand OpenVPN TCP process started only in that mode. |
| `rpi-vpn-vless.service` | On-demand sing-box VLESS Reality client (`/usr/local/bin/sing-box`) started only in `vless` mode. |
| `rpi-vpn-lan.service` | Ethernet-only dnsmasq DHCP/DNS. |
| `rpi-vpn-iran-routes.service` | Validates, caches, and applies RIPE Iranian IPv4 ranges. |
| `rpi-vpn-iran-routes.timer` | Daily persistent Iran-range refresh. |
| `rpi-vpn-diagnostics.service` | Captures bounded diagnostics atomically. |
| `rpi-vpn-diagnostics.timer` | Diagnostics every six hours with a randomized delay. |
| `rpi-vpn-rps.service` | Conservative receive packet steering and network tuning. |
| `rpi-vpn-dashboard.service` | Fastify API, WebSocket feed, and static React UI. |
| `rpi-vpn-mdns.service` | Publishes `pi.local` as `192.168.31.82` through Avahi. |

Base services also required: `NetworkManager.service`, `nftables.service`, `strongswan.service`, and `avahi-daemon.service`.

Resource limits keep the appliance lightweight: watchdog/OpenVPN 64 MiB, LAN DNS/DHCP 48 MiB, dashboard 128 MiB, and bounded task counts.

## 9. Dashboard architecture

URL: `http://pi.local:9090/`

The dashboard is LAN-only, English-only, and follows the device's light/dark setting. Since 2026-10-22 the frontend is three dependency-free files (`index.html`, `app.css`, `app.js`) with no build step; their source is `rpi-vpn/dashboard/public/` in the git repo and they are served as-is. The old React/Vite bundle and its `~/Documents/...` source tree are retired. A small Fastify backend owns the routes, security hooks, static files, error handling, and HTTP server; the `ws` package handles WebSocket upgrades. WebSockets push status and logs every five seconds (one shared status run per 4 s for all clients); the page falls back to HTTP polling and shows Live/Offline by data freshness.

UI structure: connection state (Protected / Temporarily direct / Connecting / Unstable …) with public IP, tunnel IP, latency and uptime; one route list grouped as personal server (VLESS), Surfshark (IKEv2, OpenVPN TCP, WireGuard) and Direct, where tapping a route opens a single confirm sheet (Surfshark routes pick their location there); progress banner for switches and for a running failover search; Iran smart routing; Pi resources; network throughput; filterable activity log. For IKEv2 the location sheet lists the failover servers in order with each server's latest isolated test result, a per-server Test button and Test all. The backend runs as unprivileged user/group `rpi-vpn-ui`; its only privileged operations pass through a tightly scoped sudo command.

Runtime web dependencies are intentionally limited to `fastify`, `@fastify/static`, and `ws`. The runtime lockfile is deployed with the application and audited separately from development tooling.

Measured on the Pi after warm-up, this change reduced dashboard-process RSS from **91,264 KiB to 69,280 KiB** (about 24%) and runtime `node_modules` from **44 MiB to 23 MiB** (about 48%). These are point-in-time measurements; live RSS varies with connections and activity.

Installed runtime:

- `/opt/rpi-vpn-dashboard/server.mjs`
- `/opt/rpi-vpn-dashboard/public/`
- `/opt/rpi-vpn-dashboard/package.json`
- `/opt/rpi-vpn-dashboard/package-lock.json`
- systemd unit: `/etc/systemd/system/rpi-vpn-dashboard.service`
- environment: `/etc/rpi-vpn/dashboard.env`
- sudo policy: `/etc/sudoers.d/rpi-vpn-dashboard`
- privileged action bridge: `/usr/local/libexec/rpi-vpn/dashboard-action`

API surface:

| Method/path | Purpose |
| --- | --- |
| `GET /healthz` | Unauthenticated process health check. |
| `GET /api/status` | Mode, tunnel, public IP, Pi resources, routing, and traffic counters. |
| `GET /api/countries` | Installed Surfshark location catalog and protocol support. |
| `GET /api/health` | IKEv2 failover order, latest isolated test result per server, last-good server, and running failover-search progress. |
| `GET /api/logs?limit=80` | Bounded VPN/routing/failover journal events (ANSI colour stripped). |
| `POST /api/actions/mode` | Transactional protocol/direct-mode switch. |
| `POST /api/actions/restart` | Restart and revalidate current mode. |
| `POST /api/actions/country` | Transactional active-protocol server switch. |
| `POST /api/actions/apply` | Protocol and server switched together (server ignored for `vless`/`direct`). |
| `POST /api/actions/test` | Tests one IKEv2 server in the isolated namespace (`ike-probe` + `ike-netns-test`) without touching the live tunnel or the selection; records and returns the verdict. Runs as a transient `rpi-vpn-server-test-*` unit because the dashboard's sandbox (inherited through sudo) makes the namespace test impossible. A test that cannot run returns an error instead of a verdict. |
| `POST /api/actions/smart-routing` | Enable/disable Iran bypass. |
| `POST /api/actions/password` | Validate and atomically replace the Basic Auth password. |
| `WS /ws` | Authenticated live status and log stream. |

Password rules are 12–72 ASCII characters: letters, numbers, or `! @ % + _ = . / -`. A successful change updates the in-memory password immediately, closes existing authenticated WebSockets, and prompts the browser to authenticate again. Validation/backend errors are displayed inside the password dialog.

The dashboard must never become a dependency of the network layer.

## 10. File map

### Configuration and state on the Pi

- `/etc/rpi-vpn/mode` — persistent desired mode.
- `/etc/rpi-vpn/dnsmasq.conf` — DHCP/DNS configuration.
- `/etc/rpi-vpn/smart-routing-enabled` — presence means Iran bypass is enabled.
- `/etc/rpi-vpn/profiles/` — server catalog, OpenVPN profiles, selections, endpoint caches, and credentials.
- `/etc/swanctl/conf.d/20-surfshark-ikev2.conf` — IKEv2 configuration.
- `/etc/wireguard/wg0.conf` — generated WireGuard configuration.
- `/etc/nftables.conf` and included gateway rules — persistent firewall/NAT/marking.
- `/etc/sysctl.d/70-rpi-vpn-performance.conf` — conservative network tuning.
- `/run/rpi-vpn/` — volatile mode, state, endpoint, DNS, and active-profile data.
- `/var/lib/rpi-vpn/iran-ipv4.nft` — validated Iran-set cache.
- `/var/lib/rpi-vpn/iran-ipv4.meta` — prefix count, timestamp, and source.
- `/var/lib/rpi-vpn/last-diagnostics.txt` — most recent bounded diagnostic capture.
- `/var/lib/rpi-vpn/resolv.direct` — direct/ISP resolver baseline.
- `/var/lib/rpi-vpn/ikev2-endpoints` — selected IKEv2 hostname and rotating pool of learned public endpoints.
- `/var/lib/rpi-vpn/server-health.tsv` — latest isolated test per IKEv2 server (`HOST VERDICT IP KB/s EPOCH`), written by `record-server-health` from the failover search and dashboard tests; seeded once from the 2026-10-14 scan (`rpi-vpn/etc/server-health.seed.tsv`).
- `/var/lib/rpi-vpn/backups/2026-10-21-vless-mode/`, `/var/lib/rpi-vpn/backups/2026-10-22-dashboard-redesign/` — pre-change copies of replaced scripts and dashboard files.
- `/var/lib/rpi-vpn/dnsmasq.leases` — active DHCP leases.
- `/usr/local/libexec/rpi-vpn/` — privileged implementation helpers.
- `/usr/local/libexec/rpi-vpn/network-static` — creates and activates persistent `rpi-vpn-eth0`.
- `/usr/local/libexec/rpi-vpn/network-dhcp-rollback` — explicit emergency return to router DHCP.
- `/usr/local/libexec/rpi-vpn/wait-ethernet-address` — bounded boot wait used by dependent services.
- `/usr/local/sbin/rpi-vpn-mode` — safe mode switch with rollback.
- `/usr/local/sbin/rpi-vpn-profile` — list/select Surfshark profiles.
- `/usr/local/sbin/rpi-vpn-vless` — import a `vless://` Reality link into `/etc/rpi-vpn/profiles/vless/` (`sing-box.json`, `selected`, `server`).
- `/usr/local/bin/sing-box` — sing-box binary (linux-arm64 release) used by `rpi-vpn-vless.service`.
- `/home/pi/.local/bin/codex` — owner-installed Codex CLI.
- `/usr/local/bin/codex` — system PATH symlink to the owner-installed CLI for SSH App Server sessions.
- `/home/pi/.codex/` — Codex state and account authentication; protect `auth.json` as a credential.
- `/home/pi/.ssh/authorized_keys` — includes the dedicated public key for the owner's Mac alias `raspberry-pi-vpn`.
- `/etc/systemd/system/rpi-vpn-*.service` and `.timer` — service definitions.
- `/var/lib/rpi-vpn/backups/2026-08-04-dhcp-recovery/` — pre-repair networking/service backups.
- `/var/lib/rpi-vpn/backups/2026-08-04-symmetric-mss-fix/` — pre-fix gateway helper and persistent nftables backups.
- `/var/lib/rpi-vpn/backups/2026-08-19-armenia-ikev2/` — pre-switch Austria IKEv2 selection/configuration and profile-selector backup.
- `/var/lib/rpi-vpn/backups/2026-09-15-reconnect-direct-ui-fix/` — pre-fix watchdog, mode/profile helpers, service unit, dashboard action/UI, and IKEv2 configuration.
- `/var/lib/rpi-vpn/backups/2026-09-19-fast-auto-reconnect/` — watchdog backup before reducing reconnect latency and adding HTTPS health checks.
- `/var/lib/rpi-vpn/backups/2026-09-19-home-recovery/home-pi-from-lost-found.tar` — root-only archive of recovered inode 37 before restoring `/home/pi`.
- `/var/lib/rpi-vpn/backups/2026-09-20-0031-minimal-audit-fixes/` — pre-fix nftables, gateway helper, dashboard action, and handbook copies.
- `/home/pi/Desktop/RASPBERRY-PI-VPN-SYSTEM.md` — operator/AI handoff copy of this handbook.
- `/var/lib/rpi-vpn/RASPBERRY-PI-VPN-SYSTEM.md` — additional root-only handoff copy.

### Canonical development source on the owner's Mac

```text
~/dev/personal/pigod   (git)
```

Everything installed on the Pi has its source in `rpi-vpn/`: `libexec/`, `sbin/`, `systemd/`, `etc/`, and `dashboard/` (`server.mjs` plus `public/index.html`, `app.css`, `app.js`). Dashboard changes are deployed by copying those files; there is no build step. The older `~/Documents/Codex/2026-08-02/lk/work/rpi-vpn-dashboard` React tree is obsolete and must not be rebuilt over the deployed files.

## 11. Safe operations

### Read-only status

```bash
sudo /usr/local/sbin/rpi-vpn-mode status
sudo /usr/local/libexec/rpi-vpn/dashboard-action status
systemctl status rpi-vpn-watchdog.service rpi-vpn-lan.service rpi-vpn-dashboard.service
systemctl status rpi-vpn-network.service
nmcli -g GENERAL.CONNECTION device show eth0
ip -br -4 address
ip -4 route
ip -4 rule
ip -4 route show table 220
sudo nft list table inet rpi_vpn_gateway
curl -fsS http://192.168.31.82:9090/healthz
vcgencmd get_throttled
```

### Logs and diagnostics

```bash
journalctl -u rpi-vpn-watchdog.service -u rpi-vpn-openvpn.service -u rpi-vpn-iran-routes.service -n 200 --no-pager
journalctl -u rpi-vpn-dashboard.service -n 100 --no-pager
sudo /usr/local/libexec/rpi-vpn/diagnostics manual
sudo less /var/lib/rpi-vpn/last-diagnostics.txt
```

### Change mode or restart

```bash
sudo /usr/local/sbin/rpi-vpn-mode ikev2
sudo /usr/local/sbin/rpi-vpn-mode wireguard
sudo /usr/local/sbin/rpi-vpn-mode openvpn-tcp
sudo /usr/local/sbin/rpi-vpn-mode vless
sudo /usr/local/sbin/rpi-vpn-mode direct
sudo /usr/local/sbin/rpi-vpn-mode "$(sudo cat /etc/rpi-vpn/mode)"
```

Use `rpi-vpn-mode`; do not manually start/stop tunnel daemons for normal switching. It supplies health checks and rollback.

### List/select Surfshark locations

```bash
sudo /usr/local/sbin/rpi-vpn-profile ikev2 list SEARCH
sudo /usr/local/sbin/rpi-vpn-profile wireguard list SEARCH
sudo /usr/local/sbin/rpi-vpn-profile openvpn-tcp list SEARCH
sudo /usr/local/sbin/rpi-vpn-profile ikev2 select HOST.prod.surfshark.com
```

After a CLI profile selection, reapply the corresponding mode and verify health. The dashboard country action is safer because it backs up and rolls back all affected selections/configurations.

### Personal VLESS server

```bash
sudo /usr/local/sbin/rpi-vpn-vless import "$(cat /tmp/vless.url)"   # then delete /tmp/vless.url
sudo /usr/local/sbin/rpi-vpn-vless show
```

Only `type=tcp` + `security=reality` links are accepted. VLESS has no automatic failover search: after three failed reconnects the LAN gets temporary Direct and the server is retried every 3 minutes, as for WireGuard/OpenVPN.

### Smart Routing

```bash
sudo /usr/local/libexec/rpi-vpn/update-iran-routes update
sudo /usr/local/libexec/rpi-vpn/update-iran-routes load
systemctl status rpi-vpn-iran-routes.timer
```

The dashboard action bridge supports `smart on` and `smart off`; direct invocation requires root. Do not hand-edit thousands of nft set elements.

## 12. Verification after any networking change

At minimum verify:

1. SSH still works through `pi.local` and `192.168.31.82`.
2. `eth0` still owns `192.168.31.82/24` and has a 100 Mb/s link.
3. All enabled `rpi-vpn-*` services/timers are healthy.
4. Desired mode, active mode, and state agree.
5. Table 220 has one usable default plus the unreachable fallback.
6. The VPN endpoint has a main-table host route.
7. `net.ipv4.ip_forward = 1`.
8. dnsmasq listens on Ethernet; a test client receives Pi gateway and DNS.
9. A normal external site such as Google loads in VPN and Direct modes.
10. An Iran-only destination such as `time.ir` loads while VPN mode and Smart Routing are enabled.
11. Public IP changes as expected between VPN and Direct modes.
12. Dashboard health and authenticated API work on port 9090.
13. `vcgencmd get_throttled` is recorded; do not misdiagnose power instability as a VPN bug.

## 13. Build and deployment workflow

Build on the owner's Mac; do not install compilers or the full source tree on the Pi.

```bash
cd /Users/matin/Documents/Codex/2026-08-02/lk/work/rpi-vpn-dashboard
npm run build:pi
npm run build
tar -C deploy -czf ../rpi-vpn-dashboard-deploy.tar.gz .
```

Transfer with the existing helper, supplying the SSH password only through a temporary environment variable (never commit it or add it to this handbook):

```bash
PI_SSH_PASSWORD='OWNER_SUPPLIED_PASSWORD' expect ../pi_scp.exp \
  ../rpi-vpn-dashboard-deploy.tar.gz /tmp/rpi-vpn-dashboard-deploy.tar.gz
```

On the Pi, stage the release in a new directory, run `npm ci --omit=dev --ignore-scripts` from the deployed runtime lockfile, then atomically swap it into `/opt/rpi-vpn-dashboard`. Start it and verify `/healthz`, the authenticated API, WebSocket upgrade, and journal logs before deleting the previous release. Do not alter networking services during a dashboard-only deployment.

After every deployment or system change:

1. Update this handbook and add a Change log entry.
2. Copy it to `/home/pi/Desktop/RASPBERRY-PI-VPN-SYSTEM.md` and `/var/lib/rpi-vpn/RASPBERRY-PI-VPN-SYSTEM.md`.
3. Set owner `pi:pi` and mode `0600` on the Desktop copy, and `root:root` with mode `0600` on the `/var/lib` copy.
4. Compare SHA-256 hashes of the Mac source and Pi copy.

## 14. Recovery and safety rules

- Do not disable or reconfigure router DHCP, Pi DHCP, Ethernet addressing, nftables, and routing in one combined step.
- Normal operation requires router DHCP disabled and Pi DHCP enabled. If emergency recovery enables router DHCP, disable Pi DHCP first or isolate the Pi to avoid competing offers.
- Before a change that may interrupt SSH, create an automatic timed rollback and confirm emergency Wi-Fi management first.
- Keep `wlan0` management-only unless the owner explicitly changes the architecture.
- Preserve `/var/lib/rpi-vpn/resolv.direct`; the watchdog needs it to recover Direct DNS.
- Preserve the unreachable default in table 220; it is the fail-closed safety net.
- Do not route a VPN endpoint through its own tunnel.
- Do not expose port 9090 to the Internet.
- Do not expose `codex app-server` or SSH directly to the public Internet; use the authenticated SSH connection from the desktop app and a trusted VPN/mesh network if off-LAN access is needed.
- Back up secret configs with mode `0600`, make atomic replacements, and delete temporary copies after verification.
- Do not replace the watchdog with dashboard logic; the gateway must survive dashboard failure.
- For a VPN outage, inspect state/logs and use `rpi-vpn-mode` so rollback remains available.
- For a dashboard outage, restart only `rpi-vpn-dashboard.service`; the network should continue normally.
- If power instability, filesystem errors, unexplained resets, or throttling appear, address the PSU/cable before aggressive software changes.
- If the Pi is unavailable and router DHCP must be restored, enable router DHCP, use `/usr/local/libexec/rpi-vpn/network-dhcp-rollback` locally on the Pi when access returns, and do not leave both DHCP servers active.

## 15. Known limitations and deferred work

- Undervoltage and throttling recurred throughout the maintenance session, with readings alternating between `0xd0000` and `0xd0005`; power instability can make the gateway unavailable and corrupt the SD-card filesystem again.
- The root filesystem suffered confirmed ext4 metadata corruption: fsck disconnected inode 37 (the `pi` home) and several other directories, then moved them to `/lost+found`. `/home/pi` was restored from `/lost+found/#37` on 2026-09-19, but continuing undervoltage leaves recurrence and further SD-card damage possible.
- Emergency Wi-Fi is not currently configured because the previous runtime-only profile did not survive reboot; its password is required to recreate it safely.
- The gateway is intentionally IPv4-only; IPv6/AAAA is suppressed rather than tunneled.
- Dashboard authentication is LAN-only HTTP Basic Auth, not hashed session authentication. This is acceptable only while access remains on the trusted LAN with no port-forward.
- WireGuard depends on UDP reachability and may be less reliable on the current ISP/network; IKEv2 is the preferred VPN mode and OpenVPN TCP is the restricted-network fallback.
- The dashboard displays bounded live logs but does not yet offer every originally proposed diagnostic/update control.
- VLESS mode needs the `sing-box` binary installed on the Pi; Debian does not package it, so it is copied from the official SagerNet release.
- `/api/status` public-IP detection depends on `api.ipify.org` and may retain a 30-second cache during transient outages.
- The old `:8080` URL does not redirect; use `:9090`.
- Linux SSH hosts are controlled through a connected macOS/Windows ChatGPT desktop app; the Pi itself cannot act as the mobile Remote desktop host. The desktop host must remain online and able to reach the Pi.

## 16. Change log

| Date | Change | Verification |
| --- | --- | --- |
| 2026-08-02 | Assessed Raspberry Pi; installed and configured IKEv2 with persistent supervision and DNS handling. | IKEv2 established and health checked. |
| 2026-08-02 | Made `eth0` the static, required gateway interface at `192.168.31.82`; retained Wi-Fi for emergency management only. | Ethernet address, route, and emergency NetworkManager profile verified. |
| 2026-08-02 | Added fail-closed nftables forwarding/NAT, Pi DHCP/DNS, policy table 220, recovery diagnostics, RPS/tuning, and systemd persistence. | Services enabled/active; IPv4 forwarding and client gateway behavior verified. |
| 2026-08-02 | Added IKEv2, WireGuard, OpenVPN TCP, and Direct one-click modes plus Surfshark country selection with rollback. | Mode supervisor and installed profile selections verified. |
| 2026-08-02 | Added RIPE-backed Iranian IPv4 bypass with persistent daily refresh. | Smart Routing enabled; 1,736 prefixes loaded; Google and `time.ir` tested in VPN/Direct workflows. |
| 2026-08-02 | Deployed the lightweight English dark dashboard with monitoring/logs on `pi.local:9090` and password-change support. | Dashboard service active; `/healthz` and password endpoint verified. |
| 2026-08-02 | Fixed password-dialog feedback so validation/backend errors appear inside the modal instead of behind its overlay. | Frontend and Pi production builds passed; endpoint behavior rechecked after deployment. |
| 2026-08-02 | Created this maintained system handbook and Desktop handoff copy. | Source/Desktop SHA-256 hashes matched. |
| 2026-08-02 | Removed NestJS, reflect-metadata, and RxJS from the dashboard runtime; moved all HTTP/API/auth/static behavior directly to Fastify and updated `@fastify/static` to the patched 10.1.2 release. | Type-check, both builds, HTTP/auth/validation/WebSocket smoke tests, runtime audit, and Pi deployment checks passed. |
| 2026-08-04 | Repaired the post-reboot DHCP outage: replaced the vanished runtime Ethernet profile with persistent `rpi-vpn-eth0`, added boot-time network enforcement and bounded address waits, made dnsmasq bind dynamically, disabled the competing Xiaomi DHCP server, and renewed the Mac lease through the Pi. | Controlled cold boot passed; `.82/24` and static `.1` uplink restored automatically; LAN service had zero restarts; all gateway/dashboard/mDNS services active; Mac received gateway/DNS/server `.82`; Google and `time.ir` returned HTTP 200 through active IKEv2 Smart Routing. |
| 2026-08-04 | Installed tcpdump for bounded diagnostics and added symmetric return-path MSS clamping to the live IKEv2 rules and persistent gateway helper; the helper also carries matching return clamps for WireGuard and OpenVPN TCP. | Phone-to-X capture showed new SYN-ACK MSS rewritten from `1460` to `1310`, new client packets capped at IP length `1350`, successful bidirectional application traffic, and zero capture drops. Temporary full-packet capture deleted after verification. |
| 2026-08-19 | Replaced the unresponsive Austria IKEv2 endpoint with Armenia/Yerevan, pinned a reachable public endpoint, and hardened profile selection to reject private/link-local DNS answers. | IKEv2 SA and child tunnel established to `am-evn.prod.surfshark.com` at `92.62.120.101`; gateway health connected, encrypted packet counters increasing, VPN DNS active, public egress `92.62.120.102`, and Google HTTP 204 succeeded. |
| 2026-09-16 | Hardened recovery and dashboard state: require three consecutive health failures, probe multiple targets, learn and rotate IKEv2 endpoint IPs, make Direct independent of Surfshark/external health rollback, synchronize the selected server in the UI, and invalidate public-IP cache after mode/server changes. | Build and focused lint passed; sandbox permissions and endpoint cursor verified after controlled restart; Armenia reconnected with a four-IP pool; owner selected Belgium and then Direct through the panel; Direct remained connected with no SA/XFRM state, used ISP route/DNS, returned HTTP 204, and reported ZiTEL Iran IP `46.34.171.198`. |
| 2026-09-19 | Diagnosed the missing `/home/pi` as ext4 metadata corruption, not an intentional deletion. fsck had reconnected the complete `pi` home as `/lost+found/#37`; made a root-only tar backup and restored inode 37 to `/home/pi`. | All 23 recovered files read successfully; SSH enters `/home/pi`; Desktop handbook is present; VPN remained Direct/connected. Repeated undervoltage remains the likely hardware trigger, although a failing SD card cannot be excluded. |
| 2026-09-19 | Fixed slow/ineffective automatic VPN recovery observed when manual Reconnect succeeded: capped retry backoff at 30 seconds, reduced IKE initiation timeout to 15 seconds, added bounded HTTPS health checking, and bounded DNS lookups. | Shell syntax passed; installed/source SHA-256 matched; live ICMP/HTTPS probe passed; controlled restart returned to Direct/connected without changing mode. |
| 2026-09-19 | Installed official Codex CLI `0.155.1` for Linux ARM64, authenticated the `pi` user with the owner's ChatGPT account using device authorization, and configured key-only SSH access from the owner's Mac via alias `raspberry-pi-vpn`. | `codex login status` reports ChatGPT; a read-only `codex exec` returned `RASPBERRY_CODEX_OK`; batch SSH finds Codex in `/usr/local/bin`; VPN remained IKEv2/connected. |
| 2026-09-20 | Removed the stale fixed IPsec `reqid 1` assumption from persistent DNS/mark guards, corrected dashboard lease counting to use `/var/lib/rpi-vpn/dnsmasq.leases`, and added inline nftables counters to existing forward/NAT paths and all runtime modes. | Backups and staged diffs verified; `sh -n`, `nft -c`, and `systemd-analyze verify` passed; live rules were replaced atomically without a restart; dashboard reported 7/7 valid leases; SSH sessions, IKEv2 SA/CHILD_SA with reqid 2, endpoint route, table 220 fail-closed fallback, dnsmasq, and dashboard remained healthy. |
| 2026-10-14 | Migrated to new hardware: Raspberry Pi 3 Model B, hostname `papi`, admin user `parastou` (key-only SSH, passwordless sudo). The old Pi 3B+ was retired after repeated undervoltage-induced ext4 corruption. Telegram fan bot now runs as `parastou` with `/etc/fan-telegram-bot.env` and state in `/var/lib/fan-telegram-bot`. Desktop, VNC, Bluetooth, CUPS and NFS disabled; default target `multi-user`; journald volatile (RAM, 48 MB). | Cutover verified: `.82` static on eth0, router DHCP disabled, LAN leases from the Pi, IKEv2 + smart routing (32 popular Iranian sites resolved and routed direct). |
| 2026-10-14 | dnsmasq: `use-stale-cache=86400`, `cache-size=10000`, `all-servers` (was `strict-order`). | Uncached lookups 400–700 ms → ~30 ms; cached ~2 ms. |
| 2026-10-14 | `rp_filter` set to 0 on all interfaces. Loose mode dropped every direct-path reply (fwmark 0x495241: DoH, IKE probes) while table 220 held only its fail-closed `unreachable` default, which broke reconnects after any outage. | `TcpExtIPReversePathFilter` stopped increasing during reconnects; IKEv2 reconnect 8–9 s. |
| 2026-10-14 | New watchdog: 5 s receive-counter health with active probe only when idle (two failures → recovery); 2 s `ike-probe` IKE_SA_INIT filter drops blackholed endpoints; data must flow before forwarding is armed; on failure the LAN gets temporary Direct while `rpi-vpn-failover-search.service` verifies the selected server then `/etc/rpi-vpn/fallback-locations` in an isolated netns (`ike-netns-test`); retries every 3 min; desired mode is never rewritten. `rpi-vpn-mode` sets `/run/rpi-vpn/strict-selection` (5 min max) so requested switches are not replaced by failover. `resolve-doh-a` supports `RPI_VPN_DIRECT=1`. Source of truth: `~/dev/personal/pigod` on the owner's Mac (git). | Simulated blackhole of the live endpoint: detected +15 s, temporary Direct +37 s, reconnected to a verified Albania endpoint +80 s. |
| 2026-10-21 | Added `vless` mode for the owner's VLESS + Reality server `riven` (`5.61.28.229:443`): `rpi-vpn-vless` importer, `rpi-vpn-vless.service` (sing-box TUN `vless0`, no auto-route), watchdog/NAT/DNS (`config-runtime-dns public`)/mode-switch support, dashboard API and a VLESS protocol card patched into the deployed UI bundle (`assets/index-vless1.js`). | Deployed to papi with sing-box 1.14.3 (release SHA-256 verified); backups in `/var/lib/rpi-vpn/backups/2026-10-21-vless-mode/`. `rpi-vpn-mode vless` connected in 10 s; table 220 default `dev vless0`, endpoint rule 70 to main; LAN client egress via riven, 18/18 HTTPS requests OK, ~7.3 Mbit/s download, fresh DNS lookups through the tunnel OK, `time.ir` still direct; dashboard serves `index-vless1.js` and status reports `Personal server / riven`. sing-box logs occasional 15 s outbound timeouts (about 6 in the first 2 minutes). |
| 2026-10-22 | Dashboard rebuilt from scratch as dependency-free HTML/CSS/JS (source in the repo): single route list with one confirm sheet per change, temporary-failover and failover-search visibility, live progress for switches, phone layout, light/dark. New IKEv2 server health: `record-server-health`, `server-health.tsv` (seeded from the 2026-10-14 scan), failover search records every result, `GET /api/health`, `POST /api/actions/test`. Status adds `activeMode` and per-protocol selections; latency is now HTTP request-to-first-byte over the active path (ping returned 0 through VLESS); logs strip ANSI so sing-box lines are text; WebSocket clients share one status run; sing-box runs with `--disable-color` from its next restart. | Mock-tested at desktop and 375 px widths in light and dark (no horizontal overflow); on papi: dashboard active with 0 restarts, `/healthz` OK, other paths still 401 without auth, health returns 13 failover servers and 142 results, latency 799 ms on VLESS, real isolated test of `al-tia` → WORKS 346 KB/s in 11 s while VLESS stayed connected and all probe namespace/rules were removed. |
| 2026-10-22 | Fixed panel server tests always reporting "Handshake failed": `ProtectSystem=strict` of `rpi-vpn-dashboard.service` is inherited through sudo, so `ike-netns-test` could not create its lock, `/run/netns` or `/etc/netns` and exited without a verdict, which was recorded as IKE_FAILED. `dashboard-action test` now runs the test via `systemd-run` (like the failover search) and treats a missing verdict as an error. Separately observed: IKEv2 to Albania switched from the panel connected at 00:36, stopped carrying data at 00:39, and all 8 Albania IPs ignored IKE from the Pi until about 01:00 (path filtering, not a gateway fault). | Reproduced inside the dashboard's exact sandbox: Albania IKE_FAILED before, WORKS 334 KB/s after; invalid hostnames rejected; no leftover units or namespaces. Re-tested all 13 failover servers: 7 work (Albania 394 KB/s), London's failure earlier was real (no reply on UDP 4500). |
