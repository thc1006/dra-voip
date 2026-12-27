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

# Usage: test/baselines/kubevoip.sh OUT_DIR
#
# The KubeVoIP baseline on kind (test/baselines/README.md): KubeVoIP 0.6.8
# from its chart, its relay of deployments/baselines/kubevoip with two
# replicas behind LoadBalancer Services, MetalLB giving those Services
# addresses of the kind network, and the G0a call of g0run m01 through
# replica 0. The chart and the MetalLB manifest must match their sha256,
# and every image is pinned by digest. The cluster, its steps, DEMO_KEEP
# and CONTAINER_RUNTIME are those of hack/demo/demo.sh;
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-kubevoip by default.
# OUT_DIR/kubevoip.json records replica 0 as KubeVoIP reports it, its
# Service, Pod and image.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-kubevoip}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"

deploy=$root/deployments/baselines
kv_ns=kubevoip
kv_relay=$deploy/kubevoip/relay.yaml
# KubeVoIP's release v0.6.8 is commit 6fc8ec239ed9b7b62e91687c699baf2ece430c61;
# the sha256 is that of the chart's layer on ghcr.io.
kv_chart=oci://ghcr.io/kubevoip/charts/kubevoip
kv_version=0.6.8
kv_sha256=615652b9f97e5f65db354c911de9881f44e9e69147778116fea8c4c1bab741e1
metallb_url=https://raw.githubusercontent.com/metallb/metallb/v0.16.2/config/manifests/metallb-native.yaml
metallb_sha256=e5f7c268f114c446dc60aaad71b7cabf861f637743e033e354d7d48592807c6d
metallb_images=(
  quay.io/metallb/controller:v0.16.2@sha256:34a6f107f29c4fc6e9d084a7f3bdb781aae7b5ee2b534195a2775ab68c09c503
  quay.io/metallb/speaker:v0.16.2@sha256:01666518b091a6651d68891c802db84b2219495d7e0e41c2e61c46f9976be231
)

# checked FILE SHA256 fails unless FILE has that sha256.
checked() {
  local got
  got=$(sha256sum "$1")
  [[ ${got%% *} == "$2" ]] || fail "$1 has sha256 ${got%% *}, not $2"
}

