// Package tunnel starts and stops the individual VPN protocols. Each
// implementation only brings its tunnel up; routing, NAT and DNS are the
// gateway's job, and health/failover are the agent's.
package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"pigod/internal/config"
	"pigod/internal/sysx"
)

// Tunnel is one running protocol instance.
type Tunnel interface {
	// Dev is the interface carrying the tunnel ("" for IKEv2, which uses XFRM on the LAN iface).
	Dev() string
	// Source is the address probes must bind to (IKEv2 virtual IP), or "".
	Source() string
	// RxBytes is a monotonically increasing receive counter.
	RxBytes() (uint64, bool)
	// Alive is a cheap liveness check (process running, SA established...).
	Alive() bool
	Stop()
}

// StopAll removes every protocol that may be left over (startup, mode change).
func StopAll() {
	sysx.Try("swanctl", "--terminate", "--ike", "surfshark", "--force", "--timeout", "3")
	for _, p := range []*proc{openvpnProc, singboxProc, repathProc} {
		p.stop()
	}
	sysx.Try("ip", "link", "del", "wg0")
	sysx.Try("ip", "link", "del", "tun0")
	sysx.Try("ip", "link", "del", "vless0")
	sysx.Try("ip", "link", "del", "repath0")
}

func counter(dev string) (uint64, bool) {
	return sysx.ReadUint("/sys/class/net/" + dev + "/statistics/rx_bytes")
}

func linkExists(dev string) bool {
	_, err := os.Stat("/sys/class/net/" + dev)
	return err == nil
}

func waitLink(ctx context.Context, dev string, p *proc, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if linkExists(dev) {
			return nil
		}
		if p != nil && !p.running() {
			return fmt.Errorf("%s exited: %s", p.name, p.lastLines())
		}
		if !sysx.Sleep(ctx, 500*time.Millisecond) {
			return ctx.Err()
		}
	}
	return fmt.Errorf("%s did not appear within %s", dev, limit)
}

// ---- child processes (openvpn, sing-box) ----

type proc struct {
	name string
	mu   sync.Mutex
	cmd  *exec.Cmd
	done chan struct{}
	tail []string
}

var (
	openvpnProc = &proc{name: "openvpn"}
	singboxProc = &proc{name: "sing-box"}
	repathProc  = &proc{name: "repath"}
	ansi        = regexp.MustCompile(`\x1b\[[0-9;]*m`)
)

func (p *proc) start(args ...string) error {
	p.stop()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM, Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	p.mu.Lock()
	p.cmd, p.done, p.tail = cmd, done, nil
	p.mu.Unlock()
	go p.pump(out)
	go func() { _ = cmd.Wait(); close(done) }()
	return nil
}

func (p *proc) pump(r io.Reader) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(ansi.ReplaceAllString(sc.Text(), ""))
		if line == "" {
			continue
		}
		slog.Info(line, "proc", p.name)
		p.mu.Lock()
		p.tail = append(p.tail, line)
		if len(p.tail) > 5 {
			p.tail = p.tail[1:]
		}
		p.mu.Unlock()
	}
}

func (p *proc) running() bool {
	p.mu.Lock()
	done := p.done
	p.mu.Unlock()
	if done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

func (p *proc) lastLines() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.tail, " | ")
}

func (p *proc) stop() {
	p.mu.Lock()
	cmd, done := p.cmd, p.done
	p.cmd, p.done = nil, nil
	p.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
}

// ---- IKEv2 (strongSwan) ----

type IKEv2 struct{ vip string }

func (t *IKEv2) Dev() string    { return "" }
func (t *IKEv2) Source() string { return t.vip }

func (t *IKEv2) RxBytes() (uint64, bool) {
	out, err := sysx.Run(context.Background(), 5*time.Second, "swanctl", "--list-sas", "--ike", "surfshark", "--raw")
	if err != nil {
		return 0, false
	}
	m := regexp.MustCompile(`bytes-in=(\d+)`).FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	var v uint64
	fmt.Sscan(m[1], &v)
	return v, true
}

