package server

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"webhook-diag/internal/config"
	"webhook-diag/internal/logging"
)

// Server wraps http.Server with configurable behavior
type Server struct {
	httpServer *http.Server
	listener   net.Listener
	handler    http.Handler
	tracker    *logging.ConnectionTracker
	reqLogger  *logging.RequestLogger
	logger     *slog.Logger
	cfg        *config.Config
	cfgMu      sync.RWMutex

	tlsCertFile string
	tlsKeyFile  string

	// For tracking connection IDs per connection
	connIDs sync.Map // map[net.Conn]uint64
}

// New creates a new server
func New(handler http.Handler, tracker *logging.ConnectionTracker, logger *slog.Logger, tlsCertFile, tlsKeyFile string) *Server {
	return &Server{
		handler:     handler,
		tracker:     tracker,
		logger:      logger,
		tlsCertFile: tlsCertFile,
		tlsKeyFile:  tlsKeyFile,
		reqLogger:   logging.NewRequestLogger(tracker, logger, true, true),
	}
}

// Configure applies configuration to the server
func (s *Server) Configure(cfg *config.Config) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.cfg = cfg

	// Update request logger settings
	s.reqLogger.SetLogHeaders(cfg.LogHeaders)
	s.reqLogger.SetLogTiming(cfg.LogTiming)

	s.logger.Info("server configured",
		"http_mode", cfg.HTTPMode,
		"idle_timeout", cfg.IdleTimeout,
		"read_timeout", cfg.ReadTimeout,
		"write_timeout", cfg.WriteTimeout,
		"tls_min_version", cfg.TLSMinVersion,
		"tls_session_tickets", cfg.TLSSessionTickets,
	)
}

// Start starts the server on the given address
func (s *Server) Start(addr string) error {
	s.cfgMu.RLock()
	cfg := s.cfg
	s.cfgMu.RUnlock()

	if cfg == nil {
		cfg = config.DefaultConfig()
	}

	// Create TLS config
	tlsConfig, err := s.createTLSConfig(cfg)
	if err != nil {
		return fmt.Errorf("failed to create TLS config: %w", err)
	}

	// Create wrapped handler that logs requests and injects connection ID
	wrappedHandler := s.wrapHandler(s.handler)

	// Create HTTP server
	s.httpServer = &http.Server{
		Addr:         addr,
		Handler:      wrappedHandler,
		TLSConfig:    tlsConfig,
		IdleTimeout:  cfg.IdleTimeout,
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
		ConnState:    s.connStateHandler(),
		ConnContext:  s.connContext(),
	}

	// Disable HTTP/2 if needed
	if cfg.HTTPMode != config.HTTPModeHTTP2 {
		s.httpServer.TLSNextProto = make(map[string]func(*http.Server, *tls.Conn, http.Handler))
		s.logger.Info("HTTP/2 disabled", "mode", cfg.HTTPMode)
	}

	// Create listener with TCP keepalive
	ln, err := s.createListener(addr, cfg)
	if err != nil {
		return fmt.Errorf("failed to create listener: %w", err)
	}
	s.listener = ln

	s.logger.Info("starting server",
		"addr", addr,
		"http_mode", cfg.HTTPMode,
	)

	// Start serving
	return s.httpServer.ServeTLS(ln, s.tlsCertFile, s.tlsKeyFile)
}

func (s *Server) createListener(addr string, cfg *config.Config) (net.Listener, error) {
	lc := net.ListenConfig{}

	if cfg.TCPKeepalive.Enabled {
		lc.KeepAlive = cfg.TCPKeepalive.Idle
		// Note: More granular keepalive control requires platform-specific syscalls
		// The KeepAlive field sets the initial keepalive interval
		s.logger.Info("TCP keepalive enabled",
			"idle", cfg.TCPKeepalive.Idle,
			"interval", cfg.TCPKeepalive.Interval,
			"count", cfg.TCPKeepalive.Count,
		)
	} else {
		lc.KeepAlive = -1 // Disable keepalive
		s.logger.Info("TCP keepalive disabled")
	}

	return lc.Listen(context.Background(), "tcp", addr)
}

