#!/bin/bash
set -euo pipefail

# Parse arguments
FOLLOW=true
FILTER=""

while [[ $# -gt 0 ]]; do
    case $1 in
        --no-follow|-n)
            FOLLOW=false
            shift
            ;;
        --filter|-f)
            FILTER="$2"
            shift 2
            ;;
        *)
            echo "Unknown option: $1"
            echo "Usage: $0 [--no-follow|-n] [--filter|-f <pattern>]"
            exit 1
            ;;
    esac
done

FOLLOW_FLAG=""
if [ "${FOLLOW}" = true ]; then
    FOLLOW_FLAG="-f"
fi

echo "Watching webhook-diag logs..."
echo "Press Ctrl+C to stop"
echo ""

if [ -n "${FILTER}" ]; then
    kubectl logs ${FOLLOW_FLAG} -l app=webhook-diag -n infra --all-containers | grep --line-buffered "${FILTER}"
else
    kubectl logs ${FOLLOW_FLAG} -l app=webhook-diag -n infra --all-containers | while read -r line; do
        # Pretty print JSON logs
        if echo "${line}" | jq -e . >/dev/null 2>&1; then
            echo "${line}" | jq -c '{time: .time, level: .level, msg: .msg, conn_id: .conn_id, request_num: .request_num, duration_ms: .duration_ms}'
        else
            echo "${line}"
        fi
    done
fi
