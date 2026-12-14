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

# Usage: hack/golangci-lint_test.sh
#
# Runs hack/golangci-lint.sh with a stubbed host platform, download and go
# command, so it needs no network. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
unset GOLANGCI_LINT_FROM_SOURCE GOLANGCI_LINT_GOOS GOOS

version=$(sed -n 's/^GOLANGCI_LINT_VERSION := //p' "$hack/../Makefile")
if [[ -z $version ]]; then
  echo "cannot read GOLANGCI_LINT_VERSION from the Makefile" >&2
  exit 1
fi

# A copy, so the binary lands in $tmp/repo/_output and not in this worktree.
mkdir -p "$tmp/repo/hack" "$tmp/stub"
cp "$hack/golangci-lint.sh" "$tmp/repo/hack/"
script=$tmp/repo/hack/golangci-lint.sh
bindir=$tmp/repo/_output/bin

# The stubs also record the GOOS they see, or "unset".
cat >"$tmp/stub/go" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >"$tmp/go.called"
printf '%s\n' "\${GOOS-unset}" >"$tmp/go.goos"
EOF

# A release tarball with a fake binary that records its arguments.
name=golangci-lint-${version#v}-linux-amd64
mkdir -p "$tmp/tgz/$name"
cat >"$tmp/tgz/$name/golangci-lint" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >"$tmp/lint.called"
printf '%s\n' "\${GOOS-unset}" >"$tmp/lint.goos"
EOF
echo readme >"$tmp/tgz/$name/README.md"
chmod +x "$tmp/stub/go" "$tmp/tgz/$name/golangci-lint"
tar -czf "$tmp/fake.tar.gz" -C "$tmp/tgz" "$name"
# shellcheck source=/dev/null
fakesum=$( (source "$script" && sha256 "$tmp/fake.tar.gz"))

# Sources the script, then replaces the host lookup and the download, and
# logs the files that tar leaves in TMPDIR besides the tarball.
cat >"$tmp/driver.sh" <<'EOF'
source "$SCRIPT"
host_platform() { [[ -n $FAKE_PLATFORM ]] && echo "$FAKE_PLATFORM"; }
fetch() { echo "$1" >>"$FAKE_LOG"; cp "$FAKE_TGZ" "$2"; }
tar() {
  command tar "$@" || return
  (cd "$TMPDIR" && find . -type f ! -name '*.tar.gz') >>"$FAKE_TAR_LOG"
}
if [[ -n $FAKE_SUM ]]; then sums[$GOLANGCI_LINT_VERSION/$FAKE_PLATFORM]=$FAKE_SUM; fi
main "$@"
EOF

run() { # PLATFORM SUM ARGS...: empty PLATFORM is an unsupported host.
  local p=$1 sum=$2
  shift 2
  rm -rf "$tmp"/{go.called,go.goos,lint.called,lint.goos,fetch.log,tar.log,tmpdir}
  mkdir "$tmp/tmpdir"
  rc=0
  SCRIPT=$script FAKE_PLATFORM=$p FAKE_SUM=$sum FAKE_TGZ=$tmp/fake.tar.gz \
    FAKE_LOG=$tmp/fetch.log FAKE_TAR_LOG=$tmp/tar.log TMPDIR=$tmp/tmpdir \
    GO=$tmp/stub/go GOLANGCI_LINT_VERSION=${V:-$version} \
    bash "$tmp/driver.sh" "$@" >/dev/null 2>"$tmp/err" || rc=$?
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
called() { [[ -f $tmp/$1.called && $(<"$tmp/$1.called") == "$2" ]]; }
not_called() { [[ ! -e $tmp/$1.called ]]; }
goos() { [[ -f $tmp/$1.goos && $(<"$tmp/$1.goos") == "$2" ]]; }
fetches() {
  local n=0
  if [[ -f $tmp/fetch.log ]]; then n=$(wc -l <"$tmp/fetch.log"); fi
  [[ $n -eq $1 ]]
}
has() { grep -qF "$1" <<<"$err"; }
bin_files() { [[ $(ls -A "$bindir" 2>/dev/null) == "$1" ]]; }
# extracted FILE...: tar wrote exactly FILEs, relative to the script's temp dir.
extracted() {
  local got=
  if [[ -f $tmp/tar.log ]]; then got=$(sed 's|^\./[^/]*/||' "$tmp/tar.log"); fi
  [[ $got == "$(printf '%s\n' "$@")" ]]
}
tmpdir_empty() { [[ -z $(ls -A "$tmp/tmpdir") ]]; }

# Platform mapping, and a checksum for every supported platform.
mapping=$(
  # shellcheck source=/dev/null
  source "$script"
  for host in "Linux x86_64" "Linux amd64" "Linux aarch64" "Linux arm64" \
    "Darwin x86_64" "Darwin arm64" "Linux riscv64" "MINGW64_NT-10.0 x86_64"; do
    # shellcheck disable=SC2086 # host is "OS MACHINE".
    printf '%s=%s\n' "$host" "$(platform $host || echo none)"
  done
  for p in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
    if [[ ${sums[$version/$p]:-} =~ ^[0-9a-f]{64}$ ]]; then echo "sum $p"; fi
  done
)
want_mapping="Linux x86_64=linux-amd64
Linux amd64=linux-amd64
Linux aarch64=linux-arm64
Linux arm64=linux-arm64
Darwin x86_64=darwin-amd64
Darwin arm64=darwin-arm64
Linux riscv64=none
MINGW64_NT-10.0 x86_64=none
sum linux-amd64
sum linux-arm64
sum darwin-amd64
sum darwin-arm64"
err=$mapping
check "platform mapping and checksum table" test "$mapping" == "$want_mapping"

# The fake tarball does not match the real checksum: fail, never run anything.
run linux-amd64 "" run ./...
check "mismatch fails" test "$rc" -ne 0
check "mismatch is reported" has "sha256 mismatch for $name.tar.gz"
check "mismatch downloads once" fetches 1
check "mismatch does not exec" not_called lint
check "mismatch does not fall back" not_called go
check "mismatch installs nothing" bin_files ""
check "mismatch extracts nothing" extracted
check "mismatch removes its temp dir" tmpdir_empty

# A matching checksum installs only the binary and execs it.
run linux-amd64 "$fakesum" run ./...
check "match succeeds" test "$rc" -eq 0
check "match fetches the release URL" grep -qxF \
  "https://github.com/golangci/golangci-lint/releases/download/$version/$name.tar.gz" "$tmp/fetch.log"
check "match execs the binary" called lint "run ./..."
check "match does not fall back" not_called go
check "match installs only the binary" bin_files "golangci-lint-$version-linux-amd64"
check "match extracts only the binary" extracted "$name/golangci-lint"
check "match removes its temp dir" tmpdir_empty

run linux-amd64 "" run ./...
check "installed binary is reused" test "$rc" -eq 0
check "reuse does not download" fetches 0
check "reuse execs the binary" called lint "run ./..."
check "binary gets no GOOS" goos lint unset

# GOLANGCI_LINT_GOOS is the GOOS of golangci-lint alone.
GOLANGCI_LINT_GOOS=darwin run linux-amd64 "" run ./...
check "binary with GOOS succeeds" test "$rc" -eq 0
check "binary gets GOLANGCI_LINT_GOOS" goos lint darwin
check "binary with GOOS keeps its arguments" called lint "run ./..."

# A checkout shared with another platform does not run this one's binary.
run linux-arm64 "" run ./...
check "other platform downloads its own" fetches 1
check "other platform does not exec this binary" not_called lint

rm -rf "$tmp/repo/_output"

# A curl that answers HTTP 403, as GitHub's downloads sometimes do, unless
# it would retry that error.
cat >"$tmp/stub/curl" <<'EOF'
#!/usr/bin/env bash
if [[ " $* " != *" --retry-all-errors "* || " $* " != *" --retry "[1-9]* ]]; then
  echo "curl: (22) The requested URL returned error: 403" >&2
  exit 22
fi
while [[ $1 != -o ]]; do shift; done
echo release >"$2"
EOF
chmod +x "$tmp/stub/curl"
rc=0
# shellcheck source=/dev/null
err=$( (source "$script" && PATH=$tmp/stub:$PATH fetch "https://github.com/x" "$tmp/fetched") 2>&1) || rc=$?
check "a 403 on the first try is retried" test "$rc" -eq 0 -a "$(cat "$tmp/fetched" 2>/dev/null)" == release

# Unsupported hosts and GOLANGCI_LINT_FROM_SOURCE=1 build from source.
from_source="run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$version run ./..."
run "" "" run ./...
check "unsupported host succeeds" test "$rc" -eq 0
check "unsupported host builds from source" called go "$from_source"
check "unsupported host does not download" fetches 0

GOLANGCI_LINT_FROM_SOURCE=1 run linux-amd64 "" run ./...
check "from source succeeds" test "$rc" -eq 0
check "from source uses go run" called go "$from_source"
check "from source does not download" fetches 0
check "from source does not exec a binary" not_called lint
check "from source builds with no GOOS" goos go unset

# go run builds for this host and runs the binary with GOOS: one built with
# GOOS=darwin would not start here.
GOLANGCI_LINT_GOOS=darwin GOLANGCI_LINT_FROM_SOURCE=1 run linux-amd64 "" run ./...
check "from source with GOOS succeeds" test "$rc" -eq 0
check "from source with GOOS builds with no GOOS" goos go unset
check "from source with GOOS runs the binary with it" called go \
  "run -exec env GOOS=darwin github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$version run ./..."

GOLANGCI_LINT_GOOS='darwin x' run linux-amd64 "$fakesum" run ./...
check "GOOS with a blank fails" test "$rc" -ne 0
check "GOOS with a blank is reported" has "GOLANGCI_LINT_GOOS"
check "GOOS with a blank does not exec" not_called lint
check "GOOS with a blank does not run go" not_called go

# A version without checksums is a configuration error, not a fallback.
V=v0.0.0 run linux-amd64 "" run ./...
check "unknown version fails" test "$rc" -ne 0
check "unknown version is reported" has "no checksums for golangci-lint v0.0.0"
check "unknown version does not fall back" not_called go
check "unknown version does not download" fetches 0
V=v0.0.0 GOLANGCI_LINT_FROM_SOURCE=1 run "" "" run ./...
check "unknown version fails from source too" test "$rc" -ne 0
check "unknown version from source does not run go" not_called go

if ((fails)); then
  echo "golangci-lint_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "golangci-lint_test: $passes checks passed"
