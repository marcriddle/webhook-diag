#!/bin/bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_DIR="${SCRIPT_DIR}/.."

REGISTRY="docker.otenv.com"
IMAGE_NAME="webhook-diag"
TAG="${1:-$(date +%Y%m%d-%H%M%S)-$(git -C "${PROJECT_DIR}" rev-parse --short HEAD 2>/dev/null || echo "nogit")}"

FULL_IMAGE="${REGISTRY}/${IMAGE_NAME}:${TAG}"

echo "Building ${FULL_IMAGE} for linux/amd64..."

cd "${PROJECT_DIR}"

# Build Go binary locally for linux/amd64
echo "Compiling Go binary for linux/amd64..."
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-w -s" -o webhook-diag ./cmd/webhook
chmod 755 webhook-diag

# Build Docker image
echo "Building Docker image..."
docker build -t "${FULL_IMAGE}" -f - . <<'DOCKERFILE'
FROM scratch
COPY webhook-diag /webhook-diag
USER 65534:65534
EXPOSE 8443
ENTRYPOINT ["/webhook-diag"]
DOCKERFILE

# Clean up binary
rm -f webhook-diag

# Push image
echo "Pushing image..."
docker push "${FULL_IMAGE}"

echo ""
echo "Image pushed: ${FULL_IMAGE}"
echo ""
echo "To update deployment:"
echo "  kubectl set image deployment/webhook-diag -n infra webhook=${FULL_IMAGE}"
