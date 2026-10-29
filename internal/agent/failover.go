package agent

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"pigod/internal/config"
	"pigod/internal/netx"
	"pigod/internal/sysx"
	"pigod/internal/tunnel"
)

// Verdicts of an isolated server test.
const (
	VerdictWorks       = "WORKS"
	VerdictBlockedData = "BLOCKED_DATA"
	VerdictIKEFailed   = "IKE_FAILED"
	VerdictNoDNS       = "NO_DNS"
)

//go:embed netns-test.sh
var netnsScript string

type searchState struct {
	Running bool      `json:"running"`
	Kind    string    `json:"kind"` // failover | test-all
	Host    string    `json:"host"`
	Index   int       `json:"index"`
	Total   int       `json:"total"`
	Started time.Time `json:"started"`
}

func (a *Agent) Search() searchState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.search
}

func (a *Agent) setSearch(f func(*searchState)) {
	a.mu.Lock()
	f(&a.search)
	a.mu.Unlock()
}

// netnsTest verifies one IKEv2 endpoint end to end (IKE, EAP, ESP and a real
// HTTPS download) with a private strongSwan inside an isolated network
// namespace. The live tunnel, routes and DNS are not touched.
func (a *Agent) netnsTest(ctx context.Context, host, ip string) (string, int, error) {
	a.testMu.Lock()
	defer a.testMu.Unlock()
	s, err := config.LoadSurfshark()
	if err != nil {
		return "", 0, err
	}
	work := "/dev/shm/pigod-probe" // outside /run: the probe mounts its own /run
	_ = os.RemoveAll(work)
	defer os.RemoveAll(work)
	for _, d := range []string{"swanctl/conf.d", "swanctl/x509ca"} {
		if err := os.MkdirAll(filepath.Join(work, d), 0o700); err != nil {
			return "", 0, err
		}
	}
	ca, err := os.ReadFile(config.IKEv2CAFile)
	if err != nil {
		return "", 0, err
	}
	caName := filepath.Base(config.IKEv2CAFile)
	if err := os.WriteFile(filepath.Join(work, "swanctl/x509ca", caName), ca, 0o600); err != nil {
		return "", 0, err
	}
	if err := tunnel.WriteSwanctl(filepath.Join(work, "swanctl/conf.d/probe.conf"), "10.199.0.2", host, ip, caName, s); err != nil {
		return "", 0, err
	}
	_ = os.WriteFile(filepath.Join(work, "swanctl/swanctl.conf"), []byte("include conf.d/*.conf\n"), 0o600)
	_ = os.WriteFile(filepath.Join(work, "strongswan.conf"), []byte(`charon-systemd {
    load_modular = yes
    plugins {
        include /etc/strongswan.d/charon/*.conf
        resolve { load = no }
    }
}
`), 0o600)
	out, err := sysx.Run(ctx, 100*time.Second, "sh", "-c", netnsScript, "netns-test", a.cfg.Iface, ip, host, work)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(f) < 4 {
		if err == nil {
			err = errors.New("test produced no verdict")
		}
		return "", 0, err
	}
	kb, _ := strconv.Atoi(f[3])
	switch f[0] {
	case VerdictWorks, VerdictBlockedData, VerdictIKEFailed:
		return f[0], kb, nil
	}
	return "", 0, fmt.Errorf("unexpected test output %q", lines[len(lines)-1])
}

