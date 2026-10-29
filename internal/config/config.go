// Package config defines pigod's file layout, the static site configuration
// (/etc/pigod/pigod.json), the agent's persistent state and the secrets.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"pigod/internal/sysx"
)

// File layout. Everything secret is root-only (0600 in 0700 directories).
const (
	EtcDir       = "/etc/pigod"
	ConfigFile   = EtcDir + "/pigod.json"
	SecretsDir   = EtcDir + "/secrets"
	SurfsharkDir = EtcDir + "/surfshark"
	CatalogFile  = SurfsharkDir + "/clusters.json"
	IKEv2CAFile  = SurfsharkDir + "/ikev2-ca.crt"
	OpenVPNDir   = SurfsharkDir + "/openvpn"

	SurfsharkSecrets = SecretsDir + "/surfshark.json"
	VLESSSecrets     = SecretsDir + "/vless.json"

	StateDir       = "/var/lib/pigod"
	StateFile      = StateDir + "/state.json"
	IranCache      = StateDir + "/iran-ipv4.txt"
	IranMeta       = StateDir + "/iran-ipv4.json"
	HealthFile     = StateDir + "/server-health.json"
	LastGoodFile   = StateDir + "/ikev2-last-good.json"
	DiagnosticFile = StateDir + "/diagnostics.txt"

	RunDir         = "/run/pigod"
	AgentSocket    = RunDir + "/agent.sock"
	DNSServersFile = "/run/pigod-dns/servers"

	SwanctlConf = "/etc/swanctl/conf.d/pigod.conf"
)

// Modes.
const (
	ModeIKEv2     = "ikev2"
	ModeWireGuard = "wireguard"
	ModeOpenVPN   = "openvpn-tcp"
	ModeRePath    = "repath"
	ModeVLESS     = "vless"
	ModeDirect    = "direct"
)

var Modes = []string{ModeRePath, ModeVLESS, ModeIKEv2, ModeOpenVPN, ModeWireGuard, ModeDirect}

func ValidMode(m string) bool {
	for _, v := range Modes {
		if v == m {
			return true
		}
	}
	return false
}

// SurfsharkMode reports whether a mode needs a Surfshark location.
func SurfsharkMode(m string) bool {
	return m == ModeIKEv2 || m == ModeWireGuard || m == ModeOpenVPN
}

// Config is the site description written once at install time.
type Config struct {
	// LAN interface that carries everything (the Pi is a router-on-a-stick).
	Iface   string `json:"iface"`
	Address string `json:"address"` // static IPv4 of the Pi, e.g. 192.168.1.82
	Prefix  int    `json:"prefix"`  // 24
	Router  string `json:"router"`  // upstream ISP router, e.g. 192.168.1.1
	// Extra networks that must never enter a tunnel (besides the LAN itself).
	LocalNets []string `json:"local_nets"`
	// Networks behind other interfaces that use the gateway like the LAN
	// does, e.g. remote devices on the WireGuard management network.
	ExtraClients []ClientNet `json:"extra_clients"`
	// Resolvers used in Direct mode (the ISP's).
	DirectDNS []string `json:"direct_dns"`
	// Optional DHCP service. Off: clients opt in by pointing gateway+DNS at the Pi.
	DHCP DHCP `json:"dhcp"`
	// Dashboard listen address.
	WebListen string `json:"web_listen"`
	// IKEv2 failover order (Surfshark hostnames) tried after the selected server.
	Fallback []string `json:"fallback"`
}

type DHCP struct {
	Enabled bool   `json:"enabled"`
	Start   string `json:"start"`
	End     string `json:"end"`
	Lease   string `json:"lease"`
}

// LAN returns the LAN prefix (e.g. 192.168.1.0/24).
func (c *Config) LAN() netip.Prefix {
	a, _ := netip.ParseAddr(c.Address)
	p, _ := a.Prefix(c.Prefix)
	return p
}

type ClientNet struct {
	Iface string `json:"iface"`
	Net   string `json:"net"`
}

// Locals is the LAN plus LocalNets and the extra client networks: never tunnelled.
func (c *Config) Locals() []string {
	out := []string{c.LAN().String()}
	add := func(n string) {
		for _, x := range out {
			if x == n {
				return
			}
		}
		out = append(out, n)
	}
	for _, n := range c.LocalNets {
		if n != "" {
			add(n)
		}
	}
	for _, e := range c.ExtraClients {
		add(e.Net)
	}
	return out
}

// ClientNets are the source networks the gateway serves (LAN + extra clients).
func (c *Config) ClientNets() []string {
	out := []string{c.LAN().String()}
	for _, e := range c.ExtraClients {
		out = append(out, e.Net)
	}
	return out
}

// ClientIfaces are the interfaces those clients arrive on.
func (c *Config) ClientIfaces() []string {
	out := []string{c.Iface}
	for _, e := range c.ExtraClients {
		out = append(out, e.Iface)
	}
	return out
}

