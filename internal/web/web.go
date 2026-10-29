// Package web is the LAN dashboard. It runs as an unprivileged user, keeps
// only a password hash, and talks to the agent through its Unix socket.
// If it stops, the gateway keeps working.
package web

import (
	"bufio"
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"pigod/internal/ctl"
	"pigod/internal/sysx"
)

//go:embed static
var static embed.FS

const (
	AuthFile   = "/var/lib/pigod-web/auth.json"
	username   = "admin"
	iterations = 200_000
)

type authRecord struct {
	Salt string `json:"salt"`
	Hash string `json:"hash"`
	Iter int    `json:"iter"`
}

type server struct {
	mu       sync.Mutex
	auth     authRecord
	verified map[[32]byte]time.Time // header digest -> verified at
	fails    map[string][]time.Time
	gen      int // bumped on password change; SSE streams end

	statusMu sync.Mutex
	statusAt time.Time
	status   []byte
}

func hashPassword(pw string, salt []byte, iter int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, pw, salt, iter, 32)
}

// ValidPassword: 12-72 printable ASCII characters without spaces or quotes.
func ValidPassword(pw string) error {
	if len(pw) < 12 || len(pw) > 72 {
		return errors.New("password must be 12-72 characters")
	}
	for _, r := range pw {
		if r <= ' ' || r > '~' || r == '"' || r == '\'' || r == '\\' || r == ':' {
			return errors.New("use letters, digits and symbols except quotes, backslash, colon and spaces")
		}
	}
	return nil
}

