#!/usr/bin/env bash
set -euo pipefail

/usr/local/bin/wait-port.sh 127.0.0.1:1080
cd /app
exec /usr/bin/tini -s -- /app/.venv/bin/python main.py