# pool prints the addresses MetalLB gives: .240 to .247 of the cluster's
# network, as g0run names its hosts by the last byte (.205, .221 to .224).
pool() {
  local base=${subnet%/*}
  echo "${base%.*}.240-${base%.*}.247"
}

# metallb installs MetalLB with its images pinned and its pool.
metallb() {
  local f=$out/upstream/metallb-native.yaml img
  local pin=()
  mkdir -p "$out/upstream"
  curl -fsSL --proto '=https' --retry 3 -o "$f" "$metallb_url"
  checked "$f" "$metallb_sha256"
  for img in "${metallb_images[@]}"; do
    pin+=(-e "s|image: ${img%@*}\$|image: $img|")
  done
  sed "${pin[@]}" "$f" >"$out/upstream/metallb-pinned.yaml"
  "${kubectl[@]}" apply -f "$out/upstream/metallb-pinned.yaml"
  "${kubectl[@]}" -n metallb-system rollout status deployment/controller --timeout=300s
  "${kubectl[@]}" -n metallb-system rollout status daemonset/speaker --timeout=300s
  sed "s|POOL|$(pool)|" "$deploy/metallb/l2.yaml" >"$out/upstream/l2.yaml"
  # The pool goes through MetalLB's webhook, which may not serve yet.
  wait_for 120 "MetalLB's pool" "${kubectl[@]}" apply -f "$out/upstream/l2.yaml"
}

# kubevoip installs KubeVoIP's chart in its namespace and the relay of
# kv_relay.
kubevoip() {
  mkdir -p "$out/upstream"
  "$helm" pull "$kv_chart" --version "$kv_version" --destination "$out/upstream"
  checked "$out/upstream/kubevoip-$kv_version.tgz" "$kv_sha256"
  "$helm" install kubevoip "$out/upstream/kubevoip-$kv_version.tgz" --kubeconfig "$out/cluster/kubeconfig" \
    --namespace "$kv_ns" --create-namespace --wait --timeout 5m -f "$deploy/kubevoip/values.yaml"
  "${kubectl[@]}" apply -n "$kv_ns" -f "$kv_relay"
  "${kubectl[@]}" wait -n "$kv_ns" --for=condition=Ready mediarelay/relay --timeout=300s
}

# kubevoip_flags sets flags to g0run m01's flags for replica 0 of the
# relay: the address its Service got (its node's in HostNetwork mode),
# the Service's NG port, the media ports KubeVoIP gave it and, for
# run.json, its container's argv and the ID its node gives the image with
# the image's pinned reference. A KubeVoIP after 0.6.8 gives RTPengine an
# internal and an external interface, so the offer then names the external
# one for both UAs, as KubeVoIP's own gateway does.
# OUT_DIR/kubevoip.json gets what they come from.
kubevoip_flags() {
  local relay svc pod container image
  relay=$("${kubectl[@]}" get -n "$kv_ns" mediarelay relay -o json | jq -ec '.status.relays[] | select(.replica == 0)')
  svc=$("${kubectl[@]}" get -n "$kv_ns" service "$(jq -r .service <<<"$relay")" -o json)
  pod=$("${kubectl[@]}" get -n "$kv_ns" pods -l app.kubernetes.io/name=rtpengine,app.kubernetes.io/instance=relay-0 -o json |
    jq -ec '[.items[] | select(.metadata.deletionTimestamp == null)] | if length == 1 then .[0] else error("not one Pod") end')
  if jq -e .spec.hostNetwork <<<"$pod" >/dev/null; then
    jq -e --argjson r "$relay" 'any(.status.hostIPs[]; .ip == $r.externalAddress)' <<<"$pod" >/dev/null ||
      fail "KubeVoIP advertises $(jq -r .externalAddress <<<"$relay"), not its node's address"
  else
    jq -e --argjson r "$relay" '.status.loadBalancer.ingress[0].ip == $r.externalAddress' <<<"$svc" >/dev/null ||
      fail "KubeVoIP advertises $(jq -r .externalAddress <<<"$relay"), not its Service's address"
  fi
  container=$(jq -c '.spec.containers[] | select(.name == "rtpengine")' <<<"$pod")
  image=$("$runtime" exec "$(jq -r .spec.nodeName <<<"$pod")" crictl inspecti -o json "$(jq -r .image <<<"$container")" | jq -er .status.id)
  flags=(-relay "$(jq -r .externalAddress <<<"$relay")"
    -relay-ng-port "$(jq '.spec.ports[] | select(.name == "control") | .port' <<<"$svc")"
    -relay-media "$(jq -r '"\(.media.start)-\(.media.end)"' <<<"$relay")" -relay-image "$image=$(jq -r .image <<<"$container")"
    -relay-argv "$(jq -c '.command + (.args // [])' <<<"$container")")
  if [[ $kv_version != 0.6.8 && $(printf '%s\n' "$kv_version" 0.6.8 | sort -V | head -n 1) == 0.6.8 ]]; then
    flags+=(-offer-flag direction=external -offer-flag direction=external)
  fi
  jq -n --argjson relay "$relay" --argjson svc "$svc" --argjson pod "$pod" --arg image "$image" --arg pool "$(pool)" '{
    relay: $relay, pool: $pool, imageID: $image,
    service: {name: $svc.metadata.name, type: $svc.spec.type, externalTrafficPolicy: $svc.spec.externalTrafficPolicy,
      ports: ($svc.spec.ports | length), ingress: $svc.status.loadBalancer.ingress},
    pod: {name: $pod.metadata.name, uid: $pod.metadata.uid, node: $pod.spec.nodeName, ip: $pod.status.podIP, hostIP: $pod.status.hostIP,
      hostNetwork: ($pod.spec.hostNetwork // false), image: ($pod.spec.containers[] | select(.name == "rtpengine") | .image)}
  }' >"$out/kubevoip.json.tmp"
  mv "$out/kubevoip.json.tmp" "$out/kubevoip.json"
}

# kubevoip_call DIR places the demo's call through replica 0 into DIR,
# with the flags of kubevoip_flags. It passes when g0run wrote run.json
# and its smoke.txt has the run and both tones ok and no failed check
# but the two rtp legs of one UA: g0run exits with 1, as the replica's
# first packets to a UA come from the node's address, so that UA's legs
# run via the node. kube-proxy's log, which says whether it could sync
# the Services, goes to DIR-kube-proxy.log. If no other check failed,
# the call is void when one of these three files is missing or empty,
# when smoke.txt or the log is cut, when smoke.txt has no ok line for
# the run or a tone, or no failed check though g0run failed, and when
# the log says that kubelet could not read a container's log. It is also
# void when the only other failed checks say that the evidence cannot be
# used.
kubevoip_call() {
  local rc=0 smoke=$1/smoke.txt log=$1-kube-proxy.log void='' legs='^failed rtp (ua-[ab] to relay-1|relay-1 to ua-[ab]): ' lines others uas line
  # kubeletError of test/e2e/g1/logcut.go, or a Pod's log that is cut before the next Pod's.
  local unread='unable to retrieve container logs for |container status is nil|failed to (try resolving symlinks in path|resolve log path|open log file|tail -?[0-9]+ lines of log file|seek [0-9]+ in log file|read log file|get parse function: unsupported log format:) "|.\[pod/'
  # The checks of unusable in test/e2e/g3/d08.go, and those that could not read the capture.
  local unusable='^failed ((run|capture [a-z]+|link-stats|rtp link type): |[^:]+: (not judged|capture not read))'
  # g0run refuses a DIR with files, and its smoke.txt would be the last run's.
  [[ ! -e $1 ]] || fail "$1 exists"
  kubevoip_flags
  (cd "$root" && go run ./test/media/cmd/g0run m01 -out "$1" -network "$name" -subnet "$subnet" "${flags[@]}") || rc=$?
  if "${kubectl[@]}" logs -n kube-system -l k8s-app=kube-proxy --prefix --tail=-1 >"$log.tmp" &&
    [[ -s $log.tmp && -z $(tail -c 1 "$log.tmp") ]] && ! grep -Eq "$unread" "$log.tmp"; then
    mv "$log.tmp" "$log"
  else
    void="kube-proxy's log is empty or cut, or could not be read"
    echo "demo: $void" >&2
  fi
  if [[ ! -s $1/run.json ]]; then
    void="g0run exited $rc and left no $1/run.json"
    echo "demo: $void" >&2
  fi
  [[ -s $smoke ]] || fail "void: g0run exited $rc and left no $smoke"
  if [[ -n $(tail -c 1 "$smoke") ]]; then
    void="$smoke ends inside a line"
    echo "demo: $void" >&2
  fi
  lines=$(head -n "$(wc -l <"$smoke")" "$smoke") # without a last line that is cut
  line=$(grep -Em 1 "$unusable" <<<"$lines" || true)
  if [[ -n $line ]]; then
    void="the call's evidence cannot be used: ${line#failed }"
    echo "demo: $void" >&2
  fi
  others=$(grep '^failed ' <<<"$lines" | grep -Ev "$legs|$unusable" || true)
  uas=$(grep -Ev "$unusable" <<<"$lines" | grep -Eo "$legs" | grep -o 'ua-[ab]' | sort -u | wc -l || true)
  if [[ -n $others ]] || ((uas > 1)); then
    fail "g0run exited $rc and its checks failed beyond one UA's rtp legs; see $smoke"
  fi
  [[ -z $line ]] || fail "void: $void"
  for line in run 'ua-a tone' 'ua-b tone'; do
    grep -qx "ok $line" <<<"$lines" || fail "void: $smoke has no ok line for $line"
  done
  ((rc == 0)) || grep -q '^failed ' <<<"$lines" || fail "void: g0run exited $rc and $smoke has no failed check"
  [[ -z $void ]] || fail "void: $void"
}

# A script that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

start_cluster "$rtpengine" "$pjsua"
subnet=$(kind_subnet)
helm=$("$root/hack/fetch-helm.sh")/v4.3.3/helm

step "MetalLB"
metallb
step "KubeVoIP"
kubevoip

step "the call"
kubevoip_call "$out/call"
step "done"
