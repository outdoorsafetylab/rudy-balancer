#!/usr/bin/env bash
# Render the 1200x630 link-preview card for one report period.
#
#   tools/report/generate.py 2026-Q2   # writes the JSON first
#   tools/report/card.sh 2026-Q2
#
# Serves webroot/ locally on a free port, with /reports/<period> mapped to the report page the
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

# The server binds a port the system picks (0) and writes it to $portfile
# only once it is listening, so Chrome can only ever load this server: no
# other service on a fixed port, and no screenshot if it fails to start.
#
# /usr/bin/python3, not whatever python3 is first on PATH: a Homebrew Python
# (3.15, 2026-12) accepted the connection but never answered with this
# handler, so Chrome timed out and wrote no PNG.
tmp="$(mktemp -d)"
portfile="$tmp/port"
/usr/bin/python3 - "$repo/webroot" "$portfile" <<'EOF' &
import http.server, os, re, sys
root, portfile = sys.argv[1], sys.argv[2]
period = re.compile(r'^/reports/[0-9]{4}-(Q[1-4]|H[12]|Y)$')
class H(http.server.SimpleHTTPRequestHandler):
    def __init__(s, *a, **k): super().__init__(*a, directory=root, **k)
    def send_head(s):
        if period.match(s.path.split('?')[0]):
            s.path = '/reports/report.html'
        return super().send_head()
    def log_message(s, *a): pass
httpd = http.server.ThreadingHTTPServer(('127.0.0.1', 0), H)
with open(portfile + '.tmp', 'w') as f:
    f.write(str(httpd.server_address[1]))
os.rename(portfile + '.tmp', portfile)
httpd.serve_forever()
EOF
server=$!
trap 'kill $server 2>/dev/null || true; wait $server 2>/dev/null || true; rm -rf "$tmp"' EXIT
for _ in $(seq 50); do
    [ -s "$portfile" ] && break
    kill -0 "$server" 2>/dev/null || { echo "local server exited" >&2; exit 1; }
    sleep 0.2
done
[ -s "$portfile" ] || { echo "local server did not start within 10 s" >&2; exit 1; }
port="$(cat "$portfile")"

"$chrome" --headless --disable-gpu --hide-scrollbars --user-data-dir="$tmp/chrome" \
    --window-size=1200,630 --virtual-time-budget=8000 --screenshot="$out" \
    "http://127.0.0.1:$port/reports/$period?card=1" 2>/dev/null
echo "$out"
