// Package gateway owns the kernel side of the router: the nftables table
// "inet pigod", the policy-routing rules, table 220 and the dnsmasq upstreams.
//
// Routing model (IPv4 only):
//
//	rule  60  fwmark PRO            lookup 221    (probes of a tunnel not yet in use)
//	rule  70  to <tunnel endpoint>  lookup main   (a tunnel never routes into itself)
//	rule  75  fwmark IRA            lookup main   (Iranian destinations, direct sockets)
//	rule  80  fwmark RPI            lookup 220    (LAN Internet traffic)
//	rule  90  lookup main suppress_prefixlength 0 (connected/host routes: LAN, tunnel subnets)
//	rule 100+ to <local nets>       lookup main
//	rule 220  lookup 220                          (the Pi's own traffic)
//	table 220: the active path + "unreachable default metric 32767" (fail closed)
package gateway

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"text/template"
	"time"

	"pigod/internal/config"
	"pigod/internal/netx"
	"pigod/internal/sysx"
)

const (
	Table      = "220"
	ProbeTable = "221"
)

type Gateway struct {
	cfg *config.Config
}

func New(cfg *config.Config) *Gateway { return &Gateway{cfg: cfg} }

var baseTmpl = template.Must(template.New("nft").Parse(`
table inet pigod
delete table inet pigod
table inet pigod {
	set iran {
		type ipv4_addr
		flags interval
		auto-merge
	}
	set local {
		type ipv4_addr
		flags interval
		elements = { {{.Locals}} }
	}
	# Tunnel servers: kept on the ISP path for LAN clients too (SSH to the
	# server, a client's own VPN app), the same way as Iranian destinations.
	set endpoints {
		type ipv4_addr
	}
	# IPv6 addresses the Pi itself may reach (the RePath server).
	set repath6 {
		type ipv6_addr
	}
	# LAN clients that used the gateway recently (dashboard client list).
	set clients {
		type ipv4_addr
		flags dynamic, timeout
		timeout 10m
	}

	chain dns_redirect {
		type nat hook prerouting priority dstnat; policy accept;
		iifname { {{.CIfs}} } ip saddr { {{.CNets}} } fib daddr type != local udp dport 53 counter redirect to :53
		iifname { {{.CIfs}} } ip saddr { {{.CNets}} } fib daddr type != local tcp dport 53 counter redirect to :53
	}

	chain input_guard {
		type filter hook input priority -10; policy accept;
		iifname != { {{.CIfs}}, "lo" } udp dport { 53, 67 } drop
		iifname != { {{.CIfs}}, "lo" } tcp dport 53 drop
		ipsec in reqid != 0 udp dport 53 drop
		ipsec in reqid != 0 tcp dport 53 drop
	}

	chain mark_pre {
		type filter hook prerouting priority mangle; policy accept;
		ipsec in reqid != 0 meta mark set 0
		iifname { {{.CIfs}} } ip saddr { {{.CNets}} } ip daddr @iran meta mark set {{.IRA}}
		iifname { {{.CIfs}} } ip saddr { {{.CNets}} } ip daddr @endpoints meta mark set {{.IRA}}
		iifname { {{.CIfs}} } ip saddr { {{.CNets}} } ip daddr != @local meta mark 0 meta mark set {{.RPI}}
	}

	# The Pi's own IPv6: link-local, multicast, replies and the RePath server only.
	chain out6 {
		type filter hook output priority filter; policy accept;
		meta nfproto != ipv6 accept
		oifname "lo" accept
		ip6 daddr { fe80::/10, ff00::/8 } accept
		ct state established,related accept
		ip6 daddr @repath6 accept
		counter reject comment "pi-ipv6-blocked"
	}

	chain mark_out {
		type route hook output priority mangle; policy accept;
		ip daddr @iran meta mark set {{.IRA}}
	}

	# Filled per mode by Up(); empty = nothing leaves through a tunnel.
	chain lan_out {
	}
	chain lan_return {
	}
	chain vpn_nat {
	}

	chain forward {
		type filter hook forward priority filter; policy drop;
		meta nfproto ipv6 counter reject with icmpx type admin-prohibited comment "ipv6-blocked"
		ct state invalid counter drop
		iifname { {{.CIfs}} } ip saddr { {{.CNets}} } ip daddr != @local update @clients { ip saddr }
		meta mark {{.IRA}} oifname "{{.If}}" tcp flags syn tcp option maxseg size set 1452
		meta mark {{.IRA}} oifname "{{.If}}" ct state new,established counter accept comment "iran-direct"
		iifname "{{.If}}" ip saddr @iran ip daddr { {{.CNets}} } ct state established,related counter accept
		iifname "{{.If}}" ip saddr @endpoints ip daddr { {{.CNets}} } ct state established,related counter accept
		ip daddr { {{.CNets}} } counter jump lan_return
		iifname { {{.CIfs}} } ip saddr { {{.CNets}} } ip daddr != @local counter jump lan_out
		counter comment "dropped"
	}

	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		# Iranian destinations leave directly: LAN clients and the Pi itself (whose
		# packets were rerouted after the source address was picked for a tunnel).
		meta mark {{.IRA}} oifname "{{.If}}" counter masquerade comment "iran-nat"
		counter jump vpn_nat
	}
}
`))

