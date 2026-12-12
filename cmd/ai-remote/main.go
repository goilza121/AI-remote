package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/goilza121/AI-remote/internal/agent"
	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/discovery"
	"github.com/goilza121/AI-remote/internal/ui"
	"github.com/goilza121/AI-remote/internal/updater"
)

var (
	Version = "0.2.0"
	Commit  = "dev"
)

func main() {
	port := flag.Int("port", 7080, "Local HTTP/WebSocket port for AI-Remote Unified Host & Controller")
	bindAddr := flag.String("bind", "0.0.0.0", "Bind address (0.0.0.0 allows direct LAN connections)")
	configDir := flag.String("config-dir", "", "Custom configuration directory")
	relayURL := flag.String("relay", "", "Default WAN Relay Server URL (e.g. ws://relay-host:7090)")
	discoveryPort := flag.Int("discovery-port", discovery.DefaultDiscoveryPort, "UDP port for automatic LAN discovery")
	noBrowser := flag.Bool("no-open", false, "Do not automatically launch desktop app window on startup")
	forceVirtual := flag.Bool("virtual-screen", false, "Force interactive virtual desktop capture (useful for headless testing)")
	showVersion := flag.Bool("version", false, "Print AI-Remote version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("AI-Remote %s (commit %s, %s/%s)\n", Version, Commit, runtime.GOOS, runtime.GOARCH)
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
	mux.Handle("/", node.ProtectLocalUI(ui.Handler()))

	listenAddr := fmt.Sprintf("%s:%d", *bindAddr, *port)
	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	cfg := authMgr.GetConfig()
	localAppURL := fmt.Sprintf("http://127.0.0.1:%d", *port)
	fmt.Println("============================================================")
	fmt.Printf("  AI-Remote Unified (Host + Controller) %s\n", Version)
	fmt.Println("============================================================")
	fmt.Printf("  Device ID     : %s\n", auth.FormatID(cfg.DeviceID))
	fmt.Printf("  One-Time PIN  : %s\n", cfg.SessionPIN)
	fmt.Printf("  App UI URL    : %s\n", localAppURL)
	if cfg.RelayURL != "" {
		fmt.Printf("  WAN Relay     : %s\n", cfg.RelayURL)
	}
	fmt.Println("============================================================")

	if !*noBrowser {
		go func() {
			time.Sleep(450 * time.Millisecond)
			launchNativeAppWindow(localAppURL)
		}()
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Server exited: %v", err)
	}
}

// launchNativeAppWindow opens a chromeless desktop app window (Edge/Chrome --app mode) or falls back to default browser.
func launchNativeAppWindow(appURL string) {
	switch runtime.GOOS {
	case "windows":
		// Prefer Edge/Chrome chromeless native window mode on Windows
		for _, bin := range []string{"msedge", "chrome"} {
			if path, err := exec.LookPath(bin); err == nil {
				_ = exec.Command(path, "--app="+appURL, "--window-size=1280,820").Start()
				return
			}
		}
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", appURL).Start()

	case "darwin":
		_ = exec.Command("open", appURL).Start()

	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		for _, bin := range []string{"google-chrome", "chromium", "chromium-browser", "brave-browser"} {
			if path, err := exec.LookPath(bin); err == nil {
				_ = exec.Command(path, "--app="+appURL, "--window-size=1280,820").Start()
				return
			}
		}
		if path, err := exec.LookPath("xdg-open"); err == nil {
			_ = exec.Command(path, appURL).Start()
		}
	}
}
