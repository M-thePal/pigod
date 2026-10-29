// Package sysx holds the small OS helpers every pigod component uses:
// running commands with a timeout, atomic file writes and sd_notify.
package sysx

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Run executes a command and returns its trimmed stdout. Errors include stderr.
func Run(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	return RunInput(ctx, timeout, nil, name, args...)
}

// RunInput is Run with data fed to stdin.
func RunInput(ctx context.Context, timeout time.Duration, stdin []byte, name string, args ...string) (string, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return strings.TrimSpace(out.String()), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
	}
	return strings.TrimSpace(out.String()), nil
}

// Must runs a command with a 30 s timeout and ignores the output.
func Must(name string, args ...string) error {
	_, err := Run(context.Background(), 30*time.Second, name, args...)
	return err
}

// Try runs a command and ignores any failure (cleanup paths).
func Try(name string, args ...string) {
	_, _ = Run(context.Background(), 15*time.Second, name, args...)
}

// WriteFile atomically replaces path with data and the given mode.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// ReadTrim returns the trimmed content of a small file, or "" on error.
func ReadTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ReadUint reads a counter file such as /sys/class/net/X/statistics/rx_bytes.
func ReadUint(path string) (uint64, bool) {
	v, err := strconv.ParseUint(ReadTrim(path), 10, 64)
	return v, err == nil
}

// Notify sends an sd_notify message when running under systemd.
func Notify(state string) {
	socket := os.Getenv("NOTIFY_SOCKET")
	if socket == "" {
		return
	}
	if strings.HasPrefix(socket, "@") {
		socket = "\x00" + socket[1:]
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return
	}
	defer conn.Close()
	_, _ = conn.Write([]byte(state))
}

// Sleep waits for d or until ctx is done; it reports whether the full time passed.
func Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
