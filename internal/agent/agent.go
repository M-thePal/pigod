// Package agent is the root daemon that keeps the gateway working: it owns
// the connection lifecycle, health checks, automatic failover, the Iran
// prefix set, metrics and the local control API. The dashboard is only a
// client of the API; the network never depends on it.
package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"pigod/internal/config"
	"pigod/internal/gateway"
	"pigod/internal/netx"
	"pigod/internal/sysx"
	"pigod/internal/tunnel"
)

const (
	tick          = 5 * time.Second // health check interval
	failLimit     = 2               // consecutive failed checks before reconnect
	retryInterval = 3 * time.Minute // temporary Direct hold between retries
	switchTimeout = 100 * time.Second
	strictWindow  = 5 * time.Minute
)

// Phases shown to the owner.
const (
	PhaseStarting   = "starting"
	PhaseWaitingLAN = "waiting-lan"
	PhaseConnecting = "connecting"
	PhaseConnected  = "connected"
	PhaseDegraded   = "degraded"
	PhaseTempDirect = "temporary-direct"
	PhaseStopped    = "stopped"
)

// Runtime is the live connection state.
type Runtime struct {
	Phase     string    `json:"phase"`
	Active    string    `json:"active_mode"`
	Host      string    `json:"host"`
	Endpoint  string    `json:"endpoint"`
	Dev       string    `json:"dev"`
	VIP       string    `json:"tunnel_ip"`
	Message   string    `json:"message"`
	LastError string    `json:"last_error"`
	Since     time.Time `json:"since"`

	connectedGen, failedGen uint64
}

type Agent struct {
	cfg *config.Config
	gw  *gateway.Gateway

	mu      sync.Mutex
	state   config.State
	rt      Runtime
	gen     uint64
	cancel  context.CancelFunc
	strict  time.Time
	tun     tunnel.Tunnel
	beat    time.Time
	applyMu sync.Mutex

	search   searchState
	testMu   sync.Mutex
	health   *healthStore
	iran     iranState
	metrics  metricsState
	lastDiag time.Time
}

func New(cfg *config.Config) *Agent {
	netx.DirectSource = cfg.Address
	return &Agent{cfg: cfg, gw: gateway.New(cfg), state: config.LoadState(), health: loadHealth()}
}

// Run blocks until ctx is cancelled, then tears everything down.
func (a *Agent) Run(ctx context.Context) error {
	if err := os.MkdirAll(config.RunDir, 0o750); err != nil {
		return err
	}
	_ = os.MkdirAll("/run/pigod-dns", 0o755)
	_ = os.Chmod("/run/pigod-dns", 0o755)
	_ = os.MkdirAll(config.StateDir, 0o700)
	tunnel.StopAll()
	a.loadIranCache()
	if err := a.gw.Install(a.iranPrefixes()); err != nil {
		return fmt.Errorf("install gateway: %w", err)
	}
	_ = a.gw.SetDNS(a.gw.DirectDNS())
	if r, err := config.LoadRePath(); err == nil {
		_ = a.gw.SetRePath6(r.IPv6())
	}
	a.setRuntime(func(r *Runtime) { r.Phase = PhaseStarting })

	api, err := a.serveAPI()
	if err != nil {
		return err
	}
	defer api.Close()
	go a.sampler(ctx)
	go a.iranLoop(ctx)
	go a.watchdog(ctx)
	sysx.Notify("READY=1")
	slog.Info("agent started", "mode", a.State().Mode, "lan", a.cfg.Address)

	for ctx.Err() == nil {
		a.mu.Lock()
		a.gen++
		gen := a.gen
		sctx, cancel := context.WithCancel(ctx)
		a.cancel = cancel
		a.mu.Unlock()
		a.session(sctx, gen)
		cancel()
	}

	sysx.Notify("STOPPING=1")
	a.teardown()
	_ = gateway.SetForwarding(false)
	a.setRuntime(func(r *Runtime) { r.Phase, r.Active = PhaseStopped, "" })
	slog.Info("agent stopped")
	return nil
}

// watchdog pings systemd only while the main loop is alive.
func (a *Agent) watchdog(ctx context.Context) {
	for sysx.Sleep(ctx, 15*time.Second) {
		a.mu.Lock()
		fresh := time.Since(a.beat) < 3*time.Minute
		a.mu.Unlock()
		if fresh {
			sysx.Notify("WATCHDOG=1")
		}
	}
}

