#!/usr/bin/env bash
set -euo pipefail

args=(-L=socks5://127.0.0.1:1080)
if [[ -n "${JACORANGE_UPSTREAM_PROXY:-}" ]]; then
    args+=("-F=${JACORANGE_UPSTREAM_PROXY}")
fi
export GOST_LOGGER_LEVEL="${GOST_LOGGER_LEVEL:-warn}"
exec /usr/local/bin/gost "${args[@]}"