// SetPassword writes a new hash (used by the installer and the dashboard).
func SetPassword(pw string) (authRecord, error) {
	if err := ValidPassword(pw); err != nil {
		return authRecord{}, err
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	h, err := hashPassword(pw, salt, iterations)
	if err != nil {
		return authRecord{}, err
	}
	rec := authRecord{Salt: hex.EncodeToString(salt), Hash: hex.EncodeToString(h), Iter: iterations}
	b, _ := json.Marshal(rec)
	return rec, sysx.WriteFile(AuthFile, b, 0o600)
}

func (s *server) checkPassword(pw string) bool {
	s.mu.Lock()
	rec := s.auth
	s.mu.Unlock()
	salt, _ := hex.DecodeString(rec.Salt)
	want, _ := hex.DecodeString(rec.Hash)
	got, err := hashPassword(pw, salt, rec.Iter)
	return err == nil && len(want) == 32 && subtle.ConstantTimeCompare(got, want) == 1
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// authorize implements HTTP Basic auth with a cache of verified headers (the
// PBKDF2 check is deliberately slow) and a per-client failure limit.
func (s *server) authorize(w http.ResponseWriter, r *http.Request) bool {
	ip := clientIP(r)
	s.mu.Lock()
	recent := s.fails[ip][:0]
	for _, t := range s.fails[ip] {
		if time.Since(t) < 10*time.Minute {
			recent = append(recent, t)
		}
	}
	s.fails[ip] = recent
	blocked := len(recent) >= 10
	s.mu.Unlock()
	if blocked {
		http.Error(w, "too many failed logins; wait 10 minutes", http.StatusTooManyRequests)
		return false
	}
	header := r.Header.Get("Authorization")
	digest := sha256.Sum256([]byte(header))
	s.mu.Lock()
	at, ok := s.verified[digest]
	s.mu.Unlock()
	if ok && time.Since(at) < 12*time.Hour {
		return true
	}
	user, pw, hasAuth := r.BasicAuth()
	if hasAuth && subtle.ConstantTimeCompare([]byte(user), []byte(username)) == 1 && s.checkPassword(pw) {
		s.mu.Lock()
		s.verified[digest] = time.Now()
		s.mu.Unlock()
		return true
	}
	if hasAuth {
		s.mu.Lock()
		s.fails[ip] = append(s.fails[ip], time.Now())
		s.mu.Unlock()
		slog.Warn("failed login", "client", ip)
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="pigod", charset="UTF-8"`)
	http.Error(w, "authentication required", http.StatusUnauthorized)
	return false
}

func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return r.Header.Get("Sec-Fetch-Site") != "cross-site"
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		h.ServeHTTP(w, r)
	})
}

// proxy forwards to the agent and returns its envelope as-is.
func proxy(method, path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if method == http.MethodPost {
			if !sameOrigin(r) {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
			if err != nil {
				http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
				return
			}
			body = b
			if len(body) == 0 {
				body = []byte("{}")
			}
		}
		p := path
		if r.URL.RawQuery != "" {
			p += "?" + r.URL.RawQuery
		}
		code, b, err := ctl.Raw(r.Context(), method, p, body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "The gateway agent is not responding."})
			return
		}
		w.WriteHeader(code)
		_, _ = w.Write(b)
	}
}

// sharedStatus lets every open dashboard share one agent call per 3 s.
func (s *server) sharedStatus(ctx context.Context) []byte {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if time.Since(s.statusAt) < 3*time.Second && s.status != nil {
		return s.status
	}
	_, b, err := ctl.Raw(ctx, http.MethodGet, "/status", nil)
	if err != nil {
		b = []byte(`{"ok":false,"error":"The gateway agent is not responding."}`)
	}
	s.status, s.statusAt = b, time.Now()
	return b
}

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	s.mu.Lock()
	gen := s.gen
	s.mu.Unlock()
	send := func(event string, data []byte) bool {
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	logsAt := time.Time{}
	t := time.NewTicker(4 * time.Second)
	defer t.Stop()
	for {
		s.mu.Lock()
		changed := s.gen != gen
		s.mu.Unlock()
		if changed {
			send("reauth", []byte("{}"))
			return
		}
		if !send("status", s.sharedStatus(r.Context())) {
			return
		}
		if time.Since(logsAt) > 8*time.Second {
			if _, b, err := ctl.Raw(r.Context(), http.MethodGet, "/logs?limit=80", nil); err == nil {
				send("logs", b)
			}
			logsAt = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
		}
	}
}

func (s *server) changePassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fail := func(msg string) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": msg})
	}
	if !sameOrigin(r) {
		fail("cross-origin request refused")
		return
	}
	var req struct{ Current, New string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		fail("invalid request")
		return
	}
	if !s.checkPassword(req.Current) {
		fail("The current password is wrong.")
		return
	}
	if err := ValidPassword(req.New); err != nil {
		fail(err.Error())
		return
	}
	rec, err := SetPassword(req.New)
	if err != nil {
		fail("could not save the password: " + err.Error())
		return
	}
	s.mu.Lock()
	s.auth = rec
	s.verified = map[[32]byte]time.Time{}
	s.gen++
	s.mu.Unlock()
	slog.Info("dashboard password changed", "client", clientIP(r))
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// Main runs the dashboard. `pigod web --set-password` reads one line from stdin.
func Main(args []string) int {
	if len(args) > 0 && args[0] == "--set-password" {
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if _, err := SetPassword(strings.TrimRight(line, "\r\n")); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		fmt.Println("dashboard password set")
		return 0
	}
	listen := ":9090"
	if len(args) > 0 {
		listen = args[0]
	}
	var rec authRecord
	b, err := os.ReadFile(AuthFile)
	if err != nil || json.Unmarshal(b, &rec) != nil || rec.Hash == "" {
		fmt.Fprintln(os.Stderr, "no dashboard password; run: pigod web --set-password")
		return 1
	}
	s := &server{auth: rec, verified: map[[32]byte]time.Time{}, fails: map[string][]time.Time{}}

	sub, _ := fs.Sub(static, "static")
	files := http.FileServerFS(sub)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
	})
	mux.Handle("GET /favicon.svg", files)
	protected := http.NewServeMux()
	protected.Handle("GET /", files)
	for _, p := range []string{"status", "countries", "health", "logs"} {
		protected.HandleFunc("GET /api/"+p, proxy(http.MethodGet, "/"+p))
	}
	for _, p := range []string{"apply", "restart", "smart", "test", "test-all", "fallback", "iran-update"} {
		protected.HandleFunc("POST /api/"+p, proxy(http.MethodPost, "/"+p))
	}
	protected.HandleFunc("GET /api/events", s.events)
	protected.HandleFunc("POST /api/password", s.changePassword)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.authorize(w, r) {
			protected.ServeHTTP(w, r)
		}
	}))

	srv := &http.Server{
		Addr:              listen,
		Handler:           securityHeaders(mux),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	slog.Info("dashboard listening", "addr", listen)
	sysx.Notify("READY=1")
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