func (a *Agent) heartbeat() {
	a.mu.Lock()
	a.beat = time.Now()
	a.mu.Unlock()
}

// kick ends the current session; Run starts a new one with the current state.
func (a *Agent) kick() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
	return a.gen
}

func (a *Agent) State() config.State {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

func (a *Agent) Runtime() Runtime {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rt
}

func (a *Agent) setRuntime(f func(*Runtime)) {
	a.mu.Lock()
	old := a.rt
	f(&a.rt)
	if old.Phase != a.rt.Phase || old.Active != a.rt.Active || old.Host != a.rt.Host {
		a.rt.Since = time.Now()
		slog.Info("state", "phase", a.rt.Phase, "active", a.rt.Active, "host", a.rt.Host, "endpoint", a.rt.Endpoint)
		a.metrics.invalidateIP()
	}
	a.mu.Unlock()
	sysx.Notify("STATUS=" + a.rt.Phase + " " + a.rt.Active)
}

func (a *Agent) strictMode() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return time.Now().Before(a.strict)
}

func (a *Agent) lanReady() bool {
	out, _ := sysx.Run(context.Background(), 5*time.Second, "ip", "-4", "-o", "address", "show", "dev", a.cfg.Iface)
	return strings.Contains(out, " "+a.cfg.Address+"/")
}

// teardown stops every tunnel and leaves the gateway fail-closed.
func (a *Agent) teardown() {
	a.mu.Lock()
	a.tun = nil
	a.mu.Unlock()
	tunnel.StopAll()
	gateway.SetProbeRoute("")
	a.gw.Teardown()
	_ = a.gw.SetDNS(a.gw.DirectDNS())
}

// ---- the connection session ----

func (a *Agent) session(ctx context.Context, gen uint64) {
	st := a.State()
	mode := st.Mode
	a.heartbeat()
	for !a.lanReady() {
		a.teardown()
		a.setRuntime(func(r *Runtime) {
			r.Phase, r.Active, r.Message = PhaseWaitingLAN, "", fmt.Sprintf("Waiting for %s on %s", a.cfg.Address, a.cfg.Iface)
		})
		a.heartbeat()
		if !sysx.Sleep(ctx, 10*time.Second) {
			return
		}
	}
	a.setRuntime(func(r *Runtime) {
		r.Phase, r.Active, r.Host, r.Message, r.LastError = PhaseConnecting, mode, st.Host(mode), "", ""
	})
	a.teardown()

	if mode == config.ModeDirect {
		if err := a.connectDirect(); err != nil {
			a.markFailed(gen, err)
		} else {
			a.markConnected(gen, mode, "", "")
		}
		for sysx.Sleep(ctx, tick) {
			a.heartbeat()
			if !a.lanReady() {
				return
			}
		}
		return
	}

	host := st.Host(mode)
	attempts, delay := 0, 10*time.Second
	for ctx.Err() == nil {
		a.heartbeat()
		err := a.connect(ctx, mode, host, "")
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			a.markConnected(gen, mode, host, "")
			attempts, delay = 0, 10*time.Second
			a.monitor(ctx, mode)
			if ctx.Err() != nil {
				return
			}
			a.diagnose("health-failure")
		} else {
			a.markFailed(gen, err)
			a.diagnose("connect-failed")
		}

		// A switch the owner asked for: only the chosen server; Apply decides rollback.
		if a.strictMode() {
			a.teardown()
			sysx.Sleep(ctx, 2*time.Second)
			continue
		}
		attempts++
		if mode == config.ModeIKEv2 {
			a.ikev2Recovery(ctx, gen, host)
			return
		}
		if attempts >= 3 {
			a.temporaryDirect(fmt.Sprintf("VPN unavailable; temporarily using Direct and retrying %s every 3 minutes.", label(mode)))
			a.holdDirect(ctx, retryInterval)
			continue
		}
		a.teardown()
		a.setRuntime(func(r *Runtime) { r.Phase = PhaseConnecting })
		sysx.Sleep(ctx, delay)
		delay = min(delay*2, 30*time.Second)
	}
}

