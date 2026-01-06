# webhook-diag

A diagnostic Kubernetes ValidatingAdmissionWebhook for troubleshooting connection behavior between the Kubernetes API server and webhook endpoints.

## Purpose

When debugging webhook connectivity issues (timeouts, connection reuse problems, TLS issues), it's often unclear whether problems stem from the API server, the webhook, or the network. webhook-diag provides detailed visibility into:

- TCP connection lifecycle (new connections, reuse, closure)
- TLS handshake details (version, cipher suite, session resumption)
- HTTP protocol behavior (HTTP/2 vs HTTP/1.1, keep-alive)
- Request/response timing
- Connection statistics

The webhook always allows all requests—it's purely diagnostic and safe to deploy alongside production webhooks.

## Quick Start

### Prerequisites

- Kubernetes cluster with kubectl access
- cert-manager installed (for TLS certificates)
- Access to a container registry (default: docker.otenv.com)

### Build and Deploy

```bash
# Build and push the image
./scripts/build.sh

# Update the image tag in manifests/deployment.yaml, then deploy
./scripts/deploy.sh
```

### View Logs

```bash
# Stream logs
kubectl logs -f -l app=webhook-diag -n infra

# Or use the helper script with pretty-printing
./scripts/watch-logs.sh

# Filter for specific patterns
./scripts/watch-logs.sh --filter "connection closed"
```

### Generate Test Traffic

```bash
# Create 10 ConfigMaps to trigger webhook calls
./scripts/test-webhook.sh default 10 1
```

## Configuration

Configuration is via YAML file, mounted as a ConfigMap. Changes are hot-reloaded without restart.

Edit `manifests/configmap.yaml` or update the ConfigMap directly:

```yaml
# HTTP Protocol Mode
# "http2" - Default, multiplexed connections
# "http11-keepalive" - HTTP/1.1 with persistent connections
# "http11-close" - HTTP/1.1 with Connection: close
httpMode: "http2"

# TCP Keepalive Settings
tcpKeepalive:
  enabled: true
  idle: 15s      # Time before first keepalive probe
  interval: 15s  # Time between probes
  count: 9       # Probes before connection is dead

# Response Behavior
responseDelay: 0ms      # Artificial delay (for timeout testing)
idleTimeout: 60s        # Server idle timeout
readTimeout: 10s
writeTimeout: 10s

# TLS Settings
tlsMinVersion: "1.2"    # "1.0", "1.1", "1.2", "1.3"
tlsSessionTickets: true # TLS session resumption

# Logging
logHeaders: true        # Log request/response headers
logTiming: true         # Log timing breakdown
```

Apply changes:
```bash
kubectl apply -f manifests/configmap.yaml
```

## Endpoints

| Endpoint | Description |
|----------|-------------|
| `/validate` | Admission webhook endpoint |
| `/healthz` | Liveness probe |
| `/readyz` | Readiness probe |
| `/stats` | Connection statistics (JSON) |
| `/stats?detailed=true` | Include per-connection details |
| `/metrics` | Prometheus-format metrics |

### Viewing Stats

```bash
# Port forward to the service
kubectl port-forward -n infra svc/webhook-diag 8443:443

# Get stats
curl -k https://localhost:8443/stats | jq .

# Get detailed per-connection info
curl -k https://localhost:8443/stats?detailed=true | jq .
```

## Understanding the Logs

### New Connection
```json
{"level":"INFO","msg":"new connection","conn_id":1,"remote_addr":"10.0.0.1:54321","tls_version":"TLS 1.3","tls_resumed":false}
```

### Request Received
```json
{"level":"INFO","msg":"request received","conn_id":1,"request_num":1,"method":"POST","path":"/validate","conn_reused":false,"tls_resumed":false}
```

Key fields:
- `conn_id`: Unique connection identifier (correlate requests to connections)
- `request_num`: Request number on this connection (>1 means connection reuse)
- `conn_reused`: Whether this request reused an existing connection
- `tls_resumed`: Whether TLS session was resumed (faster handshake)

### Connection Closed
```json
{"level":"INFO","msg":"connection closed","conn_id":1,"duration":"45.123s","request_count":12,"tls_resumed":false}
```

## Common Diagnostic Scenarios

### Check if API Server Reuses Connections

Look for `request_num` > 1 in request logs, or check stats:
```bash
curl -k https://localhost:8443/stats?detailed=true | jq '.connections[] | select(.request_count > 1)'
```

### Test Connection Timeout Behavior

Set a response delay longer than API server timeout:
```yaml
responseDelay: 35s  # API server default timeout is 30s
```

### Compare HTTP/2 vs HTTP/1.1

Change `httpMode` and observe connection patterns. HTTP/2 should show fewer connections with more requests per connection.

### Check TLS Session Resumption

Look for `tls_resumed: true` in connection logs. If always false, check `tlsSessionTickets` setting.

## Cleanup

```bash
# Remove webhook-diag
kubectl delete -f manifests/

# Clean up test ConfigMaps
kubectl delete configmap -l webhook-diag-test=true
```

## Local Development

```bash
# Build
go build -o webhook-diag ./cmd/webhook

# Run (requires TLS certs)
./webhook-diag --addr=:8443 --tls-cert=tls.crt --tls-key=tls.key --config=config.yaml

# Run tests
go test ./...
```
