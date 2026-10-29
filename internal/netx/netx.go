// Package netx contains the network primitives that must work while the
// tunnel is down: a "direct" dialer that leaves through the ISP no matter what
// table 220 says, DNS-over-HTTPS with pinned resolvers, an IKEv2 reachability
// probe and HTTP probes bound to a tunnel interface or source address.
package netx

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Packet marks shared with the nftables table and ip rules.
const (
	MarkDirect = 0x495241 // "IRA": Iranian destinations and direct-path sockets -> main table
	MarkVPN    = 0x525049 // "RPI": LAN Internet traffic -> table 220
)

// DirectSource is the LAN address direct sockets bind to; set by the agent.
var DirectSource string

// DirectDialer leaves through the ISP router regardless of the VPN state:
// the socket carries the direct mark (ip rule 75 -> main table).
func DirectDialer(timeout time.Duration) *net.Dialer {
	d := &net.Dialer{Timeout: timeout, Control: markControl(MarkDirect, "")}
	if DirectSource != "" {
		if a, err := netip.ParseAddr(DirectSource); err == nil {
			d.LocalAddr = &net.TCPAddr{IP: a.AsSlice()}
		}
	}
	return d
}

func markControl(mark int, device string) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			if mark != 0 {
				serr = setMark(int(fd), mark)
			}
			if serr == nil && device != "" {
				serr = bindDevice(int(fd), device)
			}
		})
		if err != nil {
			return err
		}
		return serr
	}
}

// MarkProbe makes a socket use table 221, which points at the tunnel being
// tested. Tunnels can be verified before the LAN is moved onto them.
const MarkProbe = 0x50524f // "PRO"

// PathDialer returns a dialer that leaves through a specific path: a socket
// mark (MarkProbe -> table 221) and/or a source address (the IKEv2 virtual IP).
func PathDialer(mark int, source string, timeout time.Duration) *net.Dialer {
	d := &net.Dialer{Timeout: timeout}
	if mark != 0 {
		d.Control = markControl(mark, "")
	}
	if source != "" {
		if a, err := netip.ParseAddr(source); err == nil {
			d.LocalAddr = &net.TCPAddr{IP: a.AsSlice()}
		}
	}
	return d
}

// HTTPClient builds a short-lived client over the given dialer (IPv4 only).
func HTTPClient(d *net.Dialer, timeout time.Duration) *http.Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp4", addr)
		},
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

// Probe targets are IP literals with IP certificates, so a probe never
// depends on DNS (which may itself be routed into the broken tunnel).
var probeURLs = []string{
	"https://1.1.1.1/cdn-cgi/trace",
	"https://1.0.0.1/cdn-cgi/trace",
	"https://8.8.8.8/",
}

// Probe checks that a path really carries HTTPS traffic and returns the time
// to the first response byte.
func Probe(ctx context.Context, mark int, source string) (time.Duration, error) {
	c := HTTPClient(PathDialer(mark, source, 4*time.Second), 6*time.Second)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var last error
	for _, u := range probeURLs {
		start := time.Now()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		resp, err := c.Do(req)
		if err != nil {
			last = err
			if ctx.Err() != nil {
				break
			}
			continue
		}
		resp.Body.Close()
		if resp.StatusCode < 500 {
			return time.Since(start), nil
		}
		last = fmt.Errorf("status %d", resp.StatusCode)
	}
	return 0, last
}

// ---- DNS over HTTPS ----

type dohServer struct{ ip, path string }

// Pinned by IP so they work without any DNS; queried over the direct path.
var dohServers = []dohServer{
	{"76.76.2.11", "/p0"},
	{"76.76.10.11", "/p0"},
	{"94.140.14.140", "/dns-query"},
	{"94.140.14.141", "/dns-query"},
	{"1.1.1.1", "/dns-query"},
}