func label(mode string) string {
	switch mode {
	case config.ModeIKEv2:
		return "IKEv2"
	case config.ModeWireGuard:
		return "WireGuard"
	case config.ModeOpenVPN:
		return "OpenVPN TCP"
	case config.ModeVLESS:
		return "the personal server"
	case config.ModeRePath:
		return "RePath"
	}
	return mode
}

func (a *Agent) markConnected(gen uint64, mode, host, msg string) {
	a.setRuntime(func(r *Runtime) {
		r.Phase, r.Active, r.Message, r.LastError = PhaseConnected, mode, msg, ""
		if host != "" || mode == config.ModeDirect {
			r.Host = host
		}
		if gen > r.connectedGen {
			r.connectedGen = gen
		}
	})
}

func (a *Agent) markFailed(gen uint64, err error) {
	slog.Warn("connect failed", "err", err)
	a.setRuntime(func(r *Runtime) {
		r.LastError = err.Error()
		if r.Phase != PhaseTempDirect {
			r.Phase = PhaseConnecting
		}
		if gen > r.failedGen {
			r.failedGen = gen
		}
	})
}

// monitor returns when the tunnel is considered dead (or ctx ends).
// Cheap while traffic flows: an active probe runs when nothing arrived, and
// at least every 30 s anyway, because keepalives and half-working paths keep
// the receive counter moving even when real connections stall.
func (a *Agent) monitor(ctx context.Context, mode string) {
	a.mu.Lock()
	t := a.tun
	a.mu.Unlock()
	if t == nil {
		return
	}
	last, _ := t.RxBytes()
	fails, n := 0, 0
	for sysx.Sleep(ctx, tick) {
		a.heartbeat()
		n++
		rx, ok := t.RxBytes()
		healthy := false
		if ok && rx > last && n%6 != 0 && fails == 0 {
			healthy = true
		} else if t.Alive() {
			_, err := netx.Probe(ctx, probeMark(t), t.Source())
			healthy = err == nil
		}
		last = rx
		if ctx.Err() != nil {
			return
		}
		if healthy {
			if fails > 0 {
				a.setRuntime(func(r *Runtime) { r.Phase = PhaseConnected })
			}
			fails = 0
			continue
		}
		fails++
		slog.Warn("health check failed", "mode", mode, "fails", fails)
		a.setRuntime(func(r *Runtime) { r.Phase = PhaseDegraded })
		if fails >= failLimit {
			return
		}
	}
}

func probeMark(t tunnel.Tunnel) int {
	if t.Dev() != "" {
		return netx.MarkProbe
	}
	return 0
}

// verify probes a freshly started tunnel a few times (handshakes take a moment).
func verify(ctx context.Context, t tunnel.Tunnel) error {
	var err error
	for i := 0; i < 4; i++ {
		if _, err = netx.Probe(ctx, probeMark(t), t.Source()); err == nil {
			return nil
		}
		if !sysx.Sleep(ctx, 1500*time.Millisecond) {
			return ctx.Err()
		}
	}
	return fmt.Errorf("tunnel up but no data: %w", err)
}

// connect brings mode up and moves the LAN onto it. For IKEv2, preferIP is
// tried first (a server the failover search just verified).
func (a *Agent) connect(ctx context.Context, mode, host, preferIP string) error {
	switch mode {
	case config.ModeIKEv2:
		return a.connectIKEv2(ctx, host, preferIP)
	case config.ModeWireGuard, config.ModeOpenVPN, config.ModeVLESS, config.ModeRePath:
		return a.connectDev(ctx, mode, host)
	case config.ModeDirect:
		return a.connectDirect()
	}
	return fmt.Errorf("unknown mode %q", mode)
}

func (a *Agent) connectDirect() error {
	if err := a.gw.RouteVia(""); err != nil {
		return err
	}
	if err := a.gw.Up(config.ModeDirect, "", ""); err != nil {
		return err
	}
	return a.gw.SetDNS(a.gw.DirectDNS())
}