func (g *Gateway) vars() map[string]any {
	return map[string]any{
		"If":     g.cfg.Iface,
		"LAN":    g.cfg.LAN().String(),
		"Addr":   g.cfg.Address,
		"Locals": strings.Join(g.cfg.Locals(), ", "),
		"CNets":  strings.Join(g.cfg.ClientNets(), ", "),
		"CIfs":   quoteList(g.cfg.ClientIfaces()),
		"IRA":    fmt.Sprintf("0x%x", netx.MarkDirect),
		"RPI":    fmt.Sprintf("0x%x", netx.MarkVPN),
	}
}

func quoteList(list []string) string {
	q := make([]string, len(list))
	for i, s := range list {
		q[i] = `"` + s + `"`
	}
	return strings.Join(q, ", ")
}

func nft(script string) error {
	_, err := sysx.RunInput(context.Background(), 30*time.Second, []byte(script), "nft", "-f", "-")
	return err
}

// Install (re)creates the nftables table, the ip rules and the fail-closed
// table 220. Forwarding stays off until a mode is up.
func (g *Gateway) Install(iran []string) error {
	var b bytes.Buffer
	if err := baseTmpl.Execute(&b, g.vars()); err != nil {
		return err
	}
	if err := nft(b.String()); err != nil {
		return fmt.Errorf("load nft table: %w", err)
	}
	if err := g.SetIran(iran); err != nil {
		return err
	}
	g.ensureRules()
	g.blockForwarded6()
	g.FailClosed()
	return SetForwarding(true)
}

// blockForwarded6 sends every forwarded IPv6 packet to a "prohibit" route:
// the kernel answers with ICMPv6 (clients fall back to IPv4 through the VPN)
// and never redirects them to the ISP router.
func (g *Gateway) blockForwarded6() {
	out, _ := sysx.Run(context.Background(), 5*time.Second, "ip", "-6", "rule", "show", "priority", "100")
	if !strings.Contains(out, "lookup 230") {
		sysx.Try("ip", "-6", "rule", "del", "priority", "100")
		sysx.Try("ip", "-6", "rule", "add", "priority", "100", "iif", g.cfg.Iface, "lookup", "230")
	}
	sysx.Try("ip", "-6", "route", "replace", "prohibit", "default", "table", "230")
}

// SetRePath6 lets the Pi reach the RePath server's IPv6 addresses.
func (g *Gateway) SetRePath6(addrs []string) error {
	script := "flush set inet pigod repath6\n"
	if len(addrs) > 0 {
		script += "add element inet pigod repath6 { " + strings.Join(addrs, ", ") + " }\n"
	}
	return nft(script)
}

// SetIran replaces the Iranian prefix set (empty = smart routing off).
func (g *Gateway) SetIran(prefixes []string) error {
	var b strings.Builder
	b.WriteString("flush set inet pigod iran\n")
	for i := 0; i < len(prefixes); i += 500 {
		end := min(i+500, len(prefixes))
		fmt.Fprintf(&b, "add element inet pigod iran { %s }\n", strings.Join(prefixes[i:end], ", "))
	}
	return nft(b.String())
}

func (g *Gateway) ensureRules() {
	want := []struct{ prio, expr string }{
		{"60", fmt.Sprintf("fwmark 0x%x/0xffffff lookup %s", netx.MarkProbe, ProbeTable)},
		{"75", fmt.Sprintf("fwmark 0x%x/0xffffff lookup main", netx.MarkDirect)},
		{"80", fmt.Sprintf("fwmark 0x%x/0xffffff lookup %s", netx.MarkVPN, Table)},
	}
	// Everything in main except its default route: the Pi's replies to tunnel
	// subnets (e.g. sing-box's TUN stack) work even while table 220 is closed.
	want = append(want, struct{ prio, expr string }{"90", "lookup main suppress_prefixlength 0"})
	for i, n := range g.cfg.Locals() {
		want = append(want, struct{ prio, expr string }{fmt.Sprint(100 + i), "to " + n + " lookup main"})
	}
	want = append(want, struct{ prio, expr string }{"220", "lookup " + Table})
	for _, r := range want {
		out, _ := sysx.Run(context.Background(), 5*time.Second, "ip", "-4", "rule", "show", "priority", r.prio)
		if strings.Contains(out, r.expr) {
			continue
		}
		clearPriority(r.prio)
		args := append([]string{"-4", "rule", "add", "priority", r.prio}, strings.Fields(r.expr)...)
		if err := sysx.Must("ip", args...); err != nil {
			fmt.Fprintln(os.Stderr, "ip rule:", err)
		}
	}
}

