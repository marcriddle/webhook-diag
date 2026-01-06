package logging

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// contextKey is a custom type for context keys
type contextKey string

const (
	connIDKey contextKey = "connID"
)

// ConnectionInfo holds information about a TCP connection
type ConnectionInfo struct {
	ID            uint64
	RemoteAddr    string
	LocalAddr     string
	CreatedAt     time.Time
	RequestCount  atomic.Int64
	BytesRead     atomic.Int64
	BytesWritten  atomic.Int64
	TLSVersion    string
	TLSCipherSuite string
	TLSResumed    bool
	TLSServerName string
	LastActive    atomic.Value // time.Time
	Closed        bool
	ClosedAt      time.Time
	Ignored       bool // true if this connection should not be logged
}

// ConnectionTracker tracks all active connections
type ConnectionTracker struct {
	connections sync.Map // map[uint64]*ConnectionInfo
	nextID      atomic.Uint64
	logger      *slog.Logger
	ignoreIPs   map[string]bool // IPs to ignore (e.g., node IP for kubelet probes)

	// Stats
	totalConnections  atomic.Uint64
	activeConnections atomic.Int64
	totalRequests     atomic.Uint64
}

// NewConnectionTracker creates a new connection tracker
func NewConnectionTracker(logger *slog.Logger, ignoreIPs []string) *ConnectionTracker {
	ignore := make(map[string]bool)
	for _, ip := range ignoreIPs {
		if ip != "" {
			ignore[ip] = true
			logger.Info("ignoring connections from IP", "ip", ip)
		}
	}
	return &ConnectionTracker{
		logger:    logger,
		ignoreIPs: ignore,
	}
}

// shouldIgnore checks if a remote address should be ignored
func (ct *ConnectionTracker) shouldIgnore(remoteAddr string) bool {
	if len(ct.ignoreIPs) == 0 {
		return false
	}
	// Extract IP from host:port
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	return ct.ignoreIPs[host]
}

// TrackConnection registers a new connection and returns its ID
func (ct *ConnectionTracker) TrackConnection(conn net.Conn) uint64 {
	id := ct.nextID.Add(1)
	remoteAddr := conn.RemoteAddr().String()

	info := &ConnectionInfo{
		ID:         id,
		RemoteAddr: remoteAddr,
		LocalAddr:  conn.LocalAddr().String(),
		CreatedAt:  time.Now(),
		Ignored:    ct.shouldIgnore(remoteAddr),
	}
	info.LastActive.Store(time.Now())

	// Extract TLS info if available
	if tlsConn, ok := conn.(*tls.Conn); ok {
		state := tlsConn.ConnectionState()
		info.TLSVersion = tlsVersionString(state.Version)
		info.TLSCipherSuite = tls.CipherSuiteName(state.CipherSuite)
		info.TLSResumed = state.DidResume
		info.TLSServerName = state.ServerName
	}

	ct.connections.Store(id, info)
	ct.totalConnections.Add(1)
	ct.activeConnections.Add(1)

	if !info.Ignored {
		ct.logger.Info("new connection",
			"conn_id", id,
			"remote_addr", info.RemoteAddr,
			"local_addr", info.LocalAddr,
			"tls_version", info.TLSVersion,
			"tls_cipher", info.TLSCipherSuite,
			"tls_resumed", info.TLSResumed,
			"tls_server_name", info.TLSServerName,
		)
	}

	return id
}

// GetConnection returns connection info by ID
func (ct *ConnectionTracker) GetConnection(id uint64) *ConnectionInfo {
	if info, ok := ct.connections.Load(id); ok {
		return info.(*ConnectionInfo)
	}
	return nil
}

// IncrementRequestCount increments the request count for a connection
func (ct *ConnectionTracker) IncrementRequestCount(id uint64) int64 {
	if info := ct.GetConnection(id); info != nil {
		count := info.RequestCount.Add(1)
		info.LastActive.Store(time.Now())
		ct.totalRequests.Add(1)
		return count
	}
	return 0
}

// CloseConnection marks a connection as closed
func (ct *ConnectionTracker) CloseConnection(id uint64) {
	if info := ct.GetConnection(id); info != nil {
		info.Closed = true
		info.ClosedAt = time.Now()
		ct.activeConnections.Add(-1)

		if !info.Ignored {
			duration := info.ClosedAt.Sub(info.CreatedAt)
			ct.logger.Info("connection closed",
				"conn_id", id,
				"remote_addr", info.RemoteAddr,
				"duration", duration,
				"request_count", info.RequestCount.Load(),
				"tls_resumed", info.TLSResumed,
			)
		}
	}
}

// IsIgnored returns true if the connection should not be logged
func (ct *ConnectionTracker) IsIgnored(id uint64) bool {
	if info := ct.GetConnection(id); info != nil {
		return info.Ignored
	}
	return false
}

// Stats returns current connection statistics
type Stats struct {
	TotalConnections  uint64                   `json:"total_connections"`
	ActiveConnections int64                    `json:"active_connections"`
	TotalRequests     uint64                   `json:"total_requests"`
	Connections       []ConnectionStats        `json:"connections,omitempty"`
}