func (c *Config) validate() error {
	if c.Iface == "" {
		return errors.New("iface is required")
	}
	if _, err := netip.ParseAddr(c.Address); err != nil {
		return fmt.Errorf("address: %w", err)
	}
	if c.Prefix < 8 || c.Prefix > 30 {
		return errors.New("prefix must be 8..30")
	}
	if _, err := netip.ParseAddr(c.Router); err != nil {
		return fmt.Errorf("router: %w", err)
	}
	for _, n := range c.LocalNets {
		if _, err := netip.ParsePrefix(n); err != nil {
			return fmt.Errorf("local_nets: %w", err)
		}
	}
	for _, e := range c.ExtraClients {
		if _, err := netip.ParsePrefix(e.Net); err != nil || e.Iface == "" {
			return fmt.Errorf("extra_clients: need iface and a valid net (%q)", e.Net)
		}
	}
	if len(c.DirectDNS) == 0 {
		c.DirectDNS = []string{c.Router}
	}
	if c.WebListen == "" {
		c.WebListen = ":9090"
	}
	return nil
}

func LoadConfig() (*Config, error) {
	b, err := os.ReadFile(ConfigFile)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", ConfigFile, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", ConfigFile, err)
	}
	return &c, nil
}

// State is what the owner chose; only the owner (API/CLI) changes it.
// Automatic failover never rewrites it.
type State struct {
	Mode          string `json:"mode"`
	IKEv2Host     string `json:"ikev2_host"`
	WireGuardHost string `json:"wireguard_host"`
	OpenVPNHost   string `json:"openvpn_host"`
	SmartRouting  bool   `json:"smart_routing"`
	// IKEv2 failover order; empty means the site default (Config.Fallback).
	Fallback []string `json:"fallback,omitempty"`
}

func (s *State) Host(mode string) string {
	switch mode {
	case ModeIKEv2:
		return s.IKEv2Host
	case ModeWireGuard:
		return s.WireGuardHost
	case ModeOpenVPN:
		return s.OpenVPNHost
	}
	return ""
}

func (s *State) SetHost(mode, host string) {
	switch mode {
	case ModeIKEv2:
		s.IKEv2Host = host
	case ModeWireGuard:
		s.WireGuardHost = host
	case ModeOpenVPN:
		s.OpenVPNHost = host
	}
}

func LoadState() State {
	s := State{Mode: ModeDirect, SmartRouting: true}
	if b, err := os.ReadFile(StateFile); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	if !ValidMode(s.Mode) {
		s.Mode = ModeDirect
	}
	return s
}

func SaveState(s State) error {
	b, _ := json.MarshalIndent(s, "", "  ")
	return sysx.WriteFile(StateFile, append(b, '\n'), 0o600)
}

// Surfshark holds the service credentials (one account, all protocols).
type Surfshark struct {
	EAPID               string `json:"eap_id"`
	EAPSecret           string `json:"eap_secret"`
	OpenVPNUser         string `json:"openvpn_user"`
	OpenVPNPassword     string `json:"openvpn_password"`
	WireGuardPrivateKey string `json:"wireguard_private_key"`
	WireGuardAddress    string `json:"wireguard_address"`
}

func LoadSurfshark() (*Surfshark, error) {
	var s Surfshark
	if err := readJSON(SurfsharkSecrets, &s); err != nil {
		return nil, err
	}
	if s.WireGuardAddress == "" {
		s.WireGuardAddress = "10.14.0.2/16"
	}
	return &s, nil
}

// VLESS is a parsed vless:// Reality link.
type VLESS struct {
	Name      string `json:"name"`
	Server    string `json:"server"`
	Port      int    `json:"port"`
	UUID      string `json:"uuid"`
	Flow      string `json:"flow"`
	SNI       string `json:"sni"`
	FP        string `json:"fp"`
	PublicKey string `json:"public_key"`
	ShortID   string `json:"short_id"`
}

func LoadVLESS() (*VLESS, error) {
	var v VLESS
	if err := readJSON(VLESSSecrets, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func SaveVLESS(v *VLESS) error {
	b, _ := json.MarshalIndent(v, "", "  ")
	if err := os.MkdirAll(SecretsDir, 0o700); err != nil {
		return err
	}
	return sysx.WriteFile(VLESSSecrets, append(b, '\n'), 0o600)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// ValidSurfsharkHost accepts only xx-yyy.prod.surfshark.com style names.
func ValidSurfsharkHost(h string) bool {
	if !strings.HasSuffix(h, ".prod.surfshark.com") || len(h) > 60 {
		return false
	}
	label := strings.TrimSuffix(h, ".prod.surfshark.com")
	if label == "" {
		return false
	}
	for _, r := range label {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}