func (t *IKEv2) Alive() bool {
	out, err := sysx.Run(context.Background(), 5*time.Second, "swanctl", "--list-sas", "--ike", "surfshark")
	return err == nil && strings.Contains(out, "ESTABLISHED") && strings.Contains(out, "INSTALLED")
}

func (t *IKEv2) Stop() {
	sysx.Try("swanctl", "--terminate", "--ike", "surfshark", "--force", "--timeout", "3")
}

// WriteSwanctl renders the strongSwan connection for host at endpoint ip.
// localAddr pins IKE to the LAN interface (never the emergency Wi-Fi).
func WriteSwanctl(path, localAddr, host, ip, caFile string, s *config.Surfshark) error {
	conf := fmt.Sprintf(`# Managed by pigod. Loading this file never initiates a tunnel.
connections {
    surfshark {
        version = 2
        local_addrs = %s
        remote_addrs = %s
        vips = 0.0.0.0
        mobike = no
        fragmentation = yes
        dpd_delay = 30s
        keyingtries = 1
        unique = replace
        proposals = default
        local {
            auth = eap-mschapv2
            eap_id = %s
        }
        remote {
            auth = pubkey
            id = %s
            cacerts = %s
        }
        children {
            surfshark-ipv4 {
                mode = tunnel
                local_ts = dynamic
                remote_ts = 0.0.0.0/0
                esp_proposals = default
                start_action = none
                close_action = none
                dpd_action = restart
            }
        }
    }
}
secrets {
    eap-surfshark {
        id = %s
        secret = "%s"
    }
}
`, localAddr, ip, s.EAPID, host, caFile, s.EAPID, strings.ReplaceAll(s.EAPSecret, `"`, `\"`))
	return sysx.WriteFile(path, []byte(conf), 0o600)
}

// StartIKEv2 initiates the SA (bounded to 15 s) and returns once the virtual
// IP is installed. The caller has already pinned the endpoint route.
func StartIKEv2(ctx context.Context, lanAddr, host, ip string, s *config.Surfshark) (*IKEv2, error) {
	sysx.Try("swanctl", "--terminate", "--ike", "surfshark", "--force", "--timeout", "3")
	if err := WriteSwanctl(config.SwanctlConf, lanAddr, host, ip, filepath.Base(config.IKEv2CAFile), s); err != nil {
		return nil, err
	}
	if _, err := sysx.Run(ctx, 20*time.Second, "swanctl", "--load-all", "--noprompt"); err != nil {
		return nil, err
	}
	if _, err := sysx.Run(ctx, 25*time.Second, "swanctl", "--initiate", "--child", "surfshark-ipv4", "--timeout", "15"); err != nil {
		return nil, fmt.Errorf("IKE initiate to %s failed: %w", ip, err)
	}
	t := &IKEv2{}
	if !t.Alive() {
		t.Stop()
		return nil, fmt.Errorf("SA to %s not established", ip)
	}
	out, _ := sysx.Run(ctx, 5*time.Second, "ip", "-4", "route", "show", "table", "220", "default")
	f := strings.Fields(out)
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "src" {
			t.vip = f[i+1]
		}
	}
	if t.vip == "" {
		t.Stop()
		return nil, fmt.Errorf("SA to %s up but no virtual IP route", ip)
	}
	return t, nil
}

// ---- WireGuard ----

type WireGuard struct{}

func (WireGuard) Dev() string             { return "wg0" }
func (WireGuard) Source() string          { return "" }
func (WireGuard) RxBytes() (uint64, bool) { return counter("wg0") }
func (WireGuard) Stop()                   { sysx.Try("ip", "link", "del", "wg0") }
func (WireGuard) Alive() bool {
	out, err := sysx.Run(context.Background(), 5*time.Second, "wg", "show", "wg0", "latest-handshakes")
	if err != nil {
		return false
	}
	f := strings.Fields(out)
	return len(f) >= 2 && f[1] != "0"
}

