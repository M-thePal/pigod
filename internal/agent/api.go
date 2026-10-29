package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/user"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"pigod/internal/config"
	"pigod/internal/sysx"
)

// Status is everything the dashboard shows on its main screen.
type Status struct {
	Desired    string            `json:"desired_mode"`
	Runtime    Runtime           `json:"runtime"`
	Selected   map[string]string `json:"selected"`
	VLESS      string            `json:"vless"`
	RePath     string            `json:"repath"`
	Smart      bool              `json:"smart_routing"`
	Iran       iranState         `json:"iran"`
	Search     searchState       `json:"search"`
	Metrics    Metrics           `json:"metrics"`
	LAN        string            `json:"lan"`
	Address    string            `json:"address"`
	Router     string            `json:"router"`
	DHCP       bool              `json:"dhcp"`
	ServerTime int64             `json:"server_time"`
}

func (a *Agent) Status() Status {
	st := a.State()
	vname, rname := "", ""
	if v, err := config.LoadVLESS(); err == nil {
		vname = v.Name
	}
	if r, err := config.LoadRePath(); err == nil {
		rname = r.Name
	}
	return Status{
		Desired: st.Mode,
		Runtime: a.Runtime(),
		Selected: map[string]string{
			config.ModeIKEv2:     st.IKEv2Host,
			config.ModeWireGuard: st.WireGuardHost,
			config.ModeOpenVPN:   st.OpenVPNHost,
		},
		VLESS:      vname,
		RePath:     rname,
		Smart:      st.SmartRouting,
		Iran:       a.Iran(),
		Search:     a.Search(),
		Metrics:    a.Metrics(),
		LAN:        a.cfg.LAN().String(),
		Address:    a.cfg.Address,
		Router:     a.cfg.Router,
		DHCP:       a.cfg.DHCP.Enabled,
		ServerTime: time.Now().Unix(),
	}
}

type healthView struct {
	Order    []string          `json:"order"`
	Selected string            `json:"selected"`
	Results  map[string]Result `json:"results"`
	LastGood goodEndpoint      `json:"last_good"`
	Search   searchState       `json:"search"`
}

