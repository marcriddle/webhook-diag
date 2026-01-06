#!/bin/bash
set -euo pipefail

NAMESPACE="${1:-default}"
COUNT="${2:-10}"
DELAY="${3:-1}"

echo "Generating ${COUNT} ConfigMap operations in namespace ${NAMESPACE}..."
echo "Delay between operations: ${DELAY}s"
echo ""

for i in $(seq 1 "${COUNT}"); do
    NAME="webhook-diag-test-${i}"

    echo "[${i}/${COUNT}] Creating/updating ConfigMap ${NAME}..."

    # Create or update the configmap with a label for easy cleanup
    kubectl apply -f - <<EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: ${NAME}
  namespace: ${NAMESPACE}
  labels:
    webhook-diag-test: "true"
data:
  iteration: "${i}"
  timestamp: "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
EOF

    if [ "${i}" -lt "${COUNT}" ]; then
        sleep "${DELAY}"
    fi
done

echo ""
echo "Done! Created/updated ${COUNT} ConfigMaps."
echo ""
echo "View webhook logs with:"
echo "  kubectl logs -f -l app=webhook-diag -n infra"
echo ""
echo "View stats with:"
echo "  kubectl port-forward -n infra svc/webhook-diag 8443:443"
echo "  curl -k https://localhost:8443/stats?detailed=true"
echo ""
echo "Clean up test ConfigMaps with:"
echo "  kubectl delete configmap -n ${NAMESPACE} -l webhook-diag-test=true"