// ResolveDirect returns the public IPv4 addresses of host using DoH over the
// direct path. Results from all answering resolvers are merged (max 12).
func ResolveDirect(ctx context.Context, host string) ([]string, error) {
	if a, err := netip.ParseAddr(host); err == nil && a.Is4() {
		return []string{host}, nil
	}
	q, err := buildQuery(host)
	if err != nil {
		return nil, err
	}
	var (
		mu  sync.Mutex
		out []string
		wg  sync.WaitGroup
	)
	for _, s := range dohServers {
		wg.Add(1)
		go func(s dohServer) {
			defer wg.Done()
			ips, err := dohQuery(ctx, s, q, host)
			if err != nil {
				return
			}
			mu.Lock()
			for _, ip := range ips {
				if !contains(out, ip) {
					out = append(out, ip)
				}
			}
			mu.Unlock()
		}(s)
	}
	wg.Wait()
	if len(out) == 0 {
		return nil, fmt.Errorf("no public IPv4 for %s from DoH", host)
	}
	if len(out) > 12 {
		out = out[:12]
	}
	return out, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func buildQuery(host string) ([]byte, error) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || len(host) > 253 {
		return nil, errors.New("invalid hostname")
	}
	msg := make([]byte, 12, 64)
	id := make([]byte, 2)
	_, _ = rand.Read(id)
	copy(msg, id)
	binary.BigEndian.PutUint16(msg[2:], 0x0100) // RD
	binary.BigEndian.PutUint16(msg[4:], 1)
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return nil, errors.New("invalid hostname")
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return nil, errors.New("invalid hostname")
			}
		}
		msg = append(msg, byte(len(label)))
		msg = append(msg, label...)
	}
	msg = append(msg, 0, 0, 1, 0, 1) // QTYPE A, QCLASS IN
	return msg, nil
}

func dohQuery(ctx context.Context, s dohServer, q []byte, host string) ([]string, error) {
	d := DirectDialer(4 * time.Second)
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp4", s.ip+":443")
		},
		TLSClientConfig:   &tls.Config{ServerName: s.ip, MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true,
	}
	c := &http.Client{Transport: tr, Timeout: 6 * time.Second}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+s.ip+s.path, strings.NewReader(string(q)))
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("doh status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return nil, err
	}
	return parseAnswer(body, q[:2])
}

func parseAnswer(m, id []byte) ([]string, error) {
	if len(m) < 12 || m[0] != id[0] || m[1] != id[1] {
		return nil, errors.New("bad dns response")
	}
	flags := binary.BigEndian.Uint16(m[2:])
	if flags&0x8000 == 0 || flags&0x000f != 0 {
		return nil, errors.New("dns error")
	}
	qd := int(binary.BigEndian.Uint16(m[4:]))
	an := int(binary.BigEndian.Uint16(m[6:]))
	off := 12
	var err error
	for i := 0; i < qd; i++ {
		if off, err = skipName(m, off); err != nil {
			return nil, err
		}
		off += 4
	}
	var out []string
	for i := 0; i < an; i++ {
		if off, err = skipName(m, off); err != nil {
			return nil, err
		}
		if off+10 > len(m) {
			return nil, errors.New("truncated")
		}
		typ := binary.BigEndian.Uint16(m[off:])
		class := binary.BigEndian.Uint16(m[off+2:])
		rdlen := int(binary.BigEndian.Uint16(m[off+8:]))
		off += 10
		if off+rdlen > len(m) {
			return nil, errors.New("truncated")
		}
		if typ == 1 && class == 1 && rdlen == 4 {
			a := netip.AddrFrom4([4]byte(m[off : off+4]))
			if a.IsGlobalUnicast() && !a.IsPrivate() {
				out = append(out, a.String())
			}
		}
		off += rdlen
	}
	return out, nil
}

func skipName(m []byte, off int) (int, error) {
	for steps := 0; steps < 128; steps++ {
		if off >= len(m) {
			return 0, errors.New("truncated name")
		}
		l := int(m[off])
		switch {
		case l == 0:
			return off + 1, nil
		case l&0xc0 == 0xc0:
			return off + 2, nil
		case l&0xc0 != 0:
			return 0, errors.New("bad label")
		}
		off += 1 + l
	}
	return 0, errors.New("name too long")
}

