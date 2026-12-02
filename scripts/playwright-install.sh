# Installs Playwright's browsers through a loopback mirror of its downloads (trial image, Dockerfile).
# Playwright 1.63 on Node 24 aborts every download its CDN redirects ("Request to … timed out after
# 30000ms" within seconds: the redirected request's socket timer fires when it is destroyed), so
# curl fetches each URL and Playwright installs from 127.0.0.1. Usage: sh playwright-install.sh CLI ARGS…
set -e
cli=$1; shift
host=http://127.0.0.1:8099; mirror=$(mktemp -d)
urls() { node "$cli" install --dry-run chromium | sed -n 's/^ *Download url: *//p'; }
urls > "$mirror.real"; PLAYWRIGHT_DOWNLOAD_HOST=$host urls > "$mirror.local"
paste "$mirror.real" "$mirror.local" | while read -r real mine; do
  file="$mirror/${mine#"$host"/}"; mkdir -p "$(dirname "$file")"; curl -fsSL --retry 3 -o "$file" "$real"
done
python3 -m http.server 8099 --bind 127.0.0.1 -d "$mirror" >/dev/null 2>&1 & server=$!
sleep 1
status=0; PLAYWRIGHT_DOWNLOAD_HOST=$host node "$cli" install "$@" || status=$?
kill $server; rm -rf "$mirror" "$mirror.real" "$mirror.local"; exit $status
