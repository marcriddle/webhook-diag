package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"

	"webhook-diag/internal/logging"
)

var (
	scheme = runtime.NewScheme()
	codecs = serializer.NewCodecFactory(scheme)
)

func init() {
	_ = admissionv1.AddToScheme(scheme)
}

// WebhookHandler handles admission webhook requests
type WebhookHandler struct {
	logger  *slog.Logger
	tracker *logging.ConnectionTracker
}

// NewWebhookHandler creates a new webhook handler
func NewWebhookHandler(logger *slog.Logger, tracker *logging.ConnectionTracker) *WebhookHandler {
	return &WebhookHandler{
		logger:  logger,
		tracker: tracker,
	}
}

// ServeHTTP handles the admission webhook request
func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	connID, _ := logging.ConnIDFromContext(r.Context())

	// Read request body
	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.logger.Error("failed to read request body", "conn_id", connID, "error", err)
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}

	// Decode admission review
	var admissionReview admissionv1.AdmissionReview
	if _, _, err := codecs.UniversalDeserializer().Decode(body, nil, &admissionReview); err != nil {
		h.logger.Error("failed to decode admission review", "conn_id", connID, "error", err)
		http.Error(w, fmt.Sprintf("failed to decode admission review: %v", err), http.StatusBadRequest)
		return
	}

	// Log admission request details
	req := admissionReview.Request
	if req != nil {
		h.logger.Info("admission request",
			"conn_id", connID,
			"uid", req.UID,
			"kind", req.Kind.String(),
			"namespace", req.Namespace,
			"name", req.Name,
			"operation", req.Operation,
			"user", req.UserInfo.Username,
			"groups", req.UserInfo.Groups,
		)
	}

	// Always allow - this is a diagnostic webhook
	response := &admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "admission.k8s.io/v1",
			Kind:       "AdmissionReview",
		},
		Response: &admissionv1.AdmissionResponse{
			UID:     req.UID,
			Allowed: true,
			Result: &metav1.Status{
				Status:  "Success",
				Message: "allowed by webhook-diag (diagnostic webhook)",
			},
		},
	}

	// Encode response
	respBody, err := json.Marshal(response)
	if err != nil {
		h.logger.Error("failed to encode response", "conn_id", connID, "error", err)
		http.Error(w, fmt.Sprintf("failed to encode response: %v", err), http.StatusInternalServerError)
		return
	}

	h.logger.Info("admission response",
		"conn_id", connID,
		"uid", req.UID,
		"allowed", true,
	)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(respBody)
}

// HealthHandler handles health check requests
type HealthHandler struct {
	logger *slog.Logger
}

// NewHealthHandler creates a new health handler
func NewHealthHandler(logger *slog.Logger) *HealthHandler {
	return &HealthHandler{logger: logger}
}

// ServeHTTP handles health check requests
func (h *HealthHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"healthy"}`))
}

// StatsHandler returns connection statistics
type StatsHandler struct {
	tracker *logging.ConnectionTracker
	logger  *slog.Logger
}

// NewStatsHandler creates a new stats handler
func NewStatsHandler(tracker *logging.ConnectionTracker, logger *slog.Logger) *StatsHandler {
	return &StatsHandler{
		tracker: tracker,
		logger:  logger,
	}
}

// ServeHTTP handles stats requests
func (h *StatsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Check if detailed connection info is requested
	detailed := r.URL.Query().Get("detailed") == "true"

	stats := h.tracker.GetStats(detailed)

	respBody, err := json.MarshalIndent(stats, "", "  ")
	if err != nil {
		h.logger.Error("failed to encode stats", "error", err)
		http.Error(w, "failed to encode stats", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(respBody)
}

// MetricsHandler returns Prometheus-format metrics
type MetricsHandler struct {
	tracker *logging.ConnectionTracker
	logger  *slog.Logger
}

// NewMetricsHandler creates a new metrics handler
func NewMetricsHandler(tracker *logging.ConnectionTracker, logger *slog.Logger) *MetricsHandler {
	return &MetricsHandler{
		tracker: tracker,
		logger:  logger,
	}
}

// ServeHTTP handles metrics requests
func (h *MetricsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	stats := h.tracker.GetStats(false)

	metrics := fmt.Sprintf(`# HELP webhook_diag_connections_total Total number of connections
# TYPE webhook_diag_connections_total counter
webhook_diag_connections_total %d

# HELP webhook_diag_connections_active Current number of active connections
# TYPE webhook_diag_connections_active gauge
webhook_diag_connections_active %d

# HELP webhook_diag_requests_total Total number of requests
# TYPE webhook_diag_requests_total counter
webhook_diag_requests_total %d
`,
		stats.TotalConnections,
		stats.ActiveConnections,
		stats.TotalRequests,
	)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(metrics))
}
