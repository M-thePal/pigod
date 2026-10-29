// pigod-repath runs a RePath client on a TUN device for pigod's agent. It
// reads a repath:// config from a file, serves the TUN through the session
// and leaves routing to pigod (as `repath-client -tun` does). It is built
// from the RePath core checkout next to pigod (see go.mod).
//
//	pigod-repath CONFIG-FILE [TUN-NAME]
package main

import (
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/RePath-Net/core/core"
	"github.com/RePath-Net/core/tun"
)

const mtu = 1500

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: pigod-repath CONFIG-FILE [TUN-NAME]")
		os.Exit(2)
	}
	name := "repath0"
	if len(os.Args) > 2 {
		name = os.Args[2]
	}
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := core.ParseConfig(string(raw))
	if err != nil {
		log.Fatal(err)
	}
	e, err := core.Start(core.Options{Config: cfg})
	if err != nil {
		log.Fatal(err)
	}
	dev, real, err := tun.Open(name, mtu)
	if err != nil {
		log.Fatalf("tun: %v", err)
	}
	if err := e.ServeTUN(dev, mtu); err != nil {
		log.Fatalf("tun: %v", err)
	}
	log.Printf("TUN %s -> %s over %s", real, cfg.Server, cfg.Transports)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	state := ""
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-sig:
			e.Stop()
			return
		case <-t.C:
			if st := e.Status(); st.State != state {
				state = st.State
				log.Printf("session %s %s", state, st.Err)
			}
		}
	}
}
