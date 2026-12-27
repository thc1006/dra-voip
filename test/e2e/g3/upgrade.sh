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

# Usage: UPGRADE_BASE=COMMIT test/e2e/g3/upgrade.sh OUT_DIR
#
# The check of an upgrade, a rollback and a second upgrade of the chart on
# kind, on the cluster that hack/demo/demo.sh makes, with its
# CONTAINER_RUNTIME and DEMO_KEEP. DRAVOIP_DEMO_CLUSTER names the cluster,
# dravoip-g1-g3-upgrade by default. It installs the chart and Go images of
# the commit UPGRADE_BASE, built in its worktree _output/upgrade-base/COMMIT
# unless that records them, and asks for relay-1 on the first worker,
# relay-2 on the second, whose first Pod voip-controller aborts as in D12 so
# that relay-2.2 runs there, and relay-3, which waits Pending. Then it
# upgrades to HEAD's chart and images, rolls back to the base with helm
# rollback and upgrades again, each step during a call of 180 s through
# relay-1 once both sides' media reach it. Each upgrade applies HEAD's CRDs
# first, as docs/operations.md says. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge UPGRADE OUT_DIR reads: the base commit, the
# digests of both builds, the calls, marks.tsv, and cluster_state's files
# before the first step and after each. The chart runs with both metrics
# ports set, and OUT_DIR/metrics-WHEN keeps a scrape of each dra-voip-node
# and voip-controller at the same times.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-upgrade}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"
# shellcheck source=hack/state-schemas.sh
source "$root/hack/state-schemas.sh"

# confirmations prints how many peer addresses RTPengine in relay-1 has
# confirmed, four for each call.
confirmations() {
  "${kubectl[@]}" logs -n "$ns" relay-1 -c relay | grep -c 'Confirmed peer address' || true
}

# starting: every block is Starting, as relay-1 and relay-2 hold them, in
# the slices, which show a new taint up to 10 s late.
starting() {
  "${kubectl[@]}" get resourceslices -o json | jq -e '[.items[] | select(.spec.driver == "dra.voip") | .spec.devices[]? |
    [.taints[]? | select(.key == "dra.voip/state") | .value][0]] | length > 0 and all(. == "Starting")'
}

media_after() {
  (($(confirmations) >= $1 + 4))
}

# during STEP HELM_ARG... runs helm with HELM_ARGs during a call through
# relay-1, then writes the cluster's state after the call as STEP. A helm
# or a call that fails is judged, so the run goes on.
during() {
  local seen rc=0
  seen=$(confirmations)
  call "$ns" relay-1 "$out/call-$1" -duration 180s &
  watcher=("$!")
  wait_for 120 "media of both sides at relay-1 for the $1" media_after "$seen"
  mark "$1"
  if [[ $2 == upgrade ]]; then
    make -C "$root" apply-crds KUBECTL="kubectl --kubeconfig $out/cluster/kubeconfig" || fail "make apply-crds failed"
  fi
  "$helm" "${@:2}" --kubeconfig "$out/cluster/kubeconfig" --namespace dra-voip-system >"$out/helm-$1.log" 2>&1 || rc=$?
  echo "$rc" >"$out/helm-$1-rc.txt"
  mark "$1-done"
  rc=0
  wait "${watcher[0]}" || rc=$?
  watcher=()
  echo "$rc" >"$out/call-$1-rc.txt"
  cluster_state "$1"
  scrape "$1"
}

# scrape WHEN writes the metrics of each dra-voip-node and voip-controller
# Pod, read through the API server's Pod proxy, to OUT_DIR/metrics-WHEN,
# by app name and node. A Pod that answers with an error or nothing, or a
# failed list of the Pods, leaves a .failed file with kubectl's error, if
# any.
scrape() {
  local pods pod app node port file
  mkdir -p "$out/metrics-$1"
  pods=$("${kubectl[@]}" get pods -n dra-voip-system -l 'app.kubernetes.io/name in (dra-voip-node,voip-controller)' \
    -o jsonpath='{range .items[*]}{.metadata.name} {.metadata.labels.app\.kubernetes\.io/name} {.spec.nodeName}{"\n"}{end}' \
    2>"$out/metrics-$1/pods.failed") || return 0
  rm "$out/metrics-$1/pods.failed"
  while read -r pod app node; do
    [[ -n $pod ]] || continue
    port=29400
    if [[ $app == voip-controller ]]; then port=9400; fi
    file=$out/metrics-$1/$app-$node
    if keep "$file.txt" "${kubectl[@]}" get --raw "/api/v1/namespaces/dra-voip-system/pods/$pod:$port/proxy/metrics" 2>"$file.failed" &&
      [[ -s $file.txt ]]; then
      rm "$file.failed"
    else
      rm -f "$file.txt" "$file.txt.tmp"
    fi
  done <<<"$pods"
}

