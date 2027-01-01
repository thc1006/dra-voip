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

# Usage: hack/scan-images.sh [--report FILE | --sbom DIR] NAME...
#
# Scans the image that hack/build-images.sh last built for each NAME, the
# one _output/images/NAME.json names, with the Trivy release below. It fails
# when an image has a HIGH or CRITICAL vulnerability with a fixed version
# that .trivyignore.yaml does not list, after scanning every image. It first
# prints Trivy's version and the time of its vulnerability database, which
# is not pinned: a new advisory can fail an unchanged tree.
# Trivy is downloaded once into _output/bin after checking its sha256; the
# database, about 2 GB unpacked, goes to a temporary directory removed at
# exit. CONTAINER_RUNTIME selects podman (default) or docker. Linux x86_64
# only.
# With --report, it fails only when a scan fails, and writes to FILE one
# JSON document: Trivy's version, the database time and, for each image,
# Trivy's report of every vulnerability, of any severity and fixed or not,
# without .trivyignore.yaml.
# With --sbom, it scans for no vulnerability, needs no database, and writes
# each image's packages to DIR/NAME.image.spdx.json, an SPDX document.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
runtime=${CONTAINER_RUNTIME:-podman}
version=0.77.0
# Of the release tarball, from its checksums file, and of the trivy in it;
# check a new release with gh release verify-asset -R aquasecurity/trivy.
tgz_sum=c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6
bin_sum=ced1c210b96d6c27142c6d08b2abcd5a818cc3248c9d98deb23e8f93ed39ac37
bin=$root/_output/bin/trivy-$version

host() { echo "$(uname -s)/$(uname -m)"; }

sha256() { # FILE
  local out
  out=$(sha256sum "$1")
  echo "${out%% *}"
}

# install_trivy runs in a subshell, so its trap removes the download.
install_trivy() (
  local name=trivy_${version}_Linux-64bit.tar.gz tmp
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  curl -fsSL --proto '=https' --retry 3 --retry-all-errors --connect-timeout 20 --max-time 300 \
    -o "$tmp/$name" "https://github.com/aquasecurity/trivy/releases/download/v$version/$name"
  if [[ $(sha256 "$tmp/$name") != "$tgz_sum" ]]; then
    echo "scan-images.sh: sha256 mismatch for $name: got $(sha256 "$tmp/$name"), want $tgz_sum" >&2
    exit 1
  fi
  tar -xzf "$tmp/$name" -C "$tmp" trivy
  if [[ $(sha256 "$tmp/trivy") != "$bin_sum" ]]; then
    echo "scan-images.sh: sha256 mismatch for trivy: got $(sha256 "$tmp/trivy"), want $bin_sum" >&2
    exit 1
  fi
  mkdir -p "${bin%/*}"
  # Same directory, so the rename is atomic for concurrent runs.
  mv "$tmp/trivy" "$bin.$$"
  mv -f "$bin.$$" "$bin"
)

# write_sboms uses main's quiet.
write_sboms() { # TMP DIR NAME...
  local tmp=$1 dir=$2 name id
  for name in "${@:3}"; do
    id=$(jq -er .imageID "$root/_output/images/$name.json")
    "$runtime" save -o "$tmp/$name" "$id" >/dev/null
    # Trivy names the document after the path of --input.
    (cd "$tmp" && "$bin" image --input "$name" --cache-dir cache --config '' --ignorefile '' \
      --format spdx-json --output sbom.json --quiet "${quiet[@]}")
    # -e fails on an empty file and on JSON that is no SPDX document.
    jq -er --arg name "$name" 'select(.spdxVersion) | "\($name): \(.packages | length) SPDX packages"' "$tmp/sbom.json"
    mv "$tmp/sbom.json" "$dir/$name.image.spdx.json"
    rm "$tmp/$name"
  done
}

main() {
  local report='' sbom=''
  if [[ ${1:-} == --report && $# -gt 1 ]]; then
    report=$2
    shift 2
  elif [[ ${1:-} == --sbom && $# -gt 1 ]]; then
    sbom=$2
    shift 2
  fi
  if (($# == 0)) || [[ $1 == --* ]]; then
    echo "usage: $0 [--report FILE | --sbom DIR] NAME..." >&2
    exit 2
  fi
  if [[ $(host) != Linux/x86_64 ]]; then
    echo "scan-images.sh: Trivy is pinned for Linux x86_64 only, not $(host)" >&2
    exit 1
  fi
  if [[ ! -x $bin || $(sha256 "$bin") != "$bin_sum" ]]; then
    install_trivy
  fi
  local name id failed=() quiet=(--disable-telemetry --skip-version-check --no-progress)
  # Global: the EXIT trap runs after main has returned.
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  if [[ -n $sbom ]]; then
    write_sboms "$tmp" "$sbom" "$@"
    return
  fi
  # Without --config '', Trivy reads trivy.yaml from the working directory.
  "$bin" image --download-db-only --cache-dir "$tmp/cache" --config '' "${quiet[@]}"
  "$bin" version --cache-dir "$tmp/cache" --config '' --format json >"$tmp/version.json"
  jq -r '"Trivy \(.Version), vulnerability database of \(.VulnerabilityDB.UpdatedAt)"' "$tmp/version.json"
  for name; do
    id=$(jq -er .imageID "$root/_output/images/$name.json")
    "$runtime" save -o "$tmp/image.tar" "$id" >/dev/null
    echo "$name, image $id:"
    if [[ -n $report ]]; then
      rm -f "$tmp/scan.json"
      # No trivy.yaml or .trivyignore from the working directory.
      if "$bin" image --input "$tmp/image.tar" --cache-dir "$tmp/cache" --skip-db-update \
        --scanners vuln --config '' --ignorefile '' \
        --format json --output "$tmp/scan.json" --quiet "${quiet[@]}" &&
        # -e fails on an empty file and on JSON that is no report of Trivy.
        jq -e --arg name "$name" --arg id "$id" 'select(.SchemaVersion) | {name: $name, imageID: $id, report: .}' \
          "$tmp/scan.json" >>"$tmp/reports.jsonl"; then
        jq -r '"vulnerabilities: \([.Results[]?.Vulnerabilities[]?] | length)"' "$tmp/scan.json"
      else
        failed+=("$name")
      fi
    elif ! "$bin" image --input "$tmp/image.tar" --cache-dir "$tmp/cache" --skip-db-update \
      --scanners vuln --config '' --severity HIGH,CRITICAL --ignore-unfixed \
      --ignorefile "$root/.trivyignore.yaml" --exit-code 1 --quiet "${quiet[@]}"; then
      failed+=("$name")
    fi
    rm -f "$tmp/image.tar"
  done
  if ((${#failed[@]} > 0)); then
    if [[ -n $report ]]; then
      echo "scan-images.sh: the scan failed for: ${failed[*]}" >&2
    else
      echo "scan-images.sh: fixable HIGH or CRITICAL vulnerabilities, or a failed scan, in: ${failed[*]}" >&2
    fi
    exit 1
  fi
  if [[ -n $report ]]; then
    jq -s --slurpfile v "$tmp/version.json" \
      '{trivy: $v[0].Version, database: $v[0].VulnerabilityDB.UpdatedAt, images: .}' "$tmp/reports.jsonl" >"$report"
  fi
}

# Sourcing defines the functions only, for hack/scan-images_test.sh.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