// testHost resolves host, keeps the endpoints that answer IKE and runs the
// isolated test on up to two of them. It records the outcome.
func (a *Agent) testHost(ctx context.Context, host string) (Result, error) {
	ips, err := netx.ResolveDirect(ctx, host)
	if err != nil {
		r := Result{Verdict: VerdictNoDNS, At: time.Now().Unix()}
		a.health.record(host, r)
		return r, nil
	}
	answering := netx.IKEAnswering(ctx, ips)
	if len(answering) == 0 {
		r := Result{Verdict: VerdictIKEFailed, IP: ips[0], At: time.Now().Unix()}
		a.health.record(host, r)
		return r, nil
	}
	var last Result
	var lastErr error
	for i, ip := range answering {
		if i == 2 || ctx.Err() != nil {
			break
		}
		verdict, kb, err := a.netnsTest(ctx, host, ip)
		if err != nil {
			slog.Warn("server test could not run", "host", host, "ip", ip, "err", err)
			lastErr = err
			continue
		}
		last = Result{Verdict: verdict, IP: ip, KBps: kb, At: time.Now().Unix()}
		a.health.record(host, last)
		slog.Info("server test", "host", host, "ip", ip, "verdict", verdict, "kbps", kb)
		if verdict == VerdictWorks {
			return last, nil
		}
	}
	if last.Verdict == "" {
		if lastErr == nil {
			lastErr = errors.New("no test ran")
		}
		return last, lastErr
	}
	return last, nil
}