func StartWireGuard(ctx context.Context, ip, peerKey string, s *config.Surfshark) (*WireGuard, error) {
	sysx.Try("ip", "link", "del", "wg0")
	if s.WireGuardPrivateKey == "" || peerKey == "" {
		return nil, fmt.Errorf("wireguard key missing")
	}
	key := filepath.Join(config.RunDir, "wg.key")
	if err := sysx.WriteFile(key, []byte(s.WireGuardPrivateKey+"\n"), 0o600); err != nil {
		return nil, err
	}
	defer os.Remove(key)
	steps := [][]string{
		{"ip", "link", "add", "wg0", "type", "wireguard"},
		{"wg", "set", "wg0", "private-key", key, "peer", peerKey, "endpoint", ip + ":51820", "allowed-ips", "0.0.0.0/0", "persistent-keepalive", "25"},
		{"ip", "address", "add", s.WireGuardAddress, "dev", "wg0"},
		{"ip", "link", "set", "wg0", "mtu", "1280", "up"},
	}
	for _, st := range steps {
		if _, err := sysx.Run(ctx, 10*time.Second, st[0], st[1:]...); err != nil {
			sysx.Try("ip", "link", "del", "wg0")
			return nil, err
		}
	}
	return &WireGuard{}, nil
}

// ---- OpenVPN TCP ----

type OpenVPN struct{}

func (OpenVPN) Dev() string             { return "tun0" }
func (OpenVPN) Source() string          { return "" }
func (OpenVPN) RxBytes() (uint64, bool) { return counter("tun0") }
func (OpenVPN) Alive() bool             { return openvpnProc.running() && linkExists("tun0") }
func (OpenVPN) Stop()                   { openvpnProc.stop() }

var remoteLine = regexp.MustCompile(`(?m)^remote\s+\S+\s+(\d+).*$`)

func StartOpenVPN(ctx context.Context, host, ip string, s *config.Surfshark) (*OpenVPN, error) {
	openvpnProc.stop()
	profile, err := os.ReadFile(filepath.Join(config.OpenVPNDir, host+"_tcp.ovpn"))
	if err != nil {
		return nil, fmt.Errorf("no OpenVPN profile for %s", host)
	}
	conf := remoteLine.ReplaceAllString(string(profile), "remote "+ip+" $1")
	conf = regexp.MustCompile(`(?m)^(remote-random|auth-user-pass|dev|dev-type)\b.*$`).ReplaceAllString(conf, "")
	auth := filepath.Join(config.RunDir, "openvpn.auth")
	if err := sysx.WriteFile(auth, []byte(s.OpenVPNUser+"\n"+s.OpenVPNPassword+"\n"), 0o600); err != nil {
		return nil, err
	}
	conf += fmt.Sprintf("\nauth-user-pass %s\nauth-nocache\nroute-nopull\npull-filter ignore redirect-gateway\npull-filter ignore dhcp-option\ndev tun0\ndev-type tun\nscript-security 1\nconnect-retry-max 1\nverb 2\n", auth)
	path := filepath.Join(config.RunDir, "openvpn.conf")
	if err := sysx.WriteFile(path, []byte(conf), 0o600); err != nil {
		return nil, err
	}
	if err := openvpnProc.start("openvpn", "--config", path); err != nil {
		return nil, err
	}
	if err := waitLink(ctx, "tun0", openvpnProc, 40*time.Second); err != nil {
		openvpnProc.stop()
		return nil, err
	}
	// The link exists before the address is pushed; wait for it.
	for i := 0; i < 30; i++ {
		out, _ := sysx.Run(ctx, 3*time.Second, "ip", "-4", "-br", "address", "show", "dev", "tun0")
		if strings.Contains(out, "/") {
			return &OpenVPN{}, nil
		}
		if !sysx.Sleep(ctx, time.Second) {
			break
		}
	}
	openvpnProc.stop()
	return nil, fmt.Errorf("tun0 got no address")
}