func (s *Server) createTLSConfig(cfg *config.Config) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(s.tlsCertFile, s.tlsKeyFile)
	if err != nil {
		return nil, err
	}

	tlsConfig := &tls.Config{
		Certificates:     []tls.Certificate{cert},
		MinVersion:       parseTLSVersion(cfg.TLSMinVersion),
		SessionTicketsDisabled: !cfg.TLSSessionTickets,
	}

	s.logger.Info("TLS configured",
		"min_version", cfg.TLSMinVersion,
		"session_tickets", cfg.TLSSessionTickets,
	)

	return tlsConfig, nil
}

func (s *Server) connStateHandler() func(net.Conn, http.ConnState) {
	return func(conn net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			id := s.tracker.TrackConnection(conn)
			s.connIDs.Store(conn, id)

		case http.StateClosed, http.StateHijacked:
			if idVal, ok := s.connIDs.LoadAndDelete(conn); ok {
				s.tracker.CloseConnection(idVal.(uint64))
			}
		}
	}
}

func (s *Server) connContext() func(ctx context.Context, c net.Conn) context.Context {
	return func(ctx context.Context, c net.Conn) context.Context {
		// Connection ID won't be set yet at this point (StateNew happens after)
		// We'll look it up in the handler
		return ctx
	}
}

func (s *Server) wrapHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// Get connection ID from the underlying connection
		var connID uint64
		if r.TLS != nil {
			// Try to find connection ID by iterating (not ideal but works)
			s.connIDs.Range(func(key, value interface{}) bool {
				if conn, ok := key.(net.Conn); ok {
					if tcpAddr := conn.RemoteAddr(); tcpAddr != nil {
						// Match by remote address
						if tcpAddr.String() == r.RemoteAddr {
							connID = value.(uint64)
							return false
						}
					}
				}
				return true
			})
		}

		// Add connection ID to context
		ctx := logging.ContextWithConnID(r.Context(), connID)
		r = r.WithContext(ctx)

		// Log the request (skip if connection is ignored)
		if !s.tracker.IsIgnored(connID) {
			s.reqLogger.LogRequest(r, connID)
		}

		// Apply response delay if configured
		s.cfgMu.RLock()
		cfg := s.cfg
		s.cfgMu.RUnlock()

		if cfg != nil && cfg.ResponseDelay > 0 {
			s.logger.Debug("applying response delay", "delay", cfg.ResponseDelay)
			time.Sleep(cfg.ResponseDelay)
		}

		// Create response wrapper to capture status code and set headers
		rw := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}

		// Set connection headers based on mode
		if cfg != nil {
			switch cfg.HTTPMode {
			case config.HTTPModeHTTP11Close:
				rw.Header().Set("Connection", "close")
			case config.HTTPModeHTTP11KeepAlive:
				rw.Header().Set("Connection", "keep-alive")
				rw.Header().Set("Keep-Alive", fmt.Sprintf("timeout=%d, max=100", int(cfg.IdleTimeout.Seconds())))
			}
		}

		// Call the actual handler
		h.ServeHTTP(rw, r)

		// Log the response (skip if connection is ignored)
		if !s.tracker.IsIgnored(connID) {
			duration := time.Since(start)
			s.reqLogger.LogResponse(connID, rw.statusCode, duration, rw.Header())
		}
	})
}

// Shutdown gracefully shuts down the server
func (s *Server) Shutdown(ctx context.Context) error {
	if s.httpServer != nil {
		return s.httpServer.Shutdown(ctx)
	}
	return nil
}

// responseWriter wraps http.ResponseWriter to capture status code
type responseWriter struct {
	http.ResponseWriter
	statusCode int
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

func parseTLSVersion(version string) uint16 {
	switch version {
	case "1.0":
		return tls.VersionTLS10
	case "1.1":
		return tls.VersionTLS11
	case "1.2":
		return tls.VersionTLS12
	case "1.3":
		return tls.VersionTLS13
	default:
		return tls.VersionTLS12
	}
}