// connectDev handles the protocols with their own interface. The tunnel is
// verified through the probe table before the LAN is moved, so whatever the
// LAN uses now (e.g. temporary Direct) keeps working during the attempt.
func (a *Agent) connectDev(ctx context.Context, mode, host string) error {
	var (
		t   tunnel.Tunnel
		ip  string
		dns = gateway.SurfsharkDNS
	)
	switch mode {
	case config.ModeRePath:
		r, err := config.LoadRePath()
		if err != nil {
			return fmt.Errorf("no RePath config: %w", err)
		}
		var ips []string
		for _, s := range r.Servers {
			h, _, _ := net.SplitHostPort(s)
			if resolved, err := netx.ResolveDirect(ctx, h); err == nil {
				ips = append(ips, resolved[0]) // IPv6 servers fail here; the Pi is IPv4-only
			}
		}
		if len(ips) == 0 {
			return fmt.Errorf("cannot resolve the RePath server %s", r.Server)
		}
		ip, host, dns = strings.Join(ips, ","), r.Name, gateway.PublicDNS
		if err := a.gw.PinEndpoint(ips...); err != nil {
			return err
		}
		rt, err := tunnel.StartRePath(ctx, config.RePathSecrets)
		if err != nil {
			return err
		}
		t = rt
	case config.ModeVLESS:
		v, err := config.LoadVLESS()
		if err != nil {
			return fmt.Errorf("no personal server configured: %w", err)
		}
		ips, err := netx.ResolveDirect(ctx, v.Server)
		if err != nil {
			return err
		}
		ip, host, dns = ips[0], v.Name, gateway.PublicDNS
		if err := a.gw.PinEndpoint(ip); err != nil {
			return err
		}
		vt, err := tunnel.StartVLESS(ctx, v, ip, a.cfg.Iface)
		if err != nil {
			return err
		}
		t = vt
	default:
		if host == "" {
			return fmt.Errorf("no %s location selected", label(mode))
		}
		s, err := config.LoadSurfshark()
		if err != nil {
			return fmt.Errorf("surfshark credentials: %w", err)
		}
		ips, err := netx.ResolveDirect(ctx, host)
		if err != nil {
			return err
		}
		ip = ips[0]
		if err := a.gw.PinEndpoint(ip); err != nil {
			return err
		}
		if mode == config.ModeWireGuard {
			key := catalogKey(host)
			wt, err := tunnel.StartWireGuard(ctx, ip, key, s)
			if err != nil {
				return err
			}
			t = wt
		} else {
			ot, err := tunnel.StartOpenVPN(ctx, host, ip, s)
			if err != nil {
				return err
			}
			t = ot
		}
	}
	gateway.LooseRPF(t.Dev())
	gateway.SetProbeRoute(t.Dev())
	if err := verify(ctx, t); err != nil {
		t.Stop()
		gateway.SetProbeRoute("")
		return err
	}
	if err := a.gw.RouteVia(t.Dev()); err != nil {
		t.Stop()
		return err
	}
	if err := a.gw.Up(mode, t.Dev(), ""); err != nil {
		t.Stop()
		return err
	}
	_ = a.gw.SetDNS(dns)
	a.mu.Lock()
	a.tun = t
	a.mu.Unlock()
	a.setRuntime(func(r *Runtime) { r.Host, r.Endpoint, r.Dev, r.VIP = host, ip, t.Dev(), "" })
	return nil
}

// connectIKEv2 tries up to three endpoints of host that answer IKE.
// strongSwan installs its own route into table 220, so the gateway is
// fail-closed during the attempt.
func (a *Agent) connectIKEv2(ctx context.Context, host, preferIP string) error {
	if host == "" {
		return errors.New("no IKEv2 location selected")
	}
	s, err := config.LoadSurfshark()
	if err != nil {
		return fmt.Errorf("surfshark credentials: %w", err)
	}
	ips, _ := netx.ResolveDirect(ctx, host)
	var pool []string
	for _, ip := range []string{preferIP, lastGood(host)} {
		if ip != "" && !containsStr(pool, ip) {
			pool = append(pool, ip)
		}
	}
	for _, ip := range ips {
		if !containsStr(pool, ip) {
			pool = append(pool, ip)
		}
	}
	if len(pool) == 0 {
		return fmt.Errorf("cannot resolve %s", host)
	}
	answering := netx.IKEAnswering(ctx, pool)
	slog.Info("ikev2 endpoints", "host", host, "known", len(pool), "answering", len(answering))
	if len(answering) == 0 {
		return fmt.Errorf("no endpoint of %s answers IKE", host)
	}
	if len(answering) > 3 {
		answering = answering[:3]
	}
	a.teardown()
	var lastErr error
	for _, ip := range answering {
		a.heartbeat()
		if err := a.gw.PinEndpoint(ip); err != nil {
			return err
		}
		slog.Info("ikev2 connect attempt", "host", host, "endpoint", ip)
		t, err := tunnel.StartIKEv2(ctx, a.cfg.Address, host, ip, s)
		if err != nil {
			lastErr = err
			continue
		}
		if err := verify(ctx, t); err != nil {
			slog.Warn("ikev2 SA up but no data", "endpoint", ip)
			t.Stop()
			lastErr = err
			continue
		}
		if err := a.gw.Up(config.ModeIKEv2, "", t.Source()); err != nil {
			t.Stop()
			return err
		}
		_ = a.gw.SetDNS(gateway.SurfsharkDNS)
		saveLastGood(host, ip)
		a.mu.Lock()
		a.tun = t
		a.mu.Unlock()
		a.setRuntime(func(r *Runtime) { r.Host, r.Endpoint, r.Dev, r.VIP = host, ip, "", t.Source() })
		return nil
	}
	a.gw.Teardown()
	if lastErr == nil {
		lastErr = errors.New("no endpoint worked")
	}
	return lastErr
}