// ---- IKEv2 reachability probe ----

// IKEAnswering sends a minimal IKE_SA_INIT to UDP/500 of each address over
// the direct path and returns, in input order, the ones that answered.
// Blackholed endpoints cost ~2 s instead of a full strongSwan attempt.
func IKEAnswering(ctx context.Context, addrs []string) []string {
	ok := make([]bool, len(addrs))
	var wg sync.WaitGroup
	for i, a := range addrs {
		wg.Add(1)
		go func(i int, a string) {
			defer wg.Done()
			ok[i] = ikeAnswers(ctx, a)
		}(i, a)
	}
	wg.Wait()
	var out []string
	for i, a := range addrs {
		if ok[i] {
			out = append(out, a)
		}
	}
	return out
}

func ikeAnswers(ctx context.Context, addr string) bool {
	lc := net.ListenConfig{Control: markControl(MarkDirect, "")}
	local := ":0"
	if DirectSource != "" {
		local = DirectSource + ":0"
	}
	pc, err := lc.ListenPacket(ctx, "udp4", local)
	if err != nil {
		return false
	}
	defer pc.Close()
	dst, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(addr, "500"))
	if err != nil {
		return false
	}
	spi := make([]byte, 8)
	_, _ = rand.Read(spi)
	pkt := saInit(spi)
	buf := make([]byte, 4096)
	for try := 0; try < 2; try++ {
		if _, err := pc.WriteTo(pkt, dst); err != nil {
			return false
		}
		_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			n, _, err := pc.ReadFrom(buf)
			if err != nil {
				break
			}
			if n >= 28 && string(buf[:8]) == string(spi) {
				return true
			}
		}
		if ctx.Err() != nil {
			return false
		}
	}
	return false
}

func saInit(spi []byte) []byte {
	transform := func(typ byte, id uint16, attrs []byte, last bool) []byte {
		body := append([]byte{typ, 0, byte(id >> 8), byte(id)}, attrs...)
		next := byte(3)
		if last {
			next = 0
		}
		l := 4 + len(body)
		return append([]byte{next, 0, byte(l >> 8), byte(l)}, body...)
	}
	var tr []byte
	tr = append(tr, transform(1, 12, []byte{0x80, 0x0e, 0x01, 0x00}, false)...) // AES-CBC-256
	tr = append(tr, transform(2, 5, nil, false)...)                             // PRF HMAC-SHA2-256
	tr = append(tr, transform(3, 12, nil, false)...)                            // HMAC-SHA2-256-128
	tr = append(tr, transform(4, 31, nil, true)...)                             // Curve25519
	propBody := append([]byte{1, 1, 0, 4}, tr...)
	pl := 4 + len(propBody)
	prop := append([]byte{0, 0, byte(pl >> 8), byte(pl)}, propBody...)
	sl := 4 + len(prop)
	sa := append([]byte{34, 0, byte(sl >> 8), byte(sl)}, prop...) // next: KE
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	keBody := append([]byte{0, 31, 0, 0}, key...)
	kl := 4 + len(keBody)
	ke := append([]byte{40, 0, byte(kl >> 8), byte(kl)}, keBody...) // next: Nonce
	nonce := make([]byte, 32)
	_, _ = rand.Read(nonce)
	nn := append([]byte{0, 0, 0, 36}, nonce...)
	payloads := append(append(sa, ke...), nn...)
	hdr := make([]byte, 28)
	copy(hdr, spi)
	hdr[16] = 33   // next payload: SA
	hdr[17] = 0x20 // version 2.0
	hdr[18] = 34   // IKE_SA_INIT
	hdr[19] = 0x08 // initiator
	binary.BigEndian.PutUint32(hdr[24:], uint32(28+len(payloads)))
	return append(hdr, payloads...)
}