# last_look writes the logs of dra-voip-node, before demo.sh deletes the
# cluster.
last_look() {
  node_logs
  "${kubectl[@]}" get pods -A -o json >"$out/pods-last.json"
}

# check_steps fails the run if a step's helm or call failed. helm rollback
# past HEAD's schema is meant to fail, and the judge checks that it did.
check_steps() {
  local base_reads head_writes rcs=("$out"/helm-*-rc.txt)
  read -r base_reads head_writes <"$out/schemas.txt"
  if ((head_writes > base_reads)); then rcs=("$out"/helm-upgrade*-rc.txt); fi
  if grep -qvx 0 "${rcs[@]}"; then fail "a helm step failed; see $out/helm-*.log"; fi
  if grep -qvx 0 "$out"/call-*-rc.txt; then fail "a call failed its checks; see $out/call-*/run.json"; fi
}

# A test that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

base=$(git -C "$root" rev-parse --verify "${UPGRADE_BASE:?the commit to install first}^{commit}")
tree=$root/_output/upgrade-base/$base
echo "$base" >"$out/base"
: >"$out/marks.tsv"
cluster_up 1
step "the base's images"
[[ -d $tree ]] || git -C "$root" worktree add --detach "$tree" "$base"
echo "$(reads "$tree") $(writes "$root")" >"$out/schemas.txt"
images=()
root=$tree head=$base built dra-voip-node voip-controller voip-relay
for img in dra-voip-node voip-controller voip-relay; do
  images+=("$(jq -r .image "$tree/_output/images/$img.json")")
done
keep "$out/digests-base.txt" "$root/hack/kind/cluster.sh" load "$name" "${images[@]}"
head_digests=("${digests[@]}")
mapfile -t digests <"$out/digests-base.txt"
# The base runs HEAD's RTPengine image, which is pinned.
digests+=("${head_digests[3]}")
chart=$tree/deployments/helm/dra-voip install_chart --set relay.demoMedia=true --set witness.source=none \
  --set node.metricsPort=29400 --set controller.metricsPort=9400

step "the blocks"
blocks
step "the relays"
add_relay "$ns" relay-1 "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s || fail "relay-1 is not Ready"
step "relay-2, aborted once"
# With kubelet on the second worker frozen, relay-2's claim is allocated
# and its UID unprepared before kubelet's first Prepare, so each Prepare
# is refused until voip-controller aborts the Pod after
# relay.startDeadlineSeconds, 120 s, and makes relay-2.2.
(cd "$root" && CGO_ENABLED=0 go build -o "$out/bin/prepare" ./hack/demo/prepare)
"$runtime" cp "$out/bin/prepare" "$worker2:/usr/local/bin/dravoip-prepare"
"$runtime" exec "$worker2" systemctl kill --signal STOP kubelet
add_relay "$ns2" relay-2 "$worker2"
wait_for 30 "relay-2 bound with its claim allocated" bound "$ns2" relay-2
keep "$out/claim-relay-2.json" claim "$ns2" relay-2
keep "$out/unprepare-relay-2.json" "$runtime" exec "$worker2" timeout 60 dravoip-prepare -unprepare -namespace "$ns2" -name "$(jq -r .metadata.name "$out/claim-relay-2.json")" \
  -uid "$(jq -r .metadata.uid "$out/claim-relay-2.json")"
"$runtime" exec "$worker2" systemctl kill --signal CONT kubelet
wait_for 300 "Pod relay-2.2 from voip-controller" "${kubectl[@]}" get -n "$ns2" pod relay-2.2
"${kubectl[@]}" wait -n "$ns2" --for=condition=Ready pod/relay-2.2 --timeout=300s || fail "relay-2.2 is not Ready"
step "relay-3, Pending"
add_relay "$ns" relay-3 ""
wait_for 60 "PodScheduled condition of relay-3 that no node can allocate its claim" unschedulable "$ns" relay-3
wait_for 60 "every block Starting in the slices" starting
cluster_state before
scrape before

upgrade=(upgrade dra-voip "$root/deployments/helm/dra-voip" --reset-then-reuse-values --wait --timeout 5m
  --set "images.node=${head_digests[0]}" --set "images.controller=${head_digests[1]}"
  --set "relay.image=${head_digests[2]}" --set "relay.rtpengineImage=${head_digests[3]}")
step "the upgrade during a call"
during upgrade "${upgrade[@]}"
step "the rollback during a call"
during rollback rollback dra-voip 1 --wait --timeout 5m
step "the second upgrade during a call"
during upgrade-2 "${upgrade[@]}"

keep "$out/history.json" "$helm" history dra-voip -o json --kubeconfig "$out/cluster/kubeconfig" --namespace dra-voip-system
check_steps
step "done"