// temporaryDirect gives the household the ISP path while the VPN is broken.
// The owner's chosen mode is never changed.
func (a *Agent) temporaryDirect(msg string) {
	a.mu.Lock()
	a.tun = nil
	a.mu.Unlock()
	tunnel.StopAll()
	gateway.SetProbeRoute("")
	a.gw.FailClosed()
	a.gw.ClearEndpoint()
	if err := a.connectDirect(); err != nil {
		slog.Error("temporary direct failed", "err", err)
	}
	a.setRuntime(func(r *Runtime) {
		r.Phase, r.Active, r.Message, r.Endpoint, r.Dev, r.VIP = PhaseTempDirect, config.ModeDirect, msg, "", "", ""
	})
	slog.Warn("temporary direct", "reason", msg)
}

// holdDirect keeps temporary Direct healthy for d.
func (a *Agent) holdDirect(ctx context.Context, d time.Duration) {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		a.heartbeat()
		if !sysx.Sleep(ctx, 15*time.Second) {
			return
		}
	}
}

// ikev2Recovery: Direct at once, then verify servers in isolation (selected
// first, then the fallback list) and connect to the first that carries data.
func (a *Agent) ikev2Recovery(ctx context.Context, gen uint64, preferred string) {
	searching := "VPN unavailable; temporarily using Direct and searching for a working Surfshark server."
	a.temporaryDirect(searching)
	for ctx.Err() == nil {
		host, ip, ok := a.failoverSearch(ctx, preferred)
		if ctx.Err() != nil {
			return
		}
		if ok {
			slog.Info("failover connect", "host", host, "endpoint", ip)
			if err := a.connectIKEv2(ctx, host, ip); err == nil {
				msg := ""
				if host != preferred {
					msg = fmt.Sprintf("Automatic failover: %s stopped working; connected to %s.", short(preferred), short(host))
				}
				a.markConnected(gen, config.ModeIKEv2, host, msg)
				a.monitor(ctx, config.ModeIKEv2)
				if ctx.Err() != nil {
					return
				}
				a.diagnose("health-failure")
			} else if ctx.Err() != nil {
				return
			}
			a.temporaryDirect(searching)
			continue
		}
		a.setRuntime(func(r *Runtime) {
			r.Message = "VPN unavailable; no Surfshark server works right now. Using Direct and searching again every 3 minutes."
		})
		a.holdDirect(ctx, retryInterval)
	}
}

func short(host string) string { return strings.TrimSuffix(host, ".prod.surfshark.com") }

func containsStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ---- owner actions ----

