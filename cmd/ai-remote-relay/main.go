package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/goilza121/AI-remote/internal/relay"
)

func main() {
	port := flag.Int("port", 7090, "Port for AI-Remote WAN Signaling & Tunnel Relay Server")
	bind := flag.String("bind", "0.0.0.0", "Bind address")
	token := flag.String("token", os.Getenv("AI_REMOTE_RELAY_TOKEN"), "Optional shared secret token required by clients (X-Relay-Token or ?auth=)")
	flag.Parse()

	relaySrv := relay.NewServer()
	if strings.TrimSpace(*token) != "" {
		relaySrv.SetAuthToken(*token)
		fmt.Println("AI-Remote WAN Relay auth token enforcement: ENABLED")
	}
	mux := http.NewServeMux()
	relaySrv.RegisterRoutes(mux)

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":       "ok",
			"online_hosts": len(relaySrv.OnlinePeers("")),
		})
	})

	addr := fmt.Sprintf("%s:%d", *bind, *port)
	fmt.Printf("AI-Remote WAN Relay Server listening on %s\n", addr)

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}