type ConnectionStats struct {
	ID            uint64    `json:"id"`
	RemoteAddr    string    `json:"remote_addr"`
	CreatedAt     time.Time `json:"created_at"`
	Age           string    `json:"age"`
	RequestCount  int64     `json:"request_count"`
	TLSVersion    string    `json:"tls_version"`
	TLSCipherSuite string   `json:"tls_cipher_suite"`
	TLSResumed    bool      `json:"tls_resumed"`
	Closed        bool      `json:"closed"`
}

func (ct *ConnectionTracker) GetStats(includeConnections bool) Stats {
	stats := Stats{
		TotalConnections:  ct.totalConnections.Load(),
		ActiveConnections: ct.activeConnections.Load(),
		TotalRequests:     ct.totalRequests.Load(),
	}

	if includeConnections {
		ct.connections.Range(func(key, value interface{}) bool {
			info := value.(*ConnectionInfo)
			stats.Connections = append(stats.Connections, ConnectionStats{
				ID:            info.ID,
				RemoteAddr:    info.RemoteAddr,
				CreatedAt:     info.CreatedAt,
				Age:           time.Since(info.CreatedAt).String(),
				RequestCount:  info.RequestCount.Load(),
				TLSVersion:    info.TLSVersion,
				TLSCipherSuite: info.TLSCipherSuite,
				TLSResumed:    info.TLSResumed,
				Closed:        info.Closed,
			})
			return true
		})
	}

	return stats
}

// RequestLogger logs individual requests with timing
type RequestLogger struct {
	tracker    *ConnectionTracker
	logger     *slog.Logger
	logHeaders bool
	logTiming  bool
}

// NewRequestLogger creates a new request logger
func NewRequestLogger(tracker *ConnectionTracker, logger *slog.Logger, logHeaders, logTiming bool) *RequestLogger {
	return &RequestLogger{
		tracker:    tracker,
		logger:     logger,
		logHeaders: logHeaders,
		logTiming:  logTiming,
	}
}

// SetLogHeaders enables/disables header logging
func (rl *RequestLogger) SetLogHeaders(enabled bool) {
	rl.logHeaders = enabled
}

// SetLogTiming enables/disables timing logging
func (rl *RequestLogger) SetLogTiming(enabled bool) {
	rl.logTiming = enabled
}

// LogRequest logs details about an incoming request
func (rl *RequestLogger) LogRequest(r *http.Request, connID uint64) {
	reqCount := rl.tracker.IncrementRequestCount(connID)
	connInfo := rl.tracker.GetConnection(connID)

	attrs := []any{
		"conn_id", connID,
		"request_num", reqCount,
		"method", r.Method,
		"path", r.URL.Path,
		"remote_addr", r.RemoteAddr,
		"proto", r.Proto,
		"content_length", r.ContentLength,
	}

	if connInfo != nil {
		attrs = append(attrs,
			"conn_reused", reqCount > 1,
			"tls_resumed", connInfo.TLSResumed,
		)
	}

	if rl.logHeaders {
		headers := make(map[string]string)
		for k, v := range r.Header {
			if len(v) > 0 {
				headers[k] = v[0]
			}
		}
		if headersJSON, err := json.Marshal(headers); err == nil {
			attrs = append(attrs, "headers", string(headersJSON))
		}
	}

	rl.logger.Info("request received", attrs...)
}

// LogResponse logs details about the response
func (rl *RequestLogger) LogResponse(connID uint64, statusCode int, duration time.Duration, responseHeaders http.Header) {
	attrs := []any{
		"conn_id", connID,
		"status", statusCode,
	}

	if rl.logTiming {
		attrs = append(attrs, "duration_ms", duration.Milliseconds())
	}

	if rl.logHeaders {
		headers := make(map[string]string)
		for k, v := range responseHeaders {
			if len(v) > 0 {
				headers[k] = v[0]
			}
		}
		if headersJSON, err := json.Marshal(headers); err == nil {
			attrs = append(attrs, "response_headers", string(headersJSON))
		}
	}

	rl.logger.Info("response sent", attrs...)
}

// ConnStateHandler returns a function to handle connection state changes
func (ct *ConnectionTracker) ConnStateHandler() func(net.Conn, http.ConnState) {
	connIDs := sync.Map{} // map[net.Conn]uint64

	return func(conn net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			id := ct.TrackConnection(conn)
			connIDs.Store(conn, id)

		case http.StateClosed, http.StateHijacked:
			if idVal, ok := connIDs.LoadAndDelete(conn); ok {
				ct.CloseConnection(idVal.(uint64))
			}
		}
	}
}

// GetConnIDFromConn retrieves connection ID from connection
// This requires a different approach since we can't easily map net.Conn to ID in handlers
// We'll use a context-based approach instead

// ContextWithConnID adds connection ID to context
func ContextWithConnID(ctx context.Context, connID uint64) context.Context {
	return context.WithValue(ctx, connIDKey, connID)
}

// ConnIDFromContext retrieves connection ID from context
func ConnIDFromContext(ctx context.Context) (uint64, bool) {
	id, ok := ctx.Value(connIDKey).(uint64)
	return id, ok
}

func tlsVersionString(version uint16) string {
	switch version {
	case tls.VersionTLS10:
		return "TLS 1.0"
	case tls.VersionTLS11:
		return "TLS 1.1"
	case tls.VersionTLS12:
		return "TLS 1.2"
	case tls.VersionTLS13:
		return "TLS 1.3"
	default:
		return fmt.Sprintf("unknown (0x%04x)", version)
	}
}
