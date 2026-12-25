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


# Usage: hack/shellcheck_test.sh
#
# Runs copies of hack/shellcheck.sh with a stubbed curl that serves a fake
# release, so it needs no network. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
p=$(uname -s | tr '[:upper:]' '[:lower:]').$(uname -m)
version=$(sed -n 's/^version=//p' "$hack/shellcheck.sh")

# A release whose shellcheck records its arguments, and a curl that logs
# the URL and writes that release to its -o file. While $tmp/403 exists,
# its first try gets HTTP 403, which curl retries only with --retry N and
# --retry-all-errors; the tries are to be 10 s apart.
mkdir -p "$tmp/rel/shellcheck-$version" "$tmp/stub" "$tmp/good/hack" "$tmp/real/hack"
printf '#!/usr/bin/env bash\necho "$*" >%q\n' "$tmp/args" >"$tmp/rel/shellcheck-$version/shellcheck"
chmod +x "$tmp/rel/shellcheck-$version/shellcheck"
tar -cJf "$tmp/fake.tar.xz" -C "$tmp/rel" "shellcheck-$version"
cat >"$tmp/stub/curl" <<EOS
#!/usr/bin/env bash
echo "\${*: -1}" >>"$tmp/fetches"
if [[ -e "$tmp/403" ]]; then
  rm "$tmp/403"
  if [[ " \$* " != *" --retry-all-errors "* || " \$* " != *" --retry "[1-9]* || " \$* " != *" --retry-delay 10 "* ]]; then
    echo "curl: (22) The requested URL returned error: 403" >&2
    exit 22
  fi
fi
while [[ \$1 != -o ]]; do shift; done
cp "$tmp/fake.tar.xz" "\$2"
EOS
chmod +x "$tmp/stub/curl"
# good pins the fake release for this host; real keeps the real checksums.
fake=$(sha256sum "$tmp/fake.tar.xz")
sed "s/^\(  \[$p\]=\).*/\1${fake%% *}/" "$hack/shellcheck.sh" >"$tmp/good/hack/shellcheck.sh"
cp "$hack/shellcheck.sh" "$tmp/real/hack/"
chmod +x "$tmp"/{good,real}/hack/shellcheck.sh

run() { # REPO ARGS...
  rc=0
  PATH=$tmp/stub:$PATH "$tmp/$1/hack/shellcheck.sh" "${@:2}" 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name (rc=$rc)"
    printf '%s\n' "$err" | sed 's/^/    /'
  fi
}
fetches() { [[ $(wc -l <"$tmp/fetches") -eq $1 ]]; }

run good -x a.sh
check "runs the release with the arguments" test "$rc" -eq 0 -a "$(<"$tmp/args")" == "-x a.sh"
check "fetches the release for this host" grep -qxF \
  "https://github.com/koalaman/shellcheck/releases/download/$version/shellcheck-$version.$p.tar.xz" "$tmp/fetches"
run good b.sh
check "a second run fetches nothing" fetches 1
check "a second run runs the kept binary" test "$(<"$tmp/args")" == "b.sh"
run real a.sh
check "a release with another checksum fails" grep -qF "sha256 mismatch" <<<"$err"
check "a release with another checksum is not kept" test ! -e "$tmp/real/_output"
touch "$tmp/403"
rm -rf "$tmp/good/_output"
run good c.sh
check "a 403 on the first try is retried" test "$rc" -eq 0 -a ! -e "$tmp/403" -a "$(<"$tmp/args")" == "c.sh"

echo "shellcheck_test.sh: $passes passed, $fails failed"
((fails == 0))