// Apply switches mode (and optionally the location) transactionally: if the
// new choice does not connect, the previous one is restored.
func (a *Agent) Apply(mode, host string) error {
	if !config.ValidMode(mode) {
		return fmt.Errorf("unknown mode %q", mode)
	}
	if host != "" && config.SurfsharkMode(mode) {
		if err := validateHost(mode, host); err != nil {
			return err
		}
	}
	if mode == config.ModeVLESS {
		if _, err := config.LoadVLESS(); err != nil {
			return errors.New("no personal server configured")
		}
	}
	if mode == config.ModeRePath {
		if _, err := config.LoadRePath(); err != nil {
			return errors.New("no RePath config imported")
		}
	}
	a.applyMu.Lock()
	defer a.applyMu.Unlock()

	a.mu.Lock()
	prev := a.state
	next := prev
	next.Mode = mode
	if host != "" {
		next.SetHost(mode, host)
	}
	if config.SurfsharkMode(mode) && next.Host(mode) == "" {
		a.mu.Unlock()
		return fmt.Errorf("choose a %s location first", label(mode))
	}
	a.state = next
	a.strict = time.Now().Add(strictWindow)
	a.mu.Unlock()
	if err := config.SaveState(next); err != nil {
		return err
	}
	slog.Info("switch requested", "mode", mode, "host", next.Host(mode))
	g0 := a.kick()

	ok, failure := a.waitResult(g0, switchTimeout)
	a.mu.Lock()
	a.strict = time.Time{}
	a.mu.Unlock()
	if ok {
		return nil
	}
	if mode == config.ModeDirect {
		return fmt.Errorf("direct mode did not come up: %s", failure)
	}
	slog.Warn("switch failed; restoring previous choice", "mode", prev.Mode, "err", failure)
	a.mu.Lock()
	a.state = prev
	a.mu.Unlock()
	_ = config.SaveState(prev)
	a.kick()
	return fmt.Errorf("could not connect to %s (%s); restored %s", describe(next), failure, describe(prev))
}

func describe(s config.State) string {
	if h := s.Host(s.Mode); h != "" {
		return label(s.Mode) + " " + short(h)
	}
	return label(s.Mode)
}

// waitResult waits for the first session started after g0 to connect or fail.
func (a *Agent) waitResult(g0 uint64, timeout time.Duration) (bool, string) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		a.mu.Lock()
		rt := a.rt
		a.mu.Unlock()
		if rt.connectedGen > g0 {
			return true, ""
		}
		if rt.failedGen > g0 {
			return false, rt.LastError
		}
	}
	return false, "timed out"
}

// Restart reconnects the current choice.
func (a *Agent) Restart() error {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	g0 := a.kick()
	if ok, why := a.waitResult(g0, switchTimeout); !ok {
		return fmt.Errorf("reconnect did not succeed yet: %s", why)
	}
	return nil
}

// SetSmartRouting toggles the Iranian bypass.
func (a *Agent) SetSmartRouting(on bool) error {
	a.mu.Lock()
	a.state.SmartRouting = on
	st := a.state
	a.mu.Unlock()
	if err := config.SaveState(st); err != nil {
		return err
	}
	slog.Info("smart routing", "enabled", on)
	return a.gw.SetIran(a.iranPrefixes())
}

// SetFallback replaces the IKEv2 failover order.
func (a *Agent) SetFallback(hosts []string) error {
	var clean []string
	for _, h := range hosts {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if !config.ValidSurfsharkHost(h) {
			return fmt.Errorf("invalid host %q", h)
		}
		if !containsStr(clean, h) {
			clean = append(clean, h)
		}
	}
	a.mu.Lock()
	a.state.Fallback = clean
	st := a.state
	a.mu.Unlock()
	return config.SaveState(st)
}

// ImportVLESS stores a new personal server link.
func (a *Agent) ImportVLESS(link string) (*config.VLESS, error) {
	v, err := config.ParseVLESS(strings.TrimSpace(link))
	if err != nil {
		return nil, err
	}
	if err := config.SaveVLESS(v); err != nil {
		return nil, err
	}
	slog.Info("personal server imported", "name", v.Name, "server", v.Server)
	if a.State().Mode == config.ModeVLESS {
		a.kick()
	}
	return v, nil
}

// ImportRePath stores a repath:// config.
func (a *Agent) ImportRePath(uri string) (*config.RePath, error) {
	r, err := config.ParseRePath(uri)
	if err != nil {
		return nil, err
	}
	if err := config.SaveRePath(uri); err != nil {
		return nil, err
	}
	_ = a.gw.SetRePath6(r.IPv6())
	slog.Info("RePath config imported", "name", r.Name, "server", r.Server)
	if a.State().Mode == config.ModeRePath {
		a.kick()
	}
	return r, nil
}

func (a *Agent) fallbackList() []string {
	st := a.State()
	if len(st.Fallback) > 0 {
		return st.Fallback
	}
	return a.cfg.Fallback
}
