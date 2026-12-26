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

# Usage: hack/release/push-images_test.sh
#
# Runs hack/release/push-images.sh in a throwaway repository with a stub
# podman that copies files out of a directory per image and logs each push.
# Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

# Keep throwaway repositories out of the caller's (git rebase --exec).
mapfile -t git_local < <(git rev-parse --local-env-vars)
wait "$!"
unset "${git_local[@]}"

script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/push-images.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$(dirname "${BASH_SOURCE[0]}")/../lib/selftest.sh"
rc=0 err=''
repo=$tmp/repo names=(dra-voip-node voip-controller voip-relay voip-kamailio-executor)

# The image ID is a directory of $tmp/images: create prints it as the
# container, cp copies CTR:PATH from it by the path's base name, and push
# writes the sha256 of the destination as the digest.
mkdir "$tmp/stub"
cat >"$tmp/stub/podman" <<EOS
#!/usr/bin/env bash
echo "\$*" >>"$tmp/log"
case \$1 in
  create) echo "\$2" ;;
  cp) cp "$tmp/images/\${2%%:*}/\$(basename "\${2#*:}")" "\$3" ;;
  push) printf 'sha256:%s' "\$(sha256sum <<<"\$5" | cut -d' ' -f1)" >"\$3" ;;
esac
EOS
chmod +x "$tmp/stub/podman"

run() {
  rc=0
  : >"$tmp/log"
  (cd "$repo" && PATH=$tmp/stub:$PATH "$script" "$tmp/out" ghcr.io/o/r v1.0.0) >/dev/null 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
# detail: what check prints under a fail.
detail() { echo "rc=$rc"; printf '%s\n' "$err"; }
has() { grep -qF -- "$1" <<<"$err"; }
pushes() { [[ $(grep -c '^push ' "$tmp/log" || true) == "$1" ]]; }
digest() { printf 'sha256:%s' "$(sha256sum <<<"$1" | cut -d' ' -f1)"; }

git -c core.hooksPath=/dev/null init -q "$repo"
git -C "$repo" -c user.name=T -c user.email=t@example.com commit -q --allow-empty -m one
commit=$(git -C "$repo" rev-parse HEAD)
mkdir -p "$repo/_output/images" "$tmp/out"
for name in "${names[@]}"; do
  mkdir -p "$tmp/images/id-$name"
  echo "binary $name" | tee "$tmp/out/$name" >"$tmp/images/id-$name/$name"
  echo "sbom $name" | tee "$tmp/out/$name.sbom.txt" >"$tmp/images/id-$name/sbom.txt"
  echo "{\"imageID\": \"id-$name\", \"upstream\": {\"version\": \"v1.0.0\", \"commit\": \"$commit\"}}" >"$repo/_output/images/$name.json"
done

run
check "same files: exit 0" [ "$rc" -eq 0 ]
check "same files: four pushes" pushes 4
check "same files: pushed by ID to the tag" grep -qx "push --digestfile .* id-voip-relay docker://ghcr.io/o/r/voip-relay:v1.0.0" "$tmp/log"
check "same files: images by digest" [ "$(<"$tmp/out/images.txt")" == "ghcr.io/o/r/dra-voip-node@$(digest docker://ghcr.io/o/r/dra-voip-node:v1.0.0)
ghcr.io/o/r/voip-controller@$(digest docker://ghcr.io/o/r/voip-controller:v1.0.0)
ghcr.io/o/r/voip-relay@$(digest docker://ghcr.io/o/r/voip-relay:v1.0.0)
ghcr.io/o/r/voip-kamailio-executor@$(digest docker://ghcr.io/o/r/voip-kamailio-executor:v1.0.0)" ]

echo other >"$tmp/images/id-voip-relay/sbom.txt"
run
check "other sbom: exit 1" [ "$rc" -eq 1 ]
check "other sbom: says so" has "voip-relay.sbom.txt in image id-voip-relay differs from $tmp/out/voip-relay.sbom.txt"
check "other sbom: no push" pushes 0
echo "sbom voip-relay" >"$tmp/images/id-voip-relay/sbom.txt"

echo other >"$tmp/images/id-dra-voip-node/dra-voip-node"
run
check "other binary: exit 1" [ "$rc" -eq 1 ]
check "other binary: no push" pushes 0
echo "binary dra-voip-node" >"$tmp/images/id-dra-voip-node/dra-voip-node"

# The last image, to show that every check comes before any push.
record=$repo/_output/images/voip-kamailio-executor.json
sed -i 's/v1\.0\.0/v1.0.1/' "$record"
run
check "other version: exit 1" [ "$rc" -eq 1 ]
check "other version: says so" has "voip-kamailio-executor.json is labeled version v1.0.1, not v1.0.0"
check "other version: no push" pushes 0
sed -i 's/v1\.0\.1/v1.0.0/' "$record"

git -C "$repo" -c user.name=T -c user.email=t@example.com commit -q --allow-empty -m two
run
check "older record: exit 1" [ "$rc" -eq 1 ]
check "older record: says so" has "_output/images/dra-voip-node.json is not of HEAD"
check "older record: no push" pushes 0

if ((fails)); then
  echo "push-images_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "push-images_test: $passes checks passed"