// ---- VLESS + Reality (sing-box) ----

type VLESS struct{}

func (VLESS) Dev() string             { return "vless0" }
func (VLESS) Source() string          { return "" }
func (VLESS) RxBytes() (uint64, bool) { return counter("vless0") }
func (VLESS) Alive() bool             { return singboxProc.running() && linkExists("vless0") }
func (VLESS) Stop()                   { singboxProc.stop() }

// SingBoxConfig renders a TUN-only client: no auto-route, the gateway owns routing.
func SingBoxConfig(v *config.VLESS, serverIP, outIface string) ([]byte, error) {
	fp := v.FP
	if fp == "" {
		fp = "chrome"
	}
	cfg := map[string]any{
		"log": map[string]any{"level": "warn", "timestamp": false},
		"inbounds": []any{map[string]any{
			"type": "tun", "tag": "tun-in", "interface_name": "vless0",
			"address": []string{"172.19.0.1/30"}, "mtu": 1400,
			"auto_route": false, "strict_route": false, "stack": "mixed",
		}},
		"outbounds": []any{map[string]any{
			"type": "vless", "tag": "proxy", "server": serverIP, "server_port": v.Port,
			"uuid": v.UUID, "flow": v.Flow, "packet_encoding": "xudp",
			"tls": map[string]any{
				"enabled": true, "server_name": v.SNI,
				"utls":    map[string]any{"enabled": true, "fingerprint": fp},
				"reality": map[string]any{"enabled": true, "public_key": v.PublicKey, "short_id": v.ShortID},
			},
		}},
		"route": map[string]any{"final": "proxy", "default_interface": outIface},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

func StartVLESS(ctx context.Context, v *config.VLESS, serverIP, outIface string) (*VLESS, error) {
	singboxProc.stop()
	b, err := SingBoxConfig(v, serverIP, outIface)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(config.RunDir, "sing-box.json")
	if err := sysx.WriteFile(path, b, 0o600); err != nil {
		return nil, err
	}
	if err := singboxProc.start("/usr/local/bin/sing-box", "run", "--disable-color", "-c", path); err != nil {
		return nil, err
	}
	if err := waitLink(ctx, "vless0", singboxProc, 15*time.Second); err != nil {
		singboxProc.stop()
		return nil, err
	}
	return &VLESS{}, nil
}

// ---- RePath (pigod-repath, built from the owner's RePath core) ----

type RePath struct{}

func (RePath) Dev() string             { return "repath0" }
func (RePath) Source() string          { return "" }
func (RePath) RxBytes() (uint64, bool) { return counter("repath0") }
func (RePath) Alive() bool             { return repathProc.running() && linkExists("repath0") }
func (RePath) Stop()                   { repathProc.stop() }

// StartRePath runs the client on repath0. The netstack terminates every
// connection itself; the address only gives the Pi's own probes a source.
func StartRePath(ctx context.Context, configFile string) (*RePath, error) {
	repathProc.stop()
	sysx.Try("ip", "link", "del", "repath0")
	if err := repathProc.start("/usr/local/bin/pigod-repath", configFile, "repath0"); err != nil {
		return nil, err
	}
	if err := waitLink(ctx, "repath0", repathProc, 15*time.Second); err != nil {
		repathProc.stop()
		return nil, err
	}
	for _, st := range [][]string{
		{"ip", "address", "replace", "10.111.0.2/30", "dev", "repath0"},
		{"ip", "link", "set", "repath0", "up"},
	} {
		if _, err := sysx.Run(ctx, 5*time.Second, st[0], st[1:]...); err != nil {
			repathProc.stop()
			return nil, err
		}
	}
	return &RePath{}, nil
}
