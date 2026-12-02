package master

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
	"meridian/internal/selfupdate"
	"meridian/web"
)

// Run is the shared Master entry point for source and release builds.
func Run(appVersion string) {
	if handled, err := internal.RunCommandLine(os.Args[1:], os.Stdin, os.Stdout, appVersion); handled {
		if err != nil {
			fmt.Fprintf(os.Stderr, "meridian: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := internal.ValidatePanelEnvironment(); err != nil {
		log.Fatal(err)
	}
	maxConnections, err := listenerlimit.Parse(os.Getenv("MAX_CONNECTIONS"))
	if err != nil {
		log.Fatal(err)
	}

	port := 9090
	dbPath := "meridian.db"
	if internal.JWTSecretEphemeral {
		log.Printf("JWT_SECRET not set; generated an ephemeral signing secret for this process. Set JWT_SECRET explicitly for stable sessions.")
	}

	if v := os.Getenv("PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			log.Fatal("PORT must be an integer between 1 and 65535")
		}
		port = p
	}
	if v := os.Getenv("DB_PATH"); v != "" {
		dbPath = v
	}

	routePrefix := "/s"
	if v := os.Getenv("ROUTE_PREFIX"); v != "" {
		routePrefix = v
	}
	if validated, err := internal.ValidateRoutePrefix(routePrefix); err != nil {
		log.Fatalf("invalid route prefix: %v", err)
	} else {
		routePrefix = validated
	}

	// Command line args
	for i, arg := range os.Args[1:] {
		switch arg {
		case "--port", "-p":
			if i+1 < len(os.Args)-1 {
				if p, err := strconv.Atoi(os.Args[i+2]); err == nil {
					port = p
				}
			}
		case "--db":
			if i+1 < len(os.Args)-1 {
				dbPath = os.Args[i+2]
			}
		}
	}

	db, err := internal.OpenDB(dbPath)
	if err != nil {
		log.Fatalf("failed to open database: %v", err)
	}
	defer db.Close()

	pm := internal.NewProxyManager(db)
	loadedSiteCount, err := pm.StartAllEnabled()
	if err != nil {
		log.Fatalf("failed to load sites: %v", err)
	}

	// Traffic flush goroutine with context
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := pm.FlushTrafficContext(ctx); err != nil && ctx.Err() == nil {
					log.Printf("[traffic] %v", err)
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	setupToken := ""
	userCount, err := db.UserCount()
	if err != nil {
		log.Fatalf("failed to count users: %v", err)
	}
	if userCount == 0 {
		setupToken = strings.TrimSpace(os.Getenv("SETUP_TOKEN"))
		if setupToken == "" {
			setupToken, err = internal.GenerateSetupToken()
			if err != nil {
				log.Fatalf("failed to generate initial setup token: %v", err)
			}
		}
		log.Printf("Initial setup token: %s", setupToken)
	}

	trustedProxies, err := internal.ParseTrustedProxyCIDRs(os.Getenv("TRUSTED_PROXY_CIDRS"))
	if err != nil {
		log.Fatalf("invalid trusted proxy configuration: %v", err)
	}
	pm.SetTrustedProxies(trustedProxies)

	relayToken := strings.TrimSpace(os.Getenv("RELAY_TOKEN"))
	if relayToken == "" {
		log.Printf("RELAY_TOKEN not set; relay API is disabled. Set RELAY_TOKEN to enable relay nodes.")
	}

	// GeoLite2 databases (City + ASN) next to the binary; auto-downloaded when
	// missing. GEOLITE_DB_DIR overrides the directory, GEOLITE_DISABLE=1 skips.
	var geolite *internal.GeoLite
	if os.Getenv("GEOLITE_DISABLE") != "1" {
		geolite = internal.OpenGeoLite(os.Getenv("GEOLITE_DB_DIR"))
		defer geolite.Close()
	}

	app := &internal.App{
		DB:             db,
		PM:             pm,
		SetupToken:     setupToken,
		RoutePrefix:    routePrefix,
		RelayToken:     relayToken,
		TrustedProxies: trustedProxies,
		GeoLite:        geolite,
		Version:        appVersion,
		Releases:       selfupdate.New(),
	}

	staticFS, err := fs.Sub(web.StaticFiles, "static")
	if err != nil {
		log.Fatalf("failed to initialize embedded files: %v", err)
	}

	accessLogPath := os.Getenv("ACCESS_LOG")
	if accessLogPath == "" {
		accessLogPath = "access.log"
	}
	accessLogFile, accessLogWriter, err := internal.OpenAccessLog(accessLogPath)
	if err != nil {
		log.Fatalf("failed to open access log: %v", err)
	}
	if accessLogFile != nil {
		defer accessLogFile.Close()
		log.Printf("Access log: %s (+ stdout)", accessLogPath)
	}

	router := internal.SetupRouter(app, pm, staticFS, accessLogWriter)

	addr, err := internal.PanelListenAddress(os.Getenv("PANEL_BIND_ADDR"), port)
	if err != nil {
		log.Fatalf("invalid panel listen address: %v", err)
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("server failed: %v", err)
	}
	srv := &http.Server{
		Addr:           addr,
		Handler:        router,
		ReadTimeout:    30 * time.Second,
		WriteTimeout:   0, // no write timeout for streaming
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 64 << 10,
	}

	log.Println("============================================================")
	log.Printf("  Meridian Master %s", appVersion)
	log.Printf("  Listening on: http://%s", addr)
	if maxConnections > 0 {
		log.Printf("  TCP connection limit: %d", maxConnections)
	}
	log.Printf("  Route prefix: %s", routePrefix)
	log.Printf("  Sites loaded: %d (%d running)", loadedSiteCount, pm.GetRunningCount())
	if relayToken != "" {
		log.Println("  Relay API:    enabled (RELAY_TOKEN set)")
	}
	log.Println("============================================================")

	// Signal handling for graceful shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	go func() {
		if err := srv.Serve(listenerlimit.Wrap(listener, maxConnections)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server failed: %v", err)
		}
	}()

	<-sigCh
	log.Println("Received shutdown signal, stopping Meridian Master...")

	go func() {
		<-sigCh
		log.Println("Forced shutdown")
		os.Exit(1)
	}()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := pm.ShutdownHTTP(shutdownCtx, srv); err != nil {
		log.Printf("HTTP server shutdown: %v", err)
	}
	shutdownCancel()
	cancel()
	<-flushDone

	// A forced HTTP close cancels active requests; give those handlers time
	// to finish accounting without consuming the final SQLite write budget.
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	if err := pm.WaitForDrain(drainCtx); err != nil {
		log.Printf("shutdown proxy drain: %v", err)
	}
	drainCancel()
	finalCtx, finalCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer finalCancel()
	if err := pm.FlushTrafficContext(finalCtx); err != nil {
		log.Printf("shutdown traffic flush: %v", err)
	}

	log.Println("Meridian Master stopped cleanly")
}
