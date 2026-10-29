package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/bits"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"pigod/internal/config"
	"pigod/internal/sysx"
)

const ripeURL = "https://ftp.ripe.net/pub/stats/ripencc/delegated-ripencc-latest"

type iranState struct {
	Prefixes  []string  `json:"-"`
	Count     int       `json:"count"`
	UpdatedAt time.Time `json:"updated_at"`
	Source    string    `json:"source"`
	LastError string    `json:"last_error,omitempty"`
}

func (a *Agent) Iran() iranState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.iran
}

// iranPrefixes is the set content: empty when smart routing is off.
func (a *Agent) iranPrefixes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.state.SmartRouting {
		return nil
	}
	return a.iran.Prefixes
}

func (a *Agent) loadIranCache() {
	b, err := os.ReadFile(config.IranCache)
	if err != nil {
		return
	}
	var list []string
	for _, l := range strings.Fields(string(b)) {
		if _, err := netip.ParsePrefix(l); err == nil {
			list = append(list, l)
		}
	}
	var meta iranState
	if mb, err := os.ReadFile(config.IranMeta); err == nil {
		_ = json.Unmarshal(mb, &meta)
	}
	a.mu.Lock()
	a.iran.Prefixes, a.iran.Count = list, len(list)
	a.iran.UpdatedAt, a.iran.Source = meta.UpdatedAt, meta.Source
	a.mu.Unlock()
}

// iranLoop refreshes the list daily; on failure it retries every 30 minutes.
// The cached list keeps working through outages.
func (a *Agent) iranLoop(ctx context.Context) {
	if !sysx.Sleep(ctx, 2*time.Minute) {
		return
	}
	for {
		wait := 30 * time.Minute
		age := time.Since(a.Iran().UpdatedAt)
		if age > 24*time.Hour {
			if err := a.UpdateIran(ctx); err != nil {
				slog.Warn("iran list update failed", "err", err)
				a.mu.Lock()
				a.iran.LastError = err.Error()
				a.mu.Unlock()
			} else {
				wait = 24*time.Hour + time.Duration(rand.IntN(3600))*time.Second
			}
		} else {
			wait = 24*time.Hour - age + time.Duration(rand.IntN(1800))*time.Second
		}
		if !sysx.Sleep(ctx, wait) {
			return
		}
	}
}

// UpdateIran downloads RIPE NCC delegated statistics, validates them and
// atomically replaces the cache and the live set.
func (a *Agent) UpdateIran(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ripeURL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("RIPE status %d", resp.StatusCode)
	}
	prefixes, records, addresses, err := parseDelegated(resp.Body, "IR")
	if err != nil {
		return err
	}
	if records < 1500 || addresses < 5_000_000 || len(prefixes) < 300 {
		return fmt.Errorf("RIPE validation failed: records=%d addresses=%d prefixes=%d", records, addresses, len(prefixes))
	}
	if err := sysx.WriteFile(config.IranCache, []byte(strings.Join(prefixes, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	meta := iranState{Count: len(prefixes), UpdatedAt: time.Now().UTC(), Source: "RIPE NCC"}
	mb, _ := json.Marshal(meta)
	_ = sysx.WriteFile(config.IranMeta, mb, 0o600)
	a.mu.Lock()
	a.iran = iranState{Prefixes: prefixes, Count: len(prefixes), UpdatedAt: meta.UpdatedAt, Source: meta.Source}
	a.mu.Unlock()
	slog.Info("iran list updated", "prefixes", len(prefixes), "records", records)
	return a.gw.SetIran(a.iranPrefixes())
}

func parseDelegated(r io.Reader, cc string) ([]string, int, uint64, error) {
	type rng struct{ lo, hi uint32 }
	var ranges []rng
	var records int
	var addresses uint64
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		f := strings.Split(sc.Text(), "|")
		if len(f) < 7 || f[1] != cc || f[2] != "ipv4" {
			continue
		}
		start, err := netip.ParseAddr(f[3])
		if err != nil || !start.Is4() {
			continue
		}
		count, err := strconv.ParseUint(f[4], 10, 32)
		if err != nil || count == 0 {
			continue
		}
		b := start.As4()
		lo := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		hi := uint64(lo) + count - 1
		if hi > 0xffffffff {
			continue
		}
		ranges = append(ranges, rng{lo, uint32(hi)})
		records++
		addresses += count
	}
	if err := sc.Err(); err != nil {
		return nil, 0, 0, err
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].lo < ranges[j].lo })
	var merged []rng
	for _, r := range ranges {
		if n := len(merged); n > 0 && uint64(r.lo) <= uint64(merged[n-1].hi)+1 {
			if r.hi > merged[n-1].hi {
				merged[n-1].hi = r.hi
			}
			continue
		}
		merged = append(merged, r)
	}
	var out []string
	for _, r := range merged {
		lo := uint64(r.lo)
		for lo <= uint64(r.hi) {
			size := 32
			if lo != 0 {
				size = bits.TrailingZeros32(uint32(lo))
			}
			for size > 0 && lo+(uint64(1)<<size)-1 > uint64(r.hi) {
				size--
			}
			a := netip.AddrFrom4([4]byte{byte(lo >> 24), byte(lo >> 16), byte(lo >> 8), byte(lo)})
			out = append(out, netip.PrefixFrom(a, 32-size).String())
			lo += uint64(1) << size
		}
	}
	return out, records, addresses, nil
}
