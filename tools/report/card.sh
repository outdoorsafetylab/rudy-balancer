#!/usr/bin/env bash
# Render the 1200x630 link-preview card for one report period.
#
#   tools/report/generate.py 2026-Q2   # writes the JSON first
#   tools/report/card.sh 2026-Q2
#
# Serves webroot/ locally, with /reports/<period> mapped to the report page the
# way server/router.go maps it, and screenshots /reports/<period>?card=1 into
# webroot/reports/<period>.png. The PNG is committed so the report page's
# og:image can point at it.
set -euo pipefail

period="${1:?usage: card.sh <period, e.g. 2026-Q2>}"
[[ "$period" =~ ^[0-9]{4}-(Q[1-4]|H[12]|Y)$ ]] || { echo "bad period: $period" >&2; exit 2; }

repo="$(cd "$(dirname "$0")/../.." && pwd)"
out="$repo/webroot/reports/$period.png"
[ -f "$repo/webroot/reports/$period.json" ] || { echo "run generate.py $period first" >&2; exit 1; }
chrome="${CHROME:-/Applications/Google Chrome.app/Contents/MacOS/Google Chrome}"
port="${PORT:-18765}"

# /usr/bin/python3, not whatever python3 is first on PATH: a Homebrew Python
# (3.15, 2026-12) accepted the connection but never answered with this
# handler, so Chrome timed out and wrote no PNG.
/usr/bin/python3 - "$repo/webroot" "$port" <<'EOF' &
import http.server, re, sys
root, port = sys.argv[1], int(sys.argv[2])
period = re.compile(r'^/reports/[0-9]{4}-(Q[1-4]|H[12]|Y)$')
class H(http.server.SimpleHTTPRequestHandler):
    def __init__(s, *a, **k): super().__init__(*a, directory=root, **k)
    def send_head(s):
        if period.match(s.path.split('?')[0]):
            s.path = '/reports/report.html'
        return super().send_head()
    def log_message(s, *a): pass
http.server.ThreadingHTTPServer(('127.0.0.1', port), H).serve_forever()
EOF
server=$!
trap 'kill $server 2>/dev/null' EXIT
# Wait for this server, not just any answer on the port: it must still be
# running and serve this period's own JSON byte for byte. Another service on
# the port, or a server that failed to start, stops here before Chrome
# overwrites the PNG.
json="$repo/webroot/reports/$period.json"
for _ in $(seq 50); do
    kill -0 "$server" 2>/dev/null || { echo "local server exited (is port $port taken? set PORT)" >&2; exit 1; }
    if curl -sf "http://127.0.0.1:$port/reports/$period.json" | cmp -s - "$json"; then
        ready=1
        break
    fi
    sleep 0.2
done
[ -n "${ready:-}" ] || { echo "port $port is not serving $json (set PORT)" >&2; exit 1; }

"$chrome" --headless --disable-gpu --hide-scrollbars --user-data-dir="$(mktemp -d)" \
    --window-size=1200,630 --virtual-time-budget=8000 --screenshot="$out" \
    "http://127.0.0.1:$port/reports/$period?card=1" 2>/dev/null
echo "$out"
