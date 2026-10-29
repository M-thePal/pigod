package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"pigod/internal/config"
	"pigod/internal/gateway"
	"pigod/internal/netx"
	"pigod/internal/sysx"
)

// Metrics are sampled in the background so API calls never block on probes.
type Metrics struct {
	CPU        float64  `json:"cpu_percent"`
	Load       string   `json:"load"`
	MemUsedMB  int      `json:"mem_used_mb"`
	MemTotalMB int      `json:"mem_total_mb"`
	TempC      float64  `json:"temp_c"`
	Throttled  string   `json:"throttled"`
	UptimeSec  int64    `json:"uptime_sec"`
	DiskPct    int      `json:"disk_percent"`
	LanRx      float64  `json:"lan_rx_bps"`
	LanTx      float64  `json:"lan_tx_bps"`
	TunRx      float64  `json:"tun_rx_bps"`
	TunTx      float64  `json:"tun_tx_bps"`
	LatencyMS  int      `json:"latency_ms"`
	PublicIP   string   `json:"public_ip"`
	Clients    []Client `json:"clients"`
	Dropped    uint64   `json:"dropped_packets"`
	SampledAt  int64    `json:"sampled_at"`
}

type Client struct {
	IP  string `json:"ip"`
	MAC string `json:"mac"`
}

type metricsState struct {
	mu      sync.Mutex
	m       Metrics
	ipAt    time.Time
	cpuPrev [2]uint64
	ctrPrev map[string][2]uint64
	ctrAt   time.Time
}

func (ms *metricsState) invalidateIP() {
	ms.mu.Lock()
	ms.ipAt = time.Time{}
	ms.mu.Unlock()
}

func (a *Agent) Metrics() Metrics {
	a.metrics.mu.Lock()
	defer a.metrics.mu.Unlock()
	return a.metrics.m
}

func (a *Agent) sampler(ctx context.Context) {
	n := 0
	for {
		a.sample(ctx, n)
		n++
		if !sysx.Sleep(ctx, 5*time.Second) {
			return
		}
	}
}

func (a *Agent) sample(ctx context.Context, n int) {
	ms := &a.metrics
	var m Metrics
	ms.mu.Lock()
	m = ms.m
	ms.mu.Unlock()

	// CPU from /proc/stat deltas.
	if f := strings.Fields(firstLine("/proc/stat")); len(f) > 4 {
		var total, idle uint64
		for i, v := range f[1:] {
			x, _ := strconv.ParseUint(v, 10, 64)
			total += x
			if i == 3 || i == 4 {
				idle += x
			}
		}
		if p := ms.cpuPrev; p[0] > 0 && total > p[0] {
			m.CPU = 100 * (1 - float64(idle-p[1])/float64(total-p[0]))
		}
		ms.cpuPrev = [2]uint64{total, idle}
	}
	if f := strings.Fields(sysx.ReadTrim("/proc/loadavg")); len(f) >= 3 {
		m.Load = strings.Join(f[:3], " ")
	}
	mem := map[string]int{}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Fields(l)
			if len(f) >= 2 {
				v, _ := strconv.Atoi(f[1])
				mem[strings.TrimSuffix(f[0], ":")] = v / 1024
			}
		}
	}
	m.MemTotalMB, m.MemUsedMB = mem["MemTotal"], mem["MemTotal"]-mem["MemAvailable"]
	if t, ok := sysx.ReadUint("/sys/class/thermal/thermal_zone0/temp"); ok {
		m.TempC = float64(t) / 1000
	}
	if f := strings.Fields(sysx.ReadTrim("/proc/uptime")); len(f) > 0 {
		up, _ := strconv.ParseFloat(f[0], 64)
		m.UptimeSec = int64(up)
	}

	// Throughput on the LAN interface and the tunnel.
	rt := a.Runtime()
	now := time.Now()
	ctr := map[string][2]uint64{}
	for _, dev := range []string{a.cfg.Iface, rt.Dev} {
		if dev == "" {
			continue
		}
		rx, _ := sysx.ReadUint("/sys/class/net/" + dev + "/statistics/rx_bytes")
		tx, _ := sysx.ReadUint("/sys/class/net/" + dev + "/statistics/tx_bytes")
		ctr[dev] = [2]uint64{rx, tx}
	}
	if dt := now.Sub(ms.ctrAt).Seconds(); dt > 0 && ms.ctrPrev != nil {
		rate := func(dev string, i int) float64 {
			c, p := ctr[dev], ms.ctrPrev[dev]
			if dev == "" || c[i] < p[i] || p[i] == 0 {
				return 0
			}
			return float64(c[i]-p[i]) * 8 / dt
		}
		m.LanRx, m.LanTx = rate(a.cfg.Iface, 0), rate(a.cfg.Iface, 1)
		m.TunRx, m.TunTx = rate(rt.Dev, 0), rate(rt.Dev, 1)
	}
	ms.ctrPrev, ms.ctrAt = ctr, now

	if n%3 == 0 { // every 15 s
		m.LatencyMS = a.latency(ctx, rt)
		m.Dropped, _ = gateway.Counter("dropped")
	}
	if n%6 == 0 { // every 30 s
		m.Clients = clients()
		m.DiskPct = diskPercent()
	}
	if n%12 == 0 {
		if out, err := sysx.Run(ctx, 5*time.Second, "vcgencmd", "get_throttled"); err == nil {
			m.Throttled = strings.TrimPrefix(out, "throttled=")
		}
	}
	ms.mu.Lock()
	stale, refreshIP := ms.ipAt.IsZero(), time.Since(ms.ipAt) > 2*time.Minute
	ms.mu.Unlock()
	if stale {
		m.PublicIP = ""
	}
	if refreshIP && (rt.Phase == PhaseConnected || rt.Phase == PhaseTempDirect) {
		if ip, err := publicIP(ctx); err == nil {
			m.PublicIP = ip
			ms.mu.Lock()
			ms.ipAt = time.Now()
			ms.mu.Unlock()
		}
	}
	m.SampledAt = now.Unix()
	ms.mu.Lock()
	ms.m = m
	ms.mu.Unlock()
}

