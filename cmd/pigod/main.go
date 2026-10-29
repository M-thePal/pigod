// pigod: a Raspberry Pi VPN gateway.
//
//	pigod agent        root daemon: tunnels, routing, failover, control API
//	pigod web [addr]   LAN dashboard (unprivileged)
//	pigod ctl ...      command line client
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"pigod/internal/agent"
	"pigod/internal/config"
	"pigod/internal/ctl"
	"pigod/internal/web"
)

var version = "dev"

func main() {
	// journald adds timestamps; keep lines short.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && len(groups) == 0 {
				return slog.Attr{}
			}
			return a
		},
	})))
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: pigod agent | web [addr] | ctl <command> | version")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "agent":
		cfg, err := config.LoadConfig()
		if err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			os.Exit(1)
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		if err := agent.New(cfg).Run(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "agent:", err)
			os.Exit(1)
		}
	case "web":
		os.Exit(web.Main(os.Args[2:]))
	case "ctl":
		os.Exit(ctl.Main(os.Args[2:]))
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintln(os.Stderr, "unknown command", os.Args[1])
		os.Exit(2)
	}
}