// failoverSearch tries the preferred server, then the fallback list.
func (a *Agent) failoverSearch(ctx context.Context, preferred string) (string, string, bool) {
	hosts := []string{preferred}
	for _, h := range a.fallbackList() {
		if !containsStr(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	slog.Info("failover search", "first", preferred, "candidates", len(hosts))
	a.setSearch(func(s *searchState) {
		*s = searchState{Running: true, Kind: "failover", Total: len(hosts), Started: time.Now()}
	})
	defer a.setSearch(func(s *searchState) { s.Running = false })
	for i, h := range hosts {
		if ctx.Err() != nil {
			return "", "", false
		}
		a.heartbeat()
		a.setSearch(func(s *searchState) { s.Index, s.Host = i+1, h })
		r, err := a.testHost(ctx, h)
		if err == nil && r.Verdict == VerdictWorks {
			return h, r.IP, true
		}
	}
	return "", "", false
}

// TestServer runs one isolated test on behalf of the owner.
func (a *Agent) TestServer(host string) (Result, error) {
	if !config.ValidSurfsharkHost(host) {
		return Result{}, fmt.Errorf("invalid host %q", host)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	return a.testHost(ctx, host)
}

// TestAll tests the selected server and the failover list in the background.
func (a *Agent) TestAll() error {
	a.mu.Lock()
	if a.search.Running {
		a.mu.Unlock()
		return errors.New("a search is already running")
	}
	hosts := []string{}
	if h := a.state.IKEv2Host; h != "" {
		hosts = append(hosts, h)
	}
	a.mu.Unlock()
	for _, h := range a.fallbackList() {
		if !containsStr(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	a.setSearch(func(s *searchState) {
		*s = searchState{Running: true, Kind: "test-all", Total: len(hosts), Started: time.Now()}
	})
	go func() {
		defer a.setSearch(func(s *searchState) { s.Running = false })
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		for i, h := range hosts {
			a.setSearch(func(s *searchState) { s.Index, s.Host = i+1, h })
			_, _ = a.testHost(ctx, h)
		}
	}()
	return nil
}

// ---- server health store ----

type Result struct {
	Verdict string `json:"verdict"`
	IP      string `json:"ip"`
	KBps    int    `json:"kbps"`
	At      int64  `json:"at"`
}

type healthStore struct {
	mu sync.Mutex
	m  map[string]Result
}

func loadHealth() *healthStore {
	h := &healthStore{m: map[string]Result{}}
	if b, err := os.ReadFile(config.HealthFile); err == nil {
		_ = json.Unmarshal(b, &h.m)
		return h
	}
	// First start: seed from the last full scan, if shipped.
	if b, err := os.ReadFile(filepath.Join(config.SurfsharkDir, "health-seed.tsv")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) < 5 || strings.HasPrefix(f[0], "#") {
				continue
			}
			kb, _ := strconv.Atoi(f[3])
			at, _ := strconv.ParseInt(f[4], 10, 64)
			if old, ok := h.m[f[0]]; ok && old.At > at {
				continue
			}
			h.m[f[0]] = Result{Verdict: f[1], IP: f[2], KBps: kb, At: at}
		}
	}
	return h
}

func (h *healthStore) record(host string, r Result) {
	h.mu.Lock()
	h.m[host] = r
	b, _ := json.MarshalIndent(h.m, "", " ")
	h.mu.Unlock()
	_ = sysx.WriteFile(config.HealthFile, b, 0o600)
}

func (h *healthStore) all() map[string]Result {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]Result, len(h.m))
	for k, v := range h.m {
		out[k] = v
	}
	return out
}

// ---- last good IKEv2 endpoint ----

type goodEndpoint struct {
	Host string `json:"host"`
	IP   string `json:"ip"`
}

func lastGood(host string) string {
	var g goodEndpoint
	if b, err := os.ReadFile(config.LastGoodFile); err == nil && json.Unmarshal(b, &g) == nil && g.Host == host {
		return g.IP
	}
	return ""
}

func saveLastGood(host, ip string) {
	b, _ := json.Marshal(goodEndpoint{host, ip})
	_ = sysx.WriteFile(config.LastGoodFile, b, 0o600)
}

func lastGoodAny() goodEndpoint {
	var g goodEndpoint
	if b, err := os.ReadFile(config.LastGoodFile); err == nil {
		_ = json.Unmarshal(b, &g)
	}
	return g
}

// ---- Surfshark catalog ----

type Location struct {
	Host      string `json:"host"`
	Country   string `json:"country"`
	Code      string `json:"code"`
	City      string `json:"city"`
	Load      int    `json:"load"`
	IKEv2     bool   `json:"ikev2"`
	WireGuard bool   `json:"wireguard"`
	OpenVPN   bool   `json:"openvpn"`
	pubKey    string
}

var (
	catMu    sync.Mutex
	catCache []Location
	catMtime time.Time
)

func catalog() []Location {
	catMu.Lock()
	defer catMu.Unlock()
	fi, err := os.Stat(config.CatalogFile)
	if err != nil {
		return nil
	}
	if catCache != nil && fi.ModTime().Equal(catMtime) {
		return catCache
	}
	var raw []struct {
		ConnectionName string `json:"connectionName"`
		Country        string `json:"country"`
		CountryCode    string `json:"countryCode"`
		Location       string `json:"location"`
		Load           int    `json:"load"`
		PubKey         string `json:"pubKey"`
		Type           string `json:"type"`
	}
	b, err := os.ReadFile(config.CatalogFile)
	if err != nil || json.Unmarshal(b, &raw) != nil {
		return nil
	}
	var out []Location
	seen := map[string]bool{}
	for _, r := range raw {
		if !config.ValidSurfsharkHost(r.ConnectionName) || seen[r.ConnectionName] {
			continue
		}
		seen[r.ConnectionName] = true
		_, ovpnErr := os.Stat(filepath.Join(config.OpenVPNDir, r.ConnectionName+"_tcp.ovpn"))
		out = append(out, Location{
			Host: r.ConnectionName, Country: r.Country, Code: strings.ToLower(r.CountryCode),
			City: r.Location, Load: r.Load, IKEv2: true, WireGuard: r.PubKey != "",
			OpenVPN: ovpnErr == nil, pubKey: r.PubKey,
		})
	}
	catCache, catMtime = out, fi.ModTime()
	return out
}

func catalogKey(host string) string {
	for _, l := range catalog() {
		if l.Host == host {
			return l.pubKey
		}
	}
	return ""
}

func validateHost(mode, host string) error {
	if !config.ValidSurfsharkHost(host) {
		return fmt.Errorf("invalid location %q", host)
	}
	for _, l := range catalog() {
		if l.Host != host {
			continue
		}
		switch {
		case mode == config.ModeWireGuard && !l.WireGuard:
			return fmt.Errorf("%s has no WireGuard key", short(host))
		case mode == config.ModeOpenVPN && !l.OpenVPN:
			return fmt.Errorf("%s has no OpenVPN TCP profile", short(host))
		}
		return nil
	}
	if mode == config.ModeIKEv2 {
		return nil // fallback hosts may be missing from an old catalog
	}
	return fmt.Errorf("unknown location %q", host)
}
