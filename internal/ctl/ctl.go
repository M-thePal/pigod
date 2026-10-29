// Package ctl is the client of the agent's Unix-socket API, used by the
// dashboard and by the `pigod ctl` command line.
package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"pigod/internal/config"
)

var client = &http.Client{
	Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", config.AgentSocket)
		},
	},
	Timeout: 5 * time.Minute,
}

// Raw performs a request and returns the agent's JSON envelope unchanged.
func Raw(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, r)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("agent unavailable: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, b, err
}

// Call decodes the envelope's data into out (if non-nil).
func Call(method, path string, in, out any) error {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	_, b, err := Raw(context.Background(), method, path, body)
	if err != nil {
		return err
	}
	var env struct {
		OK    bool            `json:"ok"`
		Error string          `json:"error"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return fmt.Errorf("bad agent reply: %w", err)
	}
	if out != nil && len(env.Data) > 0 {
		_ = json.Unmarshal(env.Data, out)
	}
	if !env.OK {
		return errors.New(env.Error)
	}
	return nil
}

const usage = `usage: pigod ctl <command>

  status                         connection, selection and resources
  mode <mode> [host]             switch (repath|vless|ikev2|openvpn-tcp|wireguard|direct); rolls back on failure
  restart                        reconnect the current choice
  locations [search]             Surfshark catalog
  smart on|off                   Iran smart routing
  test <host>                    isolated IKEv2 server test
  test-all                       test the selected server and the failover list
  health                         latest test result per server
  fallback [host ...]            show or replace the IKEv2 failover order
  vless import                   read a vless:// link from stdin
  repath import                  read a repath:// config from stdin
  iran-update                    refresh the Iranian prefix list now
  logs [n]                       recent agent events
  diagnostics                    last captured diagnostics
`

func Main(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	pretty := func(v any) { b, _ := json.MarshalIndent(v, "", "  "); fmt.Println(string(b)) }
	fail := func(err error) int { fmt.Fprintln(os.Stderr, "error:", err); return 1 }
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	switch args[0] {
	case "status":
		var s map[string]any
		if err := Call("GET", "/status", nil, &s); err != nil {
			return fail(err)
		}
		pretty(s)
	case "mode":
		if arg(1) == "" {
			fmt.Fprint(os.Stderr, usage)
			return 2
		}
		fmt.Printf("switching to %s %s (up to 100 s)...\n", arg(1), arg(2))
		if err := Call("POST", "/apply", map[string]string{"mode": arg(1), "host": arg(2)}, nil); err != nil {
			return fail(err)
		}
		fmt.Println("connected")
	case "restart":
		if err := Call("POST", "/restart", nil, nil); err != nil {
			return fail(err)
		}
		fmt.Println("connected")
	case "locations":
		var locs []map[string]any
		if err := Call("GET", "/countries", nil, &locs); err != nil {
			return fail(err)
		}
		q := strings.ToLower(arg(1))
		for _, l := range locs {
			line := fmt.Sprintf("%-32v %-20v %-16v load=%v wg=%v ovpn=%v", l["host"], l["country"], l["city"], l["load"], l["wireguard"], l["openvpn"])
			if q == "" || strings.Contains(strings.ToLower(line), q) {
				fmt.Println(line)
			}
		}
	case "smart":
		if arg(1) != "on" && arg(1) != "off" {
			fmt.Fprint(os.Stderr, usage)
			return 2
		}
		if err := Call("POST", "/smart", map[string]bool{"enabled": arg(1) == "on"}, nil); err != nil {
			return fail(err)
		}
		fmt.Println("smart routing", arg(1))
	case "test":
		var r map[string]any
		if err := Call("POST", "/test", map[string]string{"host": arg(1)}, &r); err != nil {
			return fail(err)
		}
		pretty(r)
	case "test-all":
		if err := Call("POST", "/test-all", nil, nil); err != nil {
			return fail(err)
		}
		fmt.Println("started; follow with: pigod ctl health")
	case "health":
		var h struct {
			Order   []string                  `json:"order"`
			Results map[string]map[string]any `json:"results"`
			Search  map[string]any            `json:"search"`
		}
		if err := Call("GET", "/health", nil, &h); err != nil {
			return fail(err)
		}
		hosts := append([]string(nil), h.Order...)
		for k := range h.Results {
			found := false
			for _, o := range hosts {
				found = found || o == k
			}
			if !found {
				hosts = append(hosts, k)
			}
		}
		sort.SliceStable(hosts[len(h.Order):], func(i, j int) bool { return hosts[len(h.Order)+i] < hosts[len(h.Order)+j] })
		for i, host := range hosts {
			r := h.Results[host]
			mark := " "
			if i < len(h.Order) {
				mark = "*"
			}
			at := ""
			if t, ok := r["at"].(float64); ok && t > 0 {
				at = time.Unix(int64(t), 0).Format("2006-01-02 15:04")
			}
			fmt.Printf("%s %-30s %-13v %-16v %6v KB/s  %s\n", mark, host, r["verdict"], r["ip"], r["kbps"], at)
		}
		if h.Search["running"] == true {
			fmt.Printf("\nsearch running: %v %v/%v %v\n", h.Search["kind"], h.Search["index"], h.Search["total"], h.Search["host"])
		}
	case "fallback":
		if len(args) == 1 {
			var h struct{ Order []string }
			if err := Call("GET", "/health", nil, &h); err != nil {
				return fail(err)
			}
			fmt.Println(strings.Join(h.Order, "\n"))
			return 0
		}
		if err := Call("POST", "/fallback", map[string]any{"hosts": args[1:]}, nil); err != nil {
			return fail(err)
		}
		fmt.Println("fallback order saved")
	case "vless":
		if arg(1) != "import" {
			fmt.Fprint(os.Stderr, usage)
			return 2
		}
		b, _ := io.ReadAll(io.LimitReader(os.Stdin, 8192))
		var r map[string]any
		if err := Call("POST", "/vless", map[string]string{"link": strings.TrimSpace(string(b))}, &r); err != nil {
			return fail(err)
		}
		fmt.Printf("personal server imported: %v (%v:%v)\n", r["name"], r["server"], r["port"])
	case "repath":
		if arg(1) != "import" {
			fmt.Fprint(os.Stderr, usage)
			return 2
		}
		b, _ := io.ReadAll(io.LimitReader(os.Stdin, 16384))
		var r map[string]any
		if err := Call("POST", "/repath", map[string]string{"link": strings.TrimSpace(string(b))}, &r); err != nil {
			return fail(err)
		}
		fmt.Printf("RePath config imported: %v (%v)\n", r["name"], r["server"])
	case "iran-update":
		var r map[string]any
		if err := Call("POST", "/iran-update", nil, &r); err != nil {
			return fail(err)
		}
		pretty(r)
	case "logs":
		n := arg(1)
		if n == "" {
			n = "60"
		}
		var logs []map[string]any
		if err := Call("GET", "/logs?limit="+n, nil, &logs); err != nil {
			return fail(err)
		}
		for _, l := range logs {
			t, _ := l["t"].(float64)
			fmt.Printf("%s %-5v %v\n", time.UnixMilli(int64(t)).Format("01-02 15:04:05"), l["level"], l["msg"])
		}
	case "diagnostics":
		_, b, err := Raw(context.Background(), "GET", "/diagnostics", nil)
		if err != nil {
			return fail(err)
		}
		os.Stdout.Write(b)
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	return 0
}
