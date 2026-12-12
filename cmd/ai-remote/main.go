package main

import (
	"context"
	"flag"
	"fmt"
	"log"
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
	Version = "0.3.0"
	Commit  = "dev"
)

func main() {
	port := flag.Int("port", 7080, "Local Host P2P/LAN listening port for AI-Remote")
	bindAddr := flag.String("bind", "0.0.0.0", "Bind address (0.0.0.0 allows direct LAN connections)")
	configDir := flag.String("config-dir", "", "Custom configuration directory")
	relayURL := flag.String("relay", "", "Default WAN Relay Server URL (e.g. ws://relay-host:7090)")
	discoveryPort := flag.Int("discovery-port", discovery.DefaultDiscoveryPort, "UDP port for automatic LAN discovery")
	headless := flag.Bool("headless", false, "Run as background Host daemon without opening the Native Desktop GUI")
	enableWebUI := flag.Bool("web-ui", false, "Also serve localhost fallback Web UI on 127.0.0.1 (disabled by default in Native Desktop mode)")
	noOpenLegacy := flag.Bool("no-open", false, "Alias kept for seamless auto-update restart compatibility")
	forceVirtual := flag.Bool("virtual-screen", false, "Force interactive virtual desktop capture (useful for headless testing)")
	showVersion := flag.Bool("version", false, "Print AI-Remote version and exit")
	flag.Parse()

	_ = noOpenLegacy

	if *showVersion {
		fmt.Printf("AI-Remote Native Desktop %s (commit %s, %s/%s)\n", Version, Commit, runtime.GOOS, runtime.GOARCH)
		return
	}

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

	// Automatically fall back to headless daemon mode only on Linux servers with no X11/Wayland display attached
	runHeadless := *headless
	if !runHeadless && runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		runHeadless = true
	}

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("Host listener warning on %s: %v", listenAddr, err)
		}
	}()

	if runHeadless {
		cfg := authMgr.GetConfig()
		fmt.Printf("AI-Remote Headless Host Daemon v%s (%s) | ID: %s | PIN: %s\n",
			Version, Commit, auth.FormatID(cfg.DeviceID), cfg.SessionPIN)
		<-ctx.Done()
	} else {
		// Launch pure Native Desktop GUI (OpenGL window + System Tray, zero browser/website needed!)
		gui.Run(ctx, node)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}
