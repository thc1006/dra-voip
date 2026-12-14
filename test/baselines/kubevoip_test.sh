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

# Usage: test/baselines/kubevoip_test.sh
#
# Runs test/baselines/kubevoip.sh in a copy of the repository whose hack
# scripts are fakes, with fake podman, docker, kubectl, curl, go and sleep
# on PATH, so no cluster or container is made. The copy's pinned sha256
# are those of the fakes' downloads. Each fake logs its arguments to
# $FAKE_LOG/<name> and to $FAKE_LOG/all. FAKE_FAIL=manifest and
# FAKE_FAIL=chart change a download. Set VERBOSE=1 to print passing checks
# too.

# The fakes' bodies are expanded when the fakes run.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
src=${here%/test/baselines}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
export FAKE_LOG=$tmp/log FAKE_FAIL=''

fake() { # DIR NAME BODY
  printf '#!/usr/bin/env bash\necho "$*" >>"$FAKE_LOG/%s"\necho "%s $*" >>"$FAKE_LOG/all"\n%s\n' \
    "${2##*/}" "${2##*/}" "$3" >"$1/$2"
  chmod +x "$1/$2"
}

manifest='  image: quay.io/metallb/controller:v0.16.2
  image: quay.io/metallb/speaker:v0.16.2'
sum() { local s; s=$(sha256sum <<<"$1"); echo "${s%% *}"; }

r=$tmp/root
mkdir -p "$r"/hack/{demo,kind} "$r/test/baselines" "$r/bin/v4.3.3" "$tmp/bin" "$tmp/out"
cp "$src/hack/demo/demo.sh" "$r/hack/demo/"
cp -r "$src/deployments" "$r/"
sed -e "s/^metallb_sha256=.*/metallb_sha256=$(sum "$manifest")/" -e "s/^kv_sha256=.*/kv_sha256=$(sum chart)/" \
  "$src/test/baselines/kubevoip.sh" >"$r/test/baselines/kubevoip.sh"
chmod +x "$r/test/baselines/kubevoip.sh"
fake "$r" hack/kind/cluster.sh '[[ $1 != create ]] || { mkdir -p "$3" && : >"$3/kubeconfig"; }'
fake "$r" hack/kind/build-node-image.sh 'mkdir -p "$1" && echo "{}" >"$1/node-image.json"'
fake "$r" hack/build-images.sh 'mkdir -p "${0%/hack/*}/_output/images"
echo "{\"imageID\": \"id1\"}" >"${0%/hack/*}/_output/images/$1.json"'
fake "$r" hack/fetch-helm.sh 'echo "${0%/hack/*}/bin"'
fake "$r/bin/v4.3.3" helm 'if [[ $1 == pull ]]; then
  c=chart
  [[ $FAKE_FAIL != chart ]] || c=other
  echo "$c" >"${*: -1}/kubevoip-0.6.8.tgz"
fi'

