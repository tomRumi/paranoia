#!/usr/bin/env bash
# Mac side of M0.4: the OpenBao UI is reachable through an SSH tunnel to 127.0.0.1:8200 and not directly.
set -uo pipefail; cd "$(dirname "$0")/../.." && . ops/box-env.sh; H=${AO_HOST%:*}   # the box's own address (AO_HOST without its port)
echo "direct to the tailnet address (must fail):"; curl -s -o /dev/null -w "  http://$H:8200/ui/ -> %{http_code} (000 = refused)\n" --max-time 5 "http://$H:8200/ui/"
ssh -f -N -o ExitOnForwardFailure=yes -L 18200:127.0.0.1:8200 "$BOX_ADMIN" || { echo "FAIL tunnel"; exit 1; }
trap 'pkill -f "ssh -f -N -o ExitOnForwardFailure=yes -L 18200" || true' EXIT
sleep 1
c=$(curl -s -o /dev/null -w '%{http_code}' --max-time 8 http://127.0.0.1:18200/ui/); echo "through the tunnel: http://127.0.0.1:18200/ui/ -> $c"
curl -s --max-time 8 http://127.0.0.1:18200/v1/sys/health | jq -c '{initialized,sealed,version}'
[ "$c" = 200 ] && echo "PASS  UI reachable through the SSH tunnel" || { echo "FAIL"; exit 1; }
