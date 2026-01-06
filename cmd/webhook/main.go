package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"webhook-diag/internal/config"
	"webhook-diag/internal/handler"
	"webhook-diag/internal/logging"
	"webhook-diag/internal/server"
)

func main() {
	// Parse flags
	addr := flag.String("addr", ":8443", "Address to listen on")
	tlsCert := flag.String("tls-cert", "/etc/webhook/tls/tls.crt", "Path to TLS certificate")
	tlsKey := flag.String("tls-key", "/etc/webhook/tls/tls.key", "Path to TLS key")
	configPath := flag.String("config", "/etc/webhook/config/config.yaml", "Path to configuration file")
	ignoreIPs := flag.String("ignore-ips", "", "Comma-separated list of IPs to ignore (e.g., node IP for kubelet probes)")
	flag.Parse()

	// Also check environment variable for node IP
	nodeIP := os.Getenv("NODE_IP")
	var ignoreIPList []string
	if *ignoreIPs != "" {
		ignoreIPList = append(ignoreIPList, strings.Split(*ignoreIPs, ",")...)
	}
	if nodeIP != "" {
		ignoreIPList = append(ignoreIPList, nodeIP)
	}

	// Setup logger
	logHandler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	})
	logger := slog.New(logHandler)
	slog.SetDefault(logger)

	logger.Info("starting webhook-diag",
		"addr", *addr,
		"tls_cert", *tlsCert,
		"tls_key", *tlsKey,
		"config", *configPath,
	)

	// Create config manager
	cfgMgr, err := config.NewManager(*configPath, logger)
	if err != nil {
		logger.Error("failed to create config manager", "error", err)
		os.Exit(1)
	}

	// Start watching for config changes
	if err := cfgMgr.StartWatching(); err != nil {
		logger.Warn("failed to start config watcher", "error", err)
		// Continue anyway - config will just be static
	}

	// Create connection tracker
	tracker := logging.NewConnectionTracker(logger, ignoreIPList)

	// Create handlers
	webhookHandler := handler.NewWebhookHandler(logger, tracker)
	healthHandler := handler.NewHealthHandler(logger)
	statsHandler := handler.NewStatsHandler(tracker, logger)
	metricsHandler := handler.NewMetricsHandler(tracker, logger)

	// Setup routes
	mux := http.NewServeMux()
	mux.Handle("/validate", webhookHandler)
	mux.Handle("/healthz", healthHandler)
	mux.Handle("/readyz", healthHandler)
	mux.Handle("/stats", statsHandler)
	mux.Handle("/metrics", metricsHandler)

	// Create and configure server
	srv := server.New(mux, tracker, logger, *tlsCert, *tlsKey)
	srv.Configure(cfgMgr.Get())

	// Register for config changes
	cfgMgr.OnChange(func(cfg *config.Config) {
		srv.Configure(cfg)
		logger.Info("server reconfigured with new settings")
	})

	// Handle graceful shutdown
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Start server in goroutine
	serverErr := make(chan error, 1)
	go func() {
		if err := srv.Start(*addr); err != nil && err != http.ErrServerClosed {
			serverErr <- err
		}
		close(serverErr)
	}()

	// Wait for shutdown signal or server error
	select {
	case err := <-serverErr:
		if err != nil {
			logger.Error("server error", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	// Graceful shutdown with timeout
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("shutdown error", "error", err)
	}

	// Stop config watcher
	cfgMgr.Stop()

	// Log final stats
	stats := tracker.GetStats(false)
	logger.Info("final statistics",
		"total_connections", stats.TotalConnections,
		"total_requests", stats.TotalRequests,
	)

	logger.Info("shutdown complete")
}