func clearPriority(prio string) {
	for i := 0; i < 20; i++ {
		if sysx.Must("ip", "-4", "rule", "del", "priority", prio) != nil {
			return
		}
	}
}

// SetForwarding toggles net.ipv4.ip_forward.
func SetForwarding(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte(v), 0o644)
}

// FailClosed empties the per-mode chains and leaves only the unreachable
// default in table 220: LAN traffic marked for the VPN is dropped.
func (g *Gateway) FailClosed() {
	_ = nft("flush chain inet pigod lan_out\nflush chain inet pigod lan_return\nflush chain inet pigod vpn_nat\n")
	sysx.Try("ip", "-4", "route", "flush", "table", Table)
	sysx.Try("ip", "-4", "route", "add", "unreachable", "default", "metric", "32767", "table", Table)
}

// Teardown is FailClosed plus removal of the endpoint pin.
func (g *Gateway) Teardown() {
	g.FailClosed()
	g.ClearEndpoint()
}

var currentEndpoints []string

// PinEndpoint keeps traffic to the tunnel server(s) on the ISP path.
func (g *Gateway) PinEndpoint(ips ...string) error {
	g.ClearEndpoint()
	for _, ip := range ips {
		if err := sysx.Must("ip", "-4", "route", "replace", ip+"/32", "via", g.cfg.Router, "dev", g.cfg.Iface, "src", g.cfg.Address, "metric", "10"); err != nil {
			return err
		}
		if err := sysx.Must("ip", "-4", "rule", "add", "priority", "70", "to", ip+"/32", "lookup", "main"); err != nil {
			return err
		}
		currentEndpoints = append(currentEndpoints, ip)
	}
	if len(ips) > 0 {
		return nft("add element inet pigod endpoints { " + strings.Join(ips, ", ") + " }\n")
	}
	return nil
}

func (g *Gateway) ClearEndpoint() {
	clearPriority("70")
	for _, ip := range currentEndpoints {
		sysx.Try("ip", "-4", "route", "del", ip+"/32", "via", g.cfg.Router, "dev", g.cfg.Iface)
	}
	currentEndpoints = nil
	_ = nft("flush set inet pigod endpoints\n")
}

// RouteVia points table 220 at a tunnel device (Pi traffic only; the LAN
// follows once Up() adds the forward rules). Empty dev = the ISP router.
func (g *Gateway) RouteVia(dev string) error {
	var err error
	if dev == "" {
		err = sysx.Must("ip", "-4", "route", "replace", "default", "via", g.cfg.Router, "dev", g.cfg.Iface, "src", g.cfg.Address, "table", Table)
	} else {
		err = sysx.Must("ip", "-4", "route", "replace", "default", "dev", dev, "table", Table)
	}
	sysx.Try("ip", "-4", "route", "add", "unreachable", "default", "metric", "32767", "table", Table)
	return err
}

// MSS clamps that avoided the PMTU black holes measured on this ISP.
var mss = map[string]int{config.ModeIKEv2: 1310, config.ModeWireGuard: 1240, config.ModeOpenVPN: 1200}

// LooseRPF disables reverse-path filtering on a freshly created interface;
// systemd sets 2 on new links, which drops tunnel replies whenever table 220
// is still closed (the reverse lookup ignores marks).
func LooseRPF(dev string) {
	_ = os.WriteFile("/proc/sys/net/ipv4/conf/"+dev+"/rp_filter", []byte("0"), 0o644)
}

// SetProbeRoute points the probe table at a tunnel device ("" clears it).
func SetProbeRoute(dev string) {
	sysx.Try("ip", "-4", "route", "flush", "table", ProbeTable)
	if dev != "" {
		sysx.Try("ip", "-4", "route", "replace", "default", "dev", dev, "table", ProbeTable)
	}
}

