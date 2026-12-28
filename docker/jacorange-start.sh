#!/usr/bin/env bash
set -euo pipefail

/usr/local/bin/wait-port.sh 127.0.0.1:1080
/usr/local/bin/wait-port.sh 127.0.0.1:8191
exec /usr/local/bin/jacorange
