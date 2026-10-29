# pigod

A Raspberry Pi that is the home router's VPN brain. Every device on the LAN gets its address from the Pi and goes through the VPN, except Iranian destinations, which go straight to the ISP. If the tunnel breaks, the Pi notices within seconds, keeps the household online, and finds a working server on its own.

It is built for a filtered network (Iran, Irancell TD-LTE): tunnels are verified with real traffic before anyone is moved onto them, blocked servers are found in an isolated network namespace, and nothing leaks around the VPN, IPv6 included.

## What it does

- **Six routes, switchable from a dashboard:**
  - **RePath:** the owner's own protocol, multipath UDP + Reality.
  - **VLESS + Reality:** to a personal server (sing-box).
  - **Surfshark:** IKEv2, OpenVPN TCP and WireGuard, with 185 locations.
  - **Direct.**
- **Iran smart routing:** about 1,700 Iranian IPv4 ranges from RIPE NCC, refreshed daily, bypass the tunnel for LAN devices and for the Pi itself.
- **Transactional switches:** a new choice only takes over once it carries traffic; if it fails, the previous one is restored automatically.
- **Self-healing:**
  - **Health checks** every 5 s: the receive counter, plus an active HTTPS probe at least every 30 s.
  - **IKEv2:** on failure the household gets temporary Direct while the selected server and a failover list are tested end to end, each in its own network namespace. The first working server is connected.
  - **Other routes:** retried with backoff; after three failures, temporary Direct while retrying every 3 minutes.
- **Fail closed:** forwarding stays off until the rules exist. If the agent stops, LAN traffic is blocked instead of leaking.
- **Whole-LAN gateway:** DHCP and DNS for the LAN. DNS follows the active route and strips AAAA answers. The Pi announces itself as the preferred IPv6 router so client IPv6 is refused (falling back to IPv4 through the VPN) instead of bypassing it.
- **Dashboard:** LAN only, phone friendly, light/dark, live (SSE). It shows state, public IP, latency, the route list with location search, a failover list with isolated per-server tests, smart routing, Pi health (including under-voltage), throughput, active devices, an activity log, and a password change form.
- **Fan bot:** PWM fan on a temperature curve, a Telegram remote, and CEnT-S@HOME seat alerts.

## Architecture

One Go binary, cross-compiled on the Mac, with no runtime on the Pi besides the system packages.

```text
pigod agent   root      tunnels, nftables + policy routing, DNS upstreams, health, failover,
                        Iran list, metrics, control API on /run/pigod/agent.sock
pigod web     sandboxed dashboard on :9090; talks only to the agent socket; PBKDF2 Basic auth
pigod ctl     root      command-line client of the same API
pigod-repath  child     RePath client on a TUN device, built from ../RePath/core
sing-box      child     VLESS + Reality client on a TUN device
dnsmasq       service   DHCP, DNS, IPv6 router advertisements (LAN only)
fanbot.py     service   fan + Telegram + seat alerts (gpiozero)
```

Routing in short: LAN Internet traffic is marked and sent to table 220, which holds the active path plus an `unreachable` fail-closed default. Iranian destinations and tunnel server addresses carry a "direct" mark and use the main table. A new tunnel is first probed through its own table (221), so the current path keeps working during the attempt. [HANDBOOK.md](HANDBOOK.md) has the full rule set, file layout, timings and the reasoning behind each choice.

## Repository layout

| Path | What |
| --- | --- |
| `cmd/pigod` | entry point (`agent`, `web`, `ctl`, `version`) |
| `internal/agent` | supervisor, failover search, isolated server test (`netns-test.sh`), Iran list, metrics, API |
| `internal/gateway` | nftables table, ip rules, table 220/221, DNS upstreams |
| `internal/tunnel` | IKEv2 (strongSwan), WireGuard, OpenVPN, VLESS (sing-box), RePath |
| `internal/netx` | direct-path dialer, pinned DNS-over-HTTPS, IKE_SA_INIT probe, tunnel probes |
| `internal/web` | dashboard server and the embedded, dependency-free UI (`static/`) |
| `internal/config` | site config, owner state, secrets, `vless://` and `repath://` parsing |
| `internal/ctl` | API client and CLI |
| `repath/` | separate module: `pigod-repath`, linked against the RePath core checkout |
| `fanbot/` | fan control and Telegram bot |
| `deploy/` | `deploy.sh`, `install.sh`, `import-secrets.sh`, `network.sh`, systemd units, system config, `site.json` |
| `legacy/` | the previous shell + Node system, kept for reference only |

## Deploying

Requirements on the Mac: Go 1.24+, the RePath checkout at `../RePath`, and SSH access to the Pi (`pi@192.168.1.82`).

```bash
deploy/deploy.sh pi                      # build linux/arm64, install, restart services
WITH_VENDOR=1 deploy/deploy.sh pi        # also ship sing-box and build pigod-repath
deploy/import-secrets.sh BACKUP_DIR pi [vless-url-file]   # one-time credential import
```

Site settings (addresses, router, ISP DNS, DHCP, IPv6 router advertisements, failover order) live in `deploy/site.json`. Every deploy restarts the agent, which drops the house internet for a few seconds.

On the Pi:

```bash
sudo pigod ctl status
sudo pigod ctl mode repath               # repath | vless | ikev2 [host] | openvpn-tcp [host] | wireguard [host] | direct
sudo pigod ctl test cz-prg.prod.surfshark.com
sudo pigod ctl logs 100
```

## Secrets

None are in this repository. On the Pi they live root-only under `/etc/pigod/secrets/` (Surfshark, VLESS, RePath), in `/etc/pigod/fanbot.env` (Telegram), and as a password hash in `/var/lib/pigod-web/auth.json`. `secrets/`, `backups/` and `deploy/vendor/` are git-ignored.

## Status

Running on a Raspberry Pi 3B+ (Debian 13) as the gateway of the whole home LAN since 2026-10-29. RePath, VLESS, IKEv2 and Direct work. On this ISP, OpenVPN TCP is blocked by DPI and WireGuard gets no handshake replies. IPv6 is wired for RePath, but the Irancell modem does not route IPv6 to the LAN. See the known limitations in [HANDBOOK.md](HANDBOOK.md).
