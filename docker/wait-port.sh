#!/usr/bin/env bash
set -euo pipefail

host=${1%:*}
port=${1##*:}
for _ in $(seq 1 120); do
    if /usr/bin/bash -c "exec 3<>/dev/tcp/${host}/${port}" 2>/dev/null; then
        exit 0
    fi
    sleep 0.5
done

echo "wait-port: ${host}:${port} did not open" >&2
exit 1