// latency is the HTTPS time to first byte over the path the LAN uses now.
func (a *Agent) latency(ctx context.Context, rt Runtime) int {
	a.mu.Lock()
	t := a.tun
	a.mu.Unlock()
	mark, source := 0, ""
	if t != nil {
		mark, source = probeMark(t), t.Source()
	}
	d, err := netx.Probe(ctx, mark, source)
	if err != nil {
		return 0
	}
	return int(d.Milliseconds())
}

func publicIP(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for _, u := range []string{"https://api.ipify.org", "https://ifconfig.me/ip"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		req.Header.Set("User-Agent", "curl/8")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
		resp.Body.Close()
		if ip := strings.TrimSpace(string(b)); resp.StatusCode == 200 && len(ip) >= 7 && len(ip) <= 15 {
			return ip, nil
		}
	}
	return "", fmt.Errorf("public IP unavailable")
}

func clients() []Client {
	macs := map[string]string{}
	if out, err := sysx.Run(context.Background(), 5*time.Second, "ip", "-4", "neigh"); err == nil {
		for _, l := range strings.Split(out, "\n") {
			f := strings.Fields(l)
			for i := 0; i+1 < len(f); i++ {
				if f[i] == "lladdr" {
					macs[f[0]] = f[i+1]
				}
			}
		}
	}
	var out []Client
	for _, ip := range gateway.Clients() {
		out = append(out, Client{IP: ip, MAC: macs[ip]})
	}
	return out
}

func diskPercent() int {
	out, err := sysx.Run(context.Background(), 5*time.Second, "df", "--output=pcent", "/")
	if err != nil {
		return 0
	}
	f := strings.Fields(out)
	v, _ := strconv.Atoi(strings.TrimSuffix(f[len(f)-1], "%"))
	return v
}

func firstLine(path string) string {
	b, _ := os.ReadFile(path)
	s := string(b)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// diagnose captures a bounded snapshot after failures (at most once a minute).
func (a *Agent) diagnose(reason string) {
	a.mu.Lock()
	if time.Since(a.lastDiag) < time.Minute {
		a.mu.Unlock()
		return
	}
	a.lastDiag = time.Now()
	a.mu.Unlock()
	go func() {
		var b strings.Builder
		fmt.Fprintf(&b, "pigod diagnostics %s reason=%s\n", time.Now().Format(time.RFC3339), reason)
		rt := a.Runtime()
		fmt.Fprintf(&b, "runtime: %+v\n", rt)
		for _, c := range [][]string{
			{"ip", "-br", "-4", "address"},
			{"ip", "-4", "rule"},
			{"ip", "-4", "route", "show", "table", "main"},
			{"ip", "-4", "route", "show", "table", "220"},
			{"ip", "-4", "route", "show", "table", "221"},
			{"swanctl", "--list-sas"},
			{"wg", "show"},
			{"nft", "list", "chain", "inet", "pigod", "forward"},
			{"nft", "list", "chain", "inet", "pigod", "lan_out"},
			{"vcgencmd", "get_throttled"},
		} {
			out, err := sysx.Run(context.Background(), 10*time.Second, c[0], c[1:]...)
			fmt.Fprintf(&b, "\n$ %s\n%s\n", strings.Join(c, " "), out)
			if err != nil {
				fmt.Fprintf(&b, "(error: %v)\n", err)
			}
		}
		s := b.String()
		if len(s) > 64*1024 {
			s = s[:64*1024]
		}
		_ = sysx.WriteFile(config.DiagnosticFile, []byte(s), 0o600)
	}()
}