// Up lets LAN traffic use the given path. dev is the tunnel interface
// (empty for IKEv2 and Direct); vip is the IKEv2 virtual IP.
func (g *Gateway) Up(mode, dev, vip string) error {
	v := g.vars()
	lan, ifn := "{ "+v["CNets"].(string)+" }", g.cfg.Iface
	locals := strings.Join(g.cfg.Locals(), ", ")
	rpi := v["RPI"].(string)
	var r []string
	add := func(chain, rule string) { r = append(r, "add rule inet pigod "+chain+" "+rule) }
	clamp := func(chain, match string) {
		if m, ok := mss[mode]; ok {
			add(chain, fmt.Sprintf("%s tcp flags syn counter tcp option maxseg size set %d", match, m))
		}
	}
	switch mode {
	case config.ModeIKEv2:
		if vip == "" {
			return fmt.Errorf("ikev2 needs a virtual IP")
		}
		out := fmt.Sprintf(`oifname "%s" meta mark %s`, ifn, rpi)
		ret := fmt.Sprintf(`iifname "%s" ipsec in reqid != 0 ct state established,related`, ifn)
		clamp("lan_out", out)
		add("lan_out", out+" ct state new,established counter accept")
		clamp("lan_return", ret)
		add("lan_return", ret+" counter accept")
		add("vpn_nat", fmt.Sprintf(`oifname "%s" meta mark %s ip saddr %s ip daddr != { %s } counter snat ip to %s`, ifn, rpi, lan, locals, vip))
	case config.ModeWireGuard, config.ModeOpenVPN, config.ModeVLESS, config.ModeRePath:
		out := fmt.Sprintf(`oifname "%s"`, dev)
		ret := fmt.Sprintf(`iifname "%s" ct state established,related`, dev)
		clamp("lan_out", out)
		add("lan_out", out+" ct state new,established counter accept")
		clamp("lan_return", ret)
		add("lan_return", ret+" counter accept")
		add("vpn_nat", fmt.Sprintf(`oifname "%s" ip saddr %s counter masquerade`, dev, lan))
	case config.ModeDirect:
		add("lan_out", fmt.Sprintf(`oifname "%s" ct state new,established counter accept`, ifn))
		add("lan_return", fmt.Sprintf(`iifname "%s" ct state established,related counter accept`, ifn))
		add("vpn_nat", fmt.Sprintf(`oifname "%s" ip saddr %s ip daddr != { %s } counter masquerade`, ifn, lan, locals))
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
	script := "flush chain inet pigod lan_out\nflush chain inet pigod lan_return\nflush chain inet pigod vpn_nat\n" + strings.Join(r, "\n") + "\n"
	if err := nft(script); err != nil {
		return err
	}
	return SetForwarding(true)
}

// ---- DNS upstreams ----

var (
	SurfsharkDNS = []string{"162.252.172.57", "149.154.159.92"}
	PublicDNS    = []string{"1.1.1.1", "8.8.8.8"}
)

// SetDNS publishes the dnsmasq upstreams and makes dnsmasq reload them
// (SIGHUP also clears its cache, so no stale answers survive a switch).
func (g *Gateway) SetDNS(servers []string) error {
	var b strings.Builder
	for _, s := range servers {
		fmt.Fprintf(&b, "server=%s\n", s)
	}
	cur, _ := os.ReadFile(config.DNSServersFile)
	if string(cur) == b.String() {
		return nil
	}
	if err := sysx.WriteFile(config.DNSServersFile, []byte(b.String()), 0o644); err != nil {
		return err
	}
	sysx.Try("systemctl", "kill", "--kill-whom=main", "--signal=HUP", "pigod-dns.service")
	return nil
}

func (g *Gateway) DirectDNS() []string { return g.cfg.DirectDNS }

// Counter reads the packet/byte counter of a commented rule (e.g. "dropped").
func Counter(comment string) (pkts, bytes uint64) {
	out, err := sysx.Run(context.Background(), 5*time.Second, "nft", "list", "chain", "inet", "pigod", "forward")
	if err != nil {
		return
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, `comment "`+comment+`"`) {
			continue
		}
		f := strings.Fields(line)
		for i := 0; i+1 < len(f); i++ {
			switch f[i] {
			case "packets":
				fmt.Sscan(f[i+1], &pkts)
			case "bytes":
				fmt.Sscan(f[i+1], &bytes)
			}
		}
	}
	return
}

// Clients lists LAN addresses that used the gateway in the last 10 minutes.
func Clients() []string {
	out, err := sysx.Run(context.Background(), 5*time.Second, "nft", "list", "set", "inet", "pigod", "clients")
	if err != nil {
		return nil
	}
	i := strings.Index(out, "elements = {")
	if i < 0 {
		return nil
	}
	body := out[i+len("elements = {"):]
	if j := strings.Index(body, "}"); j >= 0 {
		body = body[:j]
	}
	var ips []string
	for _, part := range strings.Split(body, ",") {
		f := strings.Fields(part)
		if len(f) > 0 {
			ips = append(ips, f[0])
		}
	}
	return ips
}
