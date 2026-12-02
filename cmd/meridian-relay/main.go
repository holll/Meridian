package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"meridian/internal"
	"meridian/internal/listenerlimit"
	"meridian/internal/relay"
)

var appVersion = "v1.6.0"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v") {
		fmt.Println(appVersion)
		return
	}

	maxConnections, err := listenerlimit.Parse(os.Getenv("MAX_CONNECTIONS"))
	if err != nil {
		log.Fatal(err)
	}

	masterURL := strings.TrimSpace(os.Getenv("MASTER_URL"))
	if masterURL == "" {
		log.Fatal("MASTER_URL is required (e.g. https://panel.example.com)")
	}
	relayToken := strings.TrimSpace(os.Getenv("RELAY_TOKEN"))
	if relayToken == "" {
		log.Fatal("RELAY_TOKEN is required")
	}
	relayName := strings.TrimSpace(os.Getenv("RELAY_NAME"))
	if relayName == "" {
		relayName = "relay-default"
	}
	isp := strings.TrimSpace(os.Getenv("RELAY_ISP"))
	accessLogReport := os.Getenv("ACCESS_LOG_REPORT") != "0" // default on

	port := 9091
	if v := os.Getenv("PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			log.Fatalf("PORT must be an integer between 1 and 65535, got %q", v)
		}
		port = p
	}

	bindAddr := strings.TrimSpace(os.Getenv("PANEL_BIND_ADDR"))
	if bindAddr == "" {
		bindAddr = "0.0.0.0"
	}
	if net.ParseIP(bindAddr) == nil {
		log.Fatalf("PANEL_BIND_ADDR must be an IP address, got %q", bindAddr)
	}
	addr := net.JoinHostPort(bindAddr, strconv.Itoa(port))

	// Relay uses no database — pass nil.
	pm := internal.NewProxyManager(nil)

	// Trusted proxy CIDRs for real client IP detection in access logs.
	trustedProxies, err := internal.ParseTrustedProxyCIDRs(os.Getenv("TRUSTED_PROXY_CIDRS"))
	if err != nil {
		log.Fatalf("invalid TRUSTED_PROXY_CIDRS: %v", err)
	}
	pm.SetTrustedProxies(trustedProxies)

	syncer := relay.NewSyncer(relay.Config{
		MasterURL:        masterURL,
		RelayToken:       relayToken,
		RelayName:        relayName,
		ISP:              isp,
		Version:          appVersion,
		AccessLogEnabled: accessLogReport,
	}, pm)

	// Initial synchronous sync: fetches sites + route_prefix from Master before
	// starting the HTTP server. If Master is unreachable, we log a warning and
	// continue — the background loop will retry every 30 s.
	log.Println("[relay] performing initial config sync...")
	syncer.Sync()
	routePrefix := syncer.RoutePrefix()
	log.Printf("[relay] route_prefix from master: %q", routePrefix)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		syncer.Run(ctx)
	}()

	// Minimal HTTP server: just proxy routing, no panel, no auth.
	// The ProxyManager publishes global prefix and site routes together.
	mux := http.NewServeMux()
	// Health check on the same port (does not enter proxy access logs).
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		health := syncer.Health(time.Now())
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if !health.Ready {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(health)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !pm.TryServeRelay(w, r) {
			http.NotFound(w, r)
		}
	})

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("relay server failed: %v", err)
	}
	srv := &http.Server{
		Addr:           addr,
		Handler:        mux,
		ReadTimeout:    30 * time.Second,
		WriteTimeout:   0,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 64 << 10,
	}

	log.Println("============================================================")
	log.Printf("  Meridian Relay %s", appVersion)
	log.Printf("  Node name:    %s", relayName)
	if isp != "" {
		log.Printf("  ISP:          %s", isp)
	}
	log.Printf("  Master:       %s", masterURL)
	log.Printf("  Listening on: http://%s", addr)
	if maxConnections > 0 {
		log.Printf("  TCP connection limit: %d", maxConnections)
	}
	log.Printf("  Route prefix: %s (from master)", routePrefix)
	log.Println("============================================================")

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	go func() {
		if err := srv.Serve(listenerlimit.Wrap(listener, maxConnections)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("relay server failed: %v", err)
		}
	}()

	<-sigCh
	log.Println("Received shutdown signal, stopping Meridian Relay...")

	go func() {
		<-sigCh
		log.Println("Forced shutdown")
		os.Exit(1)
	}()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := pm.ShutdownHTTP(shutdownCtx, srv); err != nil {
		log.Printf("relay HTTP server shutdown: %v", err)
	}
	shutdownCancel()
	cancel()
	<-syncDone

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	if err := pm.WaitForDrain(drainCtx); err != nil {
		log.Printf("relay proxy drain: %v", err)
	}
	drainCancel()
	finalCtx, finalCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer finalCancel()
	if err := syncer.Flush(finalCtx); err != nil {
		log.Printf("relay shutdown flush: %v", err)
	}

	log.Println("Meridian Relay stopped cleanly")
}