type LogEntry struct {
	Time    int64  `json:"t"`
	Source  string `json:"src"`
	Level   string `json:"level"`
	Message string `json:"msg"`
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func readLogs(limit int) []LogEntry {
	out, err := sysx.Run(context.Background(), 10*time.Second, "journalctl",
		"-u", "pigod-agent", "-u", "pigod-dns", "-n", strconv.Itoa(limit), "-o", "json", "--no-pager",
		"--output-fields=MESSAGE,PRIORITY,SYSLOG_IDENTIFIER,__REALTIME_TIMESTAMP")
	if err != nil && out == "" {
		return nil
	}
	var logs []LogEntry
	for _, line := range strings.Split(out, "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		msg, _ := e["MESSAGE"].(string)
		ts, _ := e["__REALTIME_TIMESTAMP"].(string)
		us, _ := strconv.ParseInt(ts, 10, 64)
		src, _ := e["SYSLOG_IDENTIFIER"].(string)
		prio, _ := e["PRIORITY"].(string)
		level := "info"
		switch {
		case prio <= "3":
			level = "error"
		case prio == "4" || strings.Contains(msg, "level=WARN"):
			level = "warn"
		}
		if strings.Contains(msg, "level=ERROR") {
			level = "error"
		}
		msg = humanize(ansiRe.ReplaceAllString(msg, ""))
		logs = append(logs, LogEntry{Time: us / 1000, Source: src, Level: level, Message: msg})
	}
	return logs
}

// slogPair matches key=value or key="quoted value" in slog's text format.
var slogPair = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S*)`)

// humanize turns `level=INFO msg="ikev2 connect attempt" host=x` into
// `ikev2 connect attempt · host=x`; other lines pass through.
func humanize(line string) string {
	if !strings.HasPrefix(line, "level=") {
		return line
	}
	var msg, proc string
	var attrs []string
	vals := map[string]string{}
	for _, m := range slogPair.FindAllStringSubmatch(line, -1) {
		v := m[2]
		if uq, err := strconv.Unquote(v); err == nil {
			v = uq
		}
		v = strings.TrimSuffix(v, ".prod.surfshark.com")
		switch m[1] {
		case "level":
		case "msg":
			msg = v
		case "proc":
			proc = v
		default:
			vals[m[1]] = v
			if v != "" {
				attrs = append(attrs, m[1]+"="+v)
			}
		}
	}
	if proc != "" {
		return proc + ": " + msg
	}
	if msg == "state" {
		parts := []string{vals["phase"]}
		for _, k := range []string{"active", "host", "endpoint"} {
			if vals[k] != "" {
				parts = append(parts, vals[k])
			}
		}
		return "State: " + strings.Join(parts, " · ")
	}
	if len(attrs) == 0 {
		return msg
	}
	return msg + " · " + strings.Join(attrs, " ")
}

func (a *Agent) serveAPI() (net.Listener, error) {
	_ = os.Remove(config.AgentSocket)
	ln, err := net.Listen("unix", config.AgentSocket)
	if err != nil {
		return nil, err
	}
	// root:pigod 0660 — the dashboard user is a member of group pigod.
	if g, err := user.LookupGroup("pigod"); err == nil {
		gid, _ := strconv.Atoi(g.Gid)
		_ = os.Chown(config.AgentSocket, 0, gid)
		_ = os.Chown(config.RunDir, 0, gid)
	}
	_ = os.Chmod(config.RunDir, 0o750) // the unit's UMask=0077 would make it 0700
	_ = os.Chmod(config.AgentSocket, 0o660)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) { reply(w, a.Status(), nil) })
	mux.HandleFunc("GET /countries", func(w http.ResponseWriter, r *http.Request) {
		locs := append([]Location(nil), catalog()...)
		sort.Slice(locs, func(i, j int) bool {
			if locs[i].Country != locs[j].Country {
				return locs[i].Country < locs[j].Country
			}
			return locs[i].City < locs[j].City
		})
		reply(w, locs, nil)
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		reply(w, healthView{
			Order: a.fallbackList(), Selected: a.State().IKEv2Host, Results: a.health.all(),
			LastGood: lastGoodAny(), Search: a.Search(),
		}, nil)
	})
	mux.HandleFunc("GET /logs", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 500 {
			limit = 120
		}
		reply(w, readLogs(limit), nil)
	})
	mux.HandleFunc("POST /apply", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Mode, Host string }
		if !decode(w, r, &req) {
			return
		}
		reply(w, a.Status(), a.Apply(req.Mode, req.Host))
	})
	mux.HandleFunc("POST /restart", func(w http.ResponseWriter, r *http.Request) {
		reply(w, a.Status(), a.Restart())
	})
	mux.HandleFunc("POST /smart", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Enabled bool }
		if !decode(w, r, &req) {
			return
		}
		reply(w, a.Status(), a.SetSmartRouting(req.Enabled))
	})
	mux.HandleFunc("POST /test", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Host string }
		if !decode(w, r, &req) {
			return
		}
		res, err := a.TestServer(req.Host)
		reply(w, res, err)
	})
	mux.HandleFunc("POST /test-all", func(w http.ResponseWriter, r *http.Request) {
		reply(w, a.Search(), a.TestAll())
	})
	mux.HandleFunc("POST /fallback", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Hosts []string }
		if !decode(w, r, &req) {
			return
		}
		reply(w, map[string]any{"order": req.Hosts}, a.SetFallback(req.Hosts))
	})
	mux.HandleFunc("POST /vless", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Link string }
		if !decode(w, r, &req) {
			return
		}
		v, err := a.ImportVLESS(req.Link)
		if err != nil {
			reply(w, nil, err)
			return
		}
		reply(w, map[string]any{"name": v.Name, "server": v.Server, "port": v.Port}, nil)
	})
	mux.HandleFunc("POST /repath", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Link string }
		if !decode(w, r, &req) {
			return
		}
		rp, err := a.ImportRePath(req.Link)
		if err != nil {
			reply(w, nil, err)
			return
		}
		reply(w, map[string]any{"name": rp.Name, "server": rp.Server}, nil)
	})
	mux.HandleFunc("POST /iran-update", func(w http.ResponseWriter, r *http.Request) {
		err := a.UpdateIran(r.Context())
		reply(w, a.Iran(), err)
	})
	mux.HandleFunc("GET /diagnostics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		b, _ := os.ReadFile(config.DiagnosticFile)
		_, _ = w.Write(b)
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("api server", "err", err)
		}
	}()
	return ln, nil
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(v); err != nil {
		reply(w, nil, errors.New("invalid request body"))
		return false
	}
	return true
}

// reply writes {"ok":true,"data":...} or {"ok":false,"error":"..."}.
func reply(w http.ResponseWriter, data any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error(), "data": data})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": data})
}
