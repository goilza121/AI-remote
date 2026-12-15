package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/goilza121/AI-remote/internal/agent"
	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/discovery"
	"github.com/goilza121/AI-remote/internal/gui"
	"github.com/goilza121/AI-remote/internal/ui"
	"github.com/goilza121/AI-remote/internal/updater"
)

var (
	Version = "0.4.1"
	Commit  = "dev"
)

func main() {
	port := flag.Int("port", 7080, "Local Host P2P/LAN listening port for AI-Remote")
	bindAddr := flag.String("bind", "0.0.0.0", "Bind address (0.0.0.0 allows direct LAN connections)")
	configDir := flag.String("config-dir", "", "Custom configuration directory")
	relayURL := flag.String("relay", "", "Default WAN Relay Server URL (e.g. ws://relay-host:7090)")
	discoveryPort := flag.Int("discovery-port", discovery.DefaultDiscoveryPort, "UDP port for automatic LAN discovery")
	headless := flag.Bool("headless", false, "Run as background Host daemon without opening the Native Desktop GUI")
	enableWebUI := flag.Bool("web-ui", false, "Also serve localhost fallback Web UI on 127.0.0.1")
	noOpenLegacy := flag.Bool("no-open", false, "Alias kept for seamless auto-update restart compatibility")
	waitRestart := flag.Bool("wait-restart", false, "Wait briefly for previous instance to exit during self-update")
	forceVirtual := flag.Bool("virtual-screen", false, "Force interactive virtual desktop capture (useful for headless testing)")
	showVersion := flag.Bool("version", false, "Print AI-Remote version and exit")
	flag.Parse()

	_ = noOpenLegacy

	if *showVersion {
		fmt.Printf("AI-Remote Native Desktop %s (commit %s, %s/%s)\n", Version, Commit, runtime.GOOS, runtime.GOARCH)
		return
	}

	if *waitRestart {
		time.Sleep(850 * time.Millisecond)
	}

	// Ensure no older background/tray v0.3.0 instance stays alive holding port 7080!
	terminateOtherInstances(*port)

	authMgr, err := auth.LoadOrCreate(*configDir, *relayURL)
	if err != nil {
		log.Fatalf("Failed to initialize AI-Remote identity: %v", err)
	}
	if *relayURL != "" && authMgr.GetConfig().RelayURL != *relayURL {
		cfg := authMgr.GetConfig()
		_ = authMgr.UpdateSettings(cfg.Alias, *relayURL, cfg.Permissions, cfg.RequireApproval, cfg.AutoRotatePIN)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	node := agent.NewNode(authMgr, *port, *discoveryPort, *forceVirtual)
	node.SetUpdater(updater.NewService(updater.BuildMeta{
		Version: Version,
		Commit:  Commit,
		Repo:    updater.DefaultRepo,
	}))
	node.Start(ctx)

	mux := http.NewServeMux()
	node.RegisterRoutes(mux)
	if *enableWebUI {
		mux.Handle("/", node.ProtectLocalUI(ui.Handler()))
	}

	listenAddr := fmt.Sprintf("%s:%d", *bindAddr, *port)
	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Bind listener with automatic retry so port 7080 is guaranteed to belong to THIS new process
	var ln net.Listener
	for attempt := 0; attempt < 15; attempt++ {
		ln, err = net.Listen("tcp", listenAddr)
		if err == nil {
			break
		}
		terminateOtherInstances(*port)
		time.Sleep(250 * time.Millisecond)
	}

	runHeadless := *headless
	if !runHeadless && runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		runHeadless = true
	}

	if ln != nil {
		go func() {
			if sErr := srv.Serve(ln); sErr != nil && sErr != http.ErrServerClosed {
				log.Printf("Host server error on %s: %v", listenAddr, sErr)
			}
		}()
	} else {
		log.Printf("Could not bind %s after retries: %v", listenAddr, err)
	}

	if runHeadless {
		cfg := authMgr.GetConfig()
		fmt.Printf("AI-Remote Headless Host Daemon v%s (%s) | ID: %s | PIN: %s\n",
			Version, Commit, auth.FormatID(cfg.DeviceID), cfg.SessionPIN)
		<-ctx.Done()
	} else {
		gui.Run(ctx, node)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}
