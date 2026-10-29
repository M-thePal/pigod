package config

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"pigod/internal/sysx"
)

// RePathSecrets holds the repath:// config (it contains the client's private key).
const RePathSecrets = SecretsDir + "/repath.uri"

// RePath is the part of a repath:// config pigod needs for routing; the
// client (pigod-repath, built from the RePath core) reads the full URI.
type RePath struct {
	Name    string   `json:"n"`
	Servers []string `json:"-"` // host:port, from the comma-separated "s"
	Server  string   `json:"s"`
	UDPPort int      `json:"up"`
	V       int      `json:"v"`
	SP      string   `json:"sp"`
	K       string   `json:"k"`
}

// ParseRePath validates a repath:// URI the way the RePath core does.
func ParseRePath(uri string) (*RePath, error) {
	uri = strings.Join(strings.Fields(uri), "")
	if !strings.HasPrefix(uri, "repath://") {
		return nil, errors.New("not a repath:// config")
	}
	body, _, _ := strings.Cut(uri[len("repath://"):], "#")
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(body, "="))
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	var r RePath
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if r.V != 1 {
		return nil, fmt.Errorf("config version %d is not supported", r.V)
	}
	if r.Server == "" || r.SP == "" || r.K == "" {
		return nil, errors.New("config needs a server, the server key and a client key")
	}
	for _, s := range strings.Split(r.Server, ",") {
		s = strings.TrimSpace(s)
		if _, _, err := net.SplitHostPort(s); err != nil {
			return nil, fmt.Errorf("server %q: %w", s, err)
		}
		r.Servers = append(r.Servers, s)
	}
	if r.Name == "" {
		r.Name = "RePath"
	}
	r.K = "" // never keep the private key in memory longer than needed
	return &r, nil
}

// IPv6 returns the server addresses that are IPv6 literals.
func (r *RePath) IPv6() []string {
	var out []string
	for _, s := range r.Servers {
		h, _, _ := net.SplitHostPort(s)
		if ip := net.ParseIP(h); ip != nil && ip.To4() == nil {
			out = append(out, ip.String())
		}
	}
	return out
}

func LoadRePath() (*RePath, error) {
	b, err := os.ReadFile(RePathSecrets)
	if err != nil {
		return nil, err
	}
	return ParseRePath(string(b))
}

func SaveRePath(uri string) error {
	if err := os.MkdirAll(SecretsDir, 0o700); err != nil {
		return err
	}
	return sysx.WriteFile(RePathSecrets, []byte(strings.Join(strings.Fields(uri), "")+"\n"), 0o600)
}