runtime='case "$1 $2" in
  "network inspect")
    if [[ ${0##*/} == docker ]]; then
      echo "[{\"IPAM\": {\"Config\": [{\"Subnet\": \"172.18.0.0/16\"}, {\"Subnet\": \"fc00:f853::/64\"}]}}]"
    else
      echo "[{\"subnets\": [{\"subnet\": \"fc00:f853::/64\"}, {\"subnet\": \"10.89.1.0/24\"}]}]"
    fi
    ;;
  "info --format") echo "[[Backing Filesystem extfs]]" ;;
  "image inspect") echo id1 ;;
esac'
fake "$tmp/bin" podman "$runtime"
fake "$tmp/bin" docker "$runtime"
fake "$tmp/bin" curl 'm=$MANIFEST
[[ $FAKE_FAIL != manifest ]] || m=other
while (($#)); do [[ $1 != -o ]] || echo "$m" >"$2"; shift; done'
fake "$tmp/bin" git 'echo c1'
fake "$tmp/bin" sleep ''
fake "$tmp/bin" lsmod 'printf "Module Size Used\nnf_tables 1 0\n"'
fake "$tmp/bin" kubectl ''

run() {
  rm -rf "$tmp/log" "$tmp/out" "$r/_output"
  mkdir "$tmp/log"
  rc=0
  PATH=$tmp/bin:$PATH MANIFEST=$manifest KIND_NODE_IMAGE_RECORD=$tmp/none/node-image.json \
    "$r/test/baselines/kubevoip.sh" "$tmp/out" >/dev/null 2>"$tmp/err" || rc=$?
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
logged() { grep -qF -- "$2" "$tmp/log/$1" 2>/dev/null; }
# before A B: a fake logged A before B.
before() {
  local a b
  a=$(grep -nF -- "$1" "$tmp/log/all" | head -n 1 | cut -d: -f1)
  b=$(grep -nF -- "$2" "$tmp/log/all" | head -n 1 | cut -d: -f1)
  [[ -n $a && -n $b ]] && ((a < b))
}

run
check "kubevoip succeeds" test "$rc" -eq 0
check "kubevoip takes its steps in order" test "$(cat "$tmp/out/steps.txt")" == "$(printf 'demo: %s\n' 'the node image' \
  "the call's images" 'the cluster' MetalLB KubeVoIP 'done')"
check "kubevoip builds no image of ours" test ! -e "$tmp/log/build-images.sh"
check "kubevoip deletes its cluster" logged cluster.sh "delete dravoip-g1-kubevoip $tmp/out/cluster"
check "kubevoip pins MetalLB's images by digest" test "$(cat "$tmp/out/upstream/metallb-pinned.yaml")" == \
  "$(printf '  image: %s\n' quay.io/metallb/controller:v0.16.2@sha256:34a6f107f29c4fc6e9d084a7f3bdb781aae7b5ee2b534195a2775ab68c09c503 \
    quay.io/metallb/speaker:v0.16.2@sha256:01666518b091a6651d68891c802db84b2219495d7e0e41c2e61c46f9976be231)"
check "kubevoip gives MetalLB .240 to .247 of the network" grep -qx -- '  - 10.89.1.240-10.89.1.247' "$tmp/out/upstream/l2.yaml"
check "kubevoip adds the pool once MetalLB runs" before "rollout status daemonset/speaker" "apply -f $tmp/out/upstream/l2.yaml"
check "kubevoip installs the chart it checked" logged helm \
  "install kubevoip $tmp/out/upstream/kubevoip-0.6.8.tgz --kubeconfig $tmp/out/cluster/kubeconfig --namespace kubevoip"
check "kubevoip installs the operator image of its values" logged helm "-f $r/deployments/baselines/kubevoip/values.yaml"
check "kubevoip applies the relay after the chart" before "install kubevoip" "apply -n kubevoip -f $r/deployments/baselines/kubevoip/relay.yaml"
check "kubevoip waits for the relay" logged kubectl "wait -n kubevoip --for=condition=Ready mediarelay/relay"

CONTAINER_RUNTIME=docker run
check "kubevoip on docker takes its pool from docker's network" grep -qx -- '  - 172.18.0.240-172.18.0.247' "$tmp/out/upstream/l2.yaml"

for f in manifest chart; do
  FAKE_FAIL=$f run
  check "kubevoip stops on a $f of another sha256" test "$rc" -ne 0
  check "kubevoip deletes its cluster after a $f of another sha256" logged cluster.sh "delete dravoip-g1-kubevoip"
done
check "kubevoip installs no chart of another sha256" test "$(grep -c install "$tmp/log/helm")" -eq 0
FAKE_FAIL=manifest run
check "kubevoip applies no manifest of another sha256" test ! -e "$tmp/log/kubectl"

if ((fails)); then
  echo "kubevoip_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "kubevoip_test: $passes checks passed"
