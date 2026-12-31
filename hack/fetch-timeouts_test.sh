#!/usr/bin/env bash

# Copyright The DRA VoIP Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Usage: hack/fetch-timeouts_test.sh
#
# Checks that the downloads of hack/fetch-control-plane.sh,
# hack/fetch-helm.sh and hack/fetch-cloud-init.sh are bounded: their curl
# gets --fail, --retry, --connect-timeout and --max-time, and local servers
# that stall before or after the TLS handshake make a download fail within
# seconds through the connect timeout, the per-try time limit and the whole
# run's budget. Also checks that they and hack/golangci-lint.sh retry a 403,
# the latter after 10 s, and that fetch-helm.sh tries a download that stops
# half way again.
# Needs python3 and openssl, and no network.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
pids=()
cleanup() {
  if ((${#pids[@]})); then kill "${pids[@]}" 2>/dev/null || true; fi
  rm -rf "$tmp"
}
trap cleanup EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/lib/selftest.sh"

# A fake curl that records its arguments, one per line.
mkdir "$tmp/bin"
cat >"$tmp/bin/curl" <<'FAKE'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$CURL_ARGS"
FAKE
chmod +x "$tmp/bin/curl"

# serve SCRIPT: runs python3 SCRIPT with the certificate and key, which
# prints the port it listens on, and sets port.
serve() {
  python3 -I -c "$1" "$tmp/cert.pem" "$tmp/key.pem" >"$tmp/port" &
  pids+=($!)
  for _ in $(seq 50); do [[ -s $tmp/port ]] && break; sleep 0.1; done
  port=$(<"$tmp/port")
  rm "$tmp/port"
}
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 -subj /CN=127.0.0.1 \
  -addext subjectAltName=IP:127.0.0.1 -keyout "$tmp/key.pem" -out "$tmp/cert.pem" 2>/dev/null
# Never accepts: the kernel completes the TCP handshake, nothing answers
# the TLS hello, so only the connect timeout ends a try.
serve '
import socket, time
s = socket.socket()
s.bind(("127.0.0.1", 0))
s.listen(8)
print(s.getsockname()[1], flush=True)
time.sleep(120)
'
tcp_port=$port
# Completes the TLS handshake and then never answers the request, so only
# --max-time or the budget ends a try.
serve '
import socket, ssl, sys
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(sys.argv[1], sys.argv[2])
s = socket.socket()
s.bind(("127.0.0.1", 0))
s.listen(8)
s.settimeout(120)
print(s.getsockname()[1], flush=True)
held = []
while True:
    try:
        c, _ = s.accept()
    except OSError:
        break
    try:
        held.append(ctx.wrap_socket(c, server_side=True))
    except OSError:
        c.close()
'
tls_port=$port
# Answers HTTP 403 to the first request for each path, as GitHub's release
# downloads sometimes do, and "release" to the next.
serve '
import http.server, ssl, sys, time
seen = set()
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path not in seen:
            seen.add(self.path)
            self.send_error(403)
            return
        self.send_response(200)
        self.send_header("Content-Length", "8")
        self.end_headers()
        self.wfile.write(b"release\n")
    def log_message(self, *args):
        pass
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(sys.argv[1], sys.argv[2])
srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
srv.timeout = 1
print(srv.server_address[1], flush=True)
end = time.time() + 120
while time.time() < end:
    srv.handle_request()
'
forbid_port=$port
# Sends half of the body and then nothing to the first two requests, and
# the whole body to the next.
serve '
import socket, ssl, sys
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(sys.argv[1], sys.argv[2])
s = socket.socket()
s.bind(("127.0.0.1", 0))
s.listen(8)
s.settimeout(120)
print(s.getsockname()[1], flush=True)
held = []
while True:
    try:
        c, _ = s.accept()
    except OSError:
        break
    c = ctx.wrap_socket(c, server_side=True)
    c.recv(4096)
    body = b"half" if len(held) < 2 else b"half and half\n"
    c.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: 14\r\n\r\n" + body)
    held.append(c)
'
half_port=$port

# stall SCRIPT NAME PORT SETTINGS RC ERROR: fetch from the server on PORT
# with SETTINGS fails with RC and ERROR on stderr within 10 s. stderr goes
# through a pipe: on a busy disk, writing it to a file can take seconds.
# SECONDS=0 keeps the start of the shell, which can take seconds on a busy
# host, out of the budget; SETTINGS can set SECONDS as time already spent.
stall() {
  local s=$1 name=$2 rc=0 start=$SECONDS err took
  # shellcheck disable=SC2016 # expanded by the inner bash.
  err=$(CURL_CA_BUNDLE="$tmp/cert.pem" bash -c 'source "$1" && SECONDS=0 && eval "$3" && fetch "https://127.0.0.1:$2/f" "$4"' \
    _ "$hack/$s" "$3" "$4" "$tmp/stalled" 2>&1 >/dev/null) || rc=$?
  took=$((SECONDS - start))
  printf '%s\n' "$err" >"$tmp/err"
  check "$s $name: rc $rc, want $5" test "$rc" -eq "$5"
  check "$s $name: says $6" grep -qF -- "$6" "$tmp/err"
  if [[ ${VERBOSE:-} == 1 ]]; then sed "s/^/    /" "$tmp/err"; fi
  check "$s $name: gives up within 10 s ($took s)" test "$took" -le 10
}

for s in fetch-control-plane.sh fetch-helm.sh fetch-cloud-init.sh; do
  # shellcheck disable=SC2016 # expanded by the inner bash.
  PATH="$tmp/bin:$PATH" CURL_ARGS="$tmp/args" bash -c 'source "$1" && fetch https://example.invalid/f "$2"' _ "$hack/$s" "$tmp/out"
  args=$(tr '\n' ' ' <"$tmp/args")
  for want in "--fail " "--proto =https " "--retry 3 " "--connect-timeout 20 " "--max-time 120 " "-o $tmp/out https://example.invalid/f "; do
    check "$s passes $want" grep -qF -- "$want" <<<"$args"
  done

  # curl words a timeout in the TLS handshake differently from version to
  # version; its exit code 28 and the "curl: (28)" prefix stay the same.
  stall "$s" "stalled handshake" "$tcp_port" "connect_timeout=1 max_time=60 budget=10 retries=0" 28 "curl: (28) "
  stall "$s" "stalled response" "$tls_port" "connect_timeout=10 max_time=2 budget=10 retries=0" 28 "Operation timed out after"
  stall "$s" "budget" "$tls_port" "connect_timeout=10 max_time=60 SECONDS=58 budget=60 retries=3" 124 "download budget ran out during https://127.0.0.1:$tls_port/f"
  stall "$s" "budget used up" "$tls_port" "SECONDS=5 budget=5" 1 "download budget is used up before"
done

# shellcheck disable=SC2016 # expanded by the inner bash.
PATH="$tmp/bin:$PATH" CURL_ARGS="$tmp/args" bash -c 'source "$1" && fetch https://example.invalid/f "$2"' _ "$hack/golangci-lint.sh" "$tmp/out"
check "golangci-lint.sh passes --retry-delay 10" grep -qF -- "--retry-delay 10 " <<<"$(tr '\n' ' ' <"$tmp/args")"

for s in fetch-control-plane.sh fetch-helm.sh fetch-cloud-init.sh golangci-lint.sh; do
  rc=0
  # shellcheck disable=SC2016 # expanded by the inner bash.
  CURL_CA_BUNDLE="$tmp/cert.pem" bash -c 'source "$1" && fetch "https://127.0.0.1:$2/$3" "$4"' \
    _ "$hack/$s" "$forbid_port" "$s" "$tmp/fetched.$s" 2>"$tmp/err" || rc=$?
  check "$s retries a 403: rc $rc, want 0" test "$rc" -eq 0
  check "$s retries a 403: gets the second answer" grep -qsx release "$tmp/fetched.$s"
  if ((rc)) || [[ ${VERBOSE:-} == 1 ]]; then sed "s/^/    /" "$tmp/err"; fi
done

# With retries=0 curl tries once, so fetch has to start the others.
rc=0
# shellcheck disable=SC2016 # expanded by the inner bash.
CURL_CA_BUNDLE="$tmp/cert.pem" bash -c 'source "$1" && SECONDS=0 stall_time=1 retry_wait=1 retries=0 budget=60 && fetch "https://127.0.0.1:$2/f" "$3"' \
  _ "$hack/fetch-helm.sh" "$half_port" "$tmp/half" 2>"$tmp/err" || rc=$?
check "fetch-helm.sh tries a stalled download again: rc $rc, want 0" test "$rc" -eq 0
check "fetch-helm.sh tries a stalled download again: gets the whole file" grep -qsx "half and half" "$tmp/half"
if ((rc)) || [[ ${VERBOSE:-} == 1 ]]; then sed "s/^/    /" "$tmp/err"; fi

if ((fails)); then
  echo "fetch-timeouts_test.sh: $fails failed, $passes passed" >&2
  exit 1
fi
echo "fetch-timeouts_test.sh: $passes passed"
