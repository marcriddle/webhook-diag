#!/bin/bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MANIFESTS_DIR="${SCRIPT_DIR}/../manifests"

echo "Deploying webhook-diag to infra namespace..."

# Apply in dependency order
echo "Creating Issuer..."
kubectl apply -f "${MANIFESTS_DIR}/issuer.yaml"

echo "Creating Certificate..."
kubectl apply -f "${MANIFESTS_DIR}/certificate.yaml"

# Wait for certificate to be ready
echo "Waiting for certificate to be ready..."
kubectl wait --for=condition=Ready certificate/webhook-diag -n infra --timeout=60s

echo "Creating ConfigMap..."
kubectl apply -f "${MANIFESTS_DIR}/configmap.yaml"

echo "Creating RBAC..."
kubectl apply -f "${MANIFESTS_DIR}/rbac.yaml"

echo "Creating Service..."
kubectl apply -f "${MANIFESTS_DIR}/service.yaml"

echo "Creating Deployment..."
kubectl apply -f "${MANIFESTS_DIR}/deployment.yaml"

# Wait for deployment to be ready
echo "Waiting for deployment to be ready..."
kubectl rollout status deployment/webhook-diag -n infra --timeout=120s

echo "Creating ValidatingWebhookConfiguration..."
kubectl apply -f "${MANIFESTS_DIR}/webhook-configuration.yaml"

echo ""
echo "Deployment complete!"
echo ""
echo "To view logs:"
echo "  kubectl logs -f -l app=webhook-diag -n infra"
echo ""
echo "To test the webhook:"
echo "  kubectl create configmap test-webhook-diag --from-literal=test=value -n default"
echo ""
echo "To view stats:"
echo "  kubectl exec -it -n infra deploy/webhook-diag -- wget -qO- https://localhost:8443/stats --no-check-certificate"
