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

# Usage: hack/demo/demo.sh OUT_DIR
#
# The G1 demo on kind: creates the cluster, builds and loads the images,
# applies the demo's EndpointOwnerships, one block on each
# worker, installs the static nft rules and the chart, with voip-controller
# creating the relays that Relay objects ask for in voip-ns1 and voip-ns2.
# It asks for relay-1 on the first worker and waits for it to be Ready and to
# hold a RelayEpoch, then relay-2, which goes to the second worker, and
# relay-3, which stays Pending: no worker can allocate its claim. It places
# the G0a call through relay-1 with g0run and deletes relay-1, which
# voip-controller does not create again; relay-3 then gets relay-1's
# block, which dra-voip-node's events show to be Available before
# relay-3's Prepare. The relays run RTPengine without ConfirmStart
# (relay.demoMedia), so a block stays Starting during the call: a
# demo-only departure from G1, which has no media. A Go image is built
# again unless _output/images records it for HEAD; uncommitted changes stop
# the demo first. Before the cluster, the call's rtpengine and pjsua are
# built again unless _output/images records the image the runtime has, and a
# missing Kamailio image stops the demo. Every step goes to
# OUT_DIR/steps.txt; the cluster is deleted at the end unless DEMO_KEEP=1.
# CONTAINER_RUNTIME selects podman (default) or docker, as in hack/kind.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-demo by default.
# DEMO_SEED, if not 0, draws the blocks' ports and Kamailio sets from that
# seed, which the last line of OUT_DIR/manifests.yaml names.
# A change in the loaded kernel modules, but for an Azure VM's RDMA
# modules, fails the demo. The node image is the one
# KIND_NODE_IMAGE_RECORD describes, or the one built into
# _output/kind-node. OUT_DIR/summary holds a snapshot of the
# EndpointOwnerships, RelayEpochs and ResourceSlices after the chart,
# relay-1, relay-3's wait and relay-3's start, the relay ledgers at the
# end, and the log and event lines of dra-voip-node on each node;
# summary.txt says what each file shows.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
runtime=${CONTAINER_RUNTIME:-podman}
name=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-demo}
worker=$name-worker
worker2=$name-worker2
ns=voip-ns1
ns2=voip-ns2
rtpengine=localhost/dra-voip/rtpengine:mr26.0.1.33
pjsua=localhost/dra-voip/pjsua:2.18-35-g24abb067
kamailio=ghcr.io/kamailio/kamailio-ci:6.1.6@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4

if (($# != 1)); then
  echo "usage: $0 OUT_DIR" >&2
  exit 2
fi
# cluster.sh's rule, checked before the images are built.
if [[ ! $name =~ ^dravoip-g1-[a-z0-9-]+$ ]]; then
  echo "demo.sh: DRAVOIP_DEMO_CLUSTER $name does not start with dravoip-g1-" >&2
  exit 2
fi
mkdir -p "$1"
out=$(cd "$1" && pwd)
kubectl=(kubectl --kubeconfig "$out/cluster/kubeconfig")
export KIND_NODE_IMAGE_RECORD=${KIND_NODE_IMAGE_RECORD:-$root/_output/kind-node/node-image.json}
# shellcheck source=hack/keep.sh
source "$root/hack/keep.sh"

step() {
  current=$1
  echo "demo: $1" | tee -a "$out/steps.txt"
}

fail() {
  echo "demo: $*" | tee -a "$out/steps.txt" >&2
  exit 1
}

# wait_for SECONDS WHAT COMMAND... runs COMMAND every 2 s until it succeeds.
wait_for() {
  local end=$((SECONDS + $1))
  until "${@:3}" >/dev/null 2>&1; do
    ((SECONDS < end)) || fail "no $2 within $1 s"
    sleep 2
  done
}

# slice NODE prints the dra.voip slices of NODE.
slice() {
  "${kubectl[@]}" get resourceslices -o json |
    jq -e --arg n "$1" '.items[] | select(.spec.driver == "dra.voip" and .spec.nodeName == $n)'
}

epoch() {
  "${kubectl[@]}" get relayepochs -o json | jq -e '.items | length > 0'
}

# ended reads the relay's termination message from the watch of relay-1.
ended() {
  jq -r '.status.containerStatuses[]? | select(.name == "relay") |
    .state.terminated.message // empty' "$out/relay-watch.json" 2>/dev/null |
    head -n 1 >"$out/relay-termination.txt"
  [[ -s $out/relay-termination.txt ]]
}

# snapshot NAME STATE writes the objects to OUT_DIR/summary/NAME.json and,
# from that file, a line on what they hold after STATE to summary.txt.
snapshot() {
  local f=$out/summary/$1.json
  "${kubectl[@]}" get endpointownerships,relayepochs,resourceslices -o json >"$f"
  jq -r --arg f "$1.json" --arg state "$2" '
    def named(k): [.items[] | select(.kind == k) | .metadata.name];
    [.items[] | select(.kind == "ResourceSlice") | .spec.devices[]?] as $d |
    "\($f): \($state): EndpointOwnership [\(named("EndpointOwnership") | join(" "))], " +
    "RelayEpoch [\(named("RelayEpoch") | join(" "))], \($d | length) devices, " +
    "\([$d[] | select((.taints // []) | length > 0)] | length) tainted"' "$f" >>"$out/summary/summary.txt"
}

# node_logs writes the log of each dra-voip-node Pod, the event lines in
# it, and the Pod read after it, to OUT_DIR/summary, named by the Pod's
# node, and the logs of the containers that ended before a restart to
# OUT_DIR/previous.
node_logs() {
  local pods pod node f
  pods=$("${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    -o jsonpath='{range .items[*]}{.metadata.name} {.spec.nodeName}{"\n"}{end}')
  while read -r pod node; do
    f=node-$node
    "${kubectl[@]}" logs -n dra-voip-system "$pod" --all-containers >"$out/summary/$f.log"
    "${kubectl[@]}" get pod -n dra-voip-system "$pod" -o json >"$out/summary/$f-pod.json"
    sed -n 's/^dravoip-event //p' "$out/summary/$f.log" >"$out/summary/$f-events.jsonl"
    echo "$f.log: dra-voip-node's log on $node, $(wc -l <"$out/summary/$f.log") lines" >>"$out/summary/summary.txt"
    jq -rs --arg f "$f-events.jsonl" '"\($f): its \(length) events: " +
      (group_by(.kind) | map("\(.[0].kind) \(length)") | join(", "))' \
      "$out/summary/$f-events.jsonl" >>"$out/summary/summary.txt"
  done <<<"$pods"
  "$root/hack/lab/previous-logs.sh" "$out/previous" "${kubectl[@]}"
}

# mark NAME records in OUT_DIR/marks.tsv when NAME happened, by the host's
# CLOCK_REALTIME.
mark() {
  printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"
}

controller() {
  "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller -o json
}

# cluster_state WHEN writes what a G3 judge compares at WHEN: voip-controller's
# Pods and Leases, every Pod, the relay ledgers, the Relays, the RelayEpochs,
# the slices, the BlockQuarantines and the ResourceClaims.
cluster_state() {
  local k
  keep "$out/controller-$1.json" controller
  keep "$out/leases-$1.json" "${kubectl[@]}" get leases -n dra-voip-system -o json
  keep "$out/relays-$1.json" "${kubectl[@]}" get pods -A -o json
  keep "$out/ledgers-$1.json" "${kubectl[@]}" get configmaps -A --field-selector metadata.name=voip-relays-ledger -o json
  keep "$out/relayobjects-$1.json" "${kubectl[@]}" get relays -A -o json
  for k in relayepochs resourceslices blockquarantines; do
    keep "$out/$k-$1.json" "${kubectl[@]}" get "$k" -o json
  done
  keep "$out/resourceclaims-$1.json" "${kubectl[@]}" get resourceclaims -A -o json
}

# add_relay NS NAME NODE asks for relay NAME in NS, on NODE if not empty,
# with a Relay kept in OUT_DIR/relays, and waits for voip-controller to
# create its Pod.
add_relay() {
  mkdir -p "$out/relays"
  jq -n --arg ns "$1" --arg name "$2" --arg node "$3" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay",
    metadata: {name: $name, namespace: $ns}, spec: (if $node == "" then {} else {nodeNames: [$node]} end)}' >"$out/relays/$2.json"
  "${kubectl[@]}" create -f "$out/relays/$2.json"
  wait_for 60 "Pod $2 from voip-controller" "${kubectl[@]}" get -n "$1" pod "$2"
}

# unschedulable NS POD: POD has no node, and the scheduler found that no
# worker can allocate its claim.
unschedulable() {
  "${kubectl[@]}" get -n "$1" pod "$2" -o json | jq -e '.spec.nodeName == null and any(.status.conditions[]?;
    .type == "PodScheduled" and .reason == "Unschedulable" and (.message | contains("cannot allocate all claims")))'
}

# bound NS POD: POD is on a node and its claim is allocated.
bound() {
  "${kubectl[@]}" get -n "$1" pod "$2" -o json | jq -e '.spec.nodeName != null' &&
    claim "$1" "$2" | jq -e '.status.allocation != null'
}

# claim NS POD prints the ResourceClaim of POD.
claim() {
  "${kubectl[@]}" get -n "$1" resourceclaim -o json \
    "$("${kubectl[@]}" get -n "$1" pod "$2" -o jsonpath='{.status.resourceClaimStatuses[0].resourceClaimName}')"
}

# relay_flags NS POD sets flags to g0run m01's flags for relay POD on the
# first worker: the NG port and media ports of the block of its claim, and,
# for run.json, the relay as the cluster runs it: its container's argv and
# the ID its node gives the image.
relay_flags() {
  local relay image device block
  relay=$("${kubectl[@]}" get -n "$1" pod "$2" -o json | jq -c '.spec.containers[] | select(.name == "relay")')
  image=$("$runtime" exec "$worker" crictl inspecti -o json "$(jq -r .image <<<"$relay")" | jq -er .status.id)
  device=$(claim "$1" "$2" | jq -er '.status.allocation.devices.results[0].device')
  block=$("${kubectl[@]}" get endpointownerships -o json | jq -ec --arg d "$device" '.items[].spec.blocks[] |
    select(.name == $d)') || fail "no block $device in the EndpointOwnerships"
  flags=(-relay "$ip" -relay-ng-port "$(jq .gateIngress.port <<<"$block")"
    -relay-media "$(jq -r '"\(.mediaFirst)-\(.mediaLast)"' <<<"$block")" -relay-image "$image"
    -relay-argv "$(jq -c '.command + (.args // [])' <<<"$relay")")
}

# call NS POD DIR [ARG...] places the call of g0run m01, with ARGs, through
# relay POD on the first worker, and writes the run to DIR.
call() {
  relay_flags "$1" "$2"
  (cd "$root" && go run ./test/media/cmd/g0run m01 -out "$3" -network "$name" -subnet "$subnet" "${flags[@]}" "${@:4}")
}

# not_recreated NS POD: for 30 s, voip-controller, whose ledger keeps
# POD, does not create it again.
not_recreated() {
  for _ in {1..15}; do
    [[ -z $("${kubectl[@]}" get -n "$1" pod "$2" --ignore-not-found -o name) ]] ||
      fail "voip-controller created $2 again"
    sleep 2
  done
}

# freed_first DEVICE POD UID: in the event log of the first worker's
# dra-voip-node, DEVICE moved from Cooling to Available before POD's
# claim, of UID UID, was prepared.
freed_first() {
  jq -s -e --arg b "$1" --arg c "$3" '
    ([.[] | select(.kind == "block-state" and .data.block == $b and .data.from == "Cooling" and .data.to == "Available") | .seq] | max) as $free |
    ([.[] | select(.kind == "prepare-result" and .data.claim == $c and .data.cdiID != null) | .seq] | min) as $prep |
    $free != null and $prep != null and $free < $prep' "$out/summary/node-$worker-events.jsonl" >/dev/null ||
    fail "$2's claim was not prepared after $1 moved from Cooling to Available; see $out/summary/node-$worker-events.jsonl"
}

# nodes_watch IMAGE [NODE] records whether a node could have kept a
# component from starting, for NODE or for all nodes: OUT_DIR/image-nodes.txt
# lists those that have IMAGE, and nodes-watch.json watches NODE or all nodes.
nodes_watch() {
  local n
  for n in ${2:-$("${kubectl[@]}" get nodes -o jsonpath='{.items[*].metadata.name}')}; do
    if "$runtime" exec "$n" crictl inspecti -q "$1" >/dev/null 2>&1; then echo "$n"; fi
  done >"$out/image-nodes.txt"
  "${kubectl[@]}" get nodes ${2:+"$2"} --watch --output-watch-events -o json >"$out/nodes-watch.json" &
  nodes_pid=$! nodes_name=${2:-}
  wait_for 30 "watch of the Nodes" test -s "$out/nodes-watch.json"
}

# nodes_unwatch ends the watch; nodes-whole says that it ran until then and
# has the last version. The caller sources test/e2e/g3/watchlib.sh.
nodes_unwatch() {
  if kill -0 "$nodes_pid" 2>/dev/null &&
    watch_current "$out/nodes-watch.json" "${kubectl[@]}" get nodes ${nodes_name:+"$nodes_name"} -o json --request-timeout=10s; then touch "$out/nodes-whole"; fi
  kill "$nodes_pid" 2>/dev/null || true
  nodes_pid=
}

modules() {
  lsmod | awk 'NR > 1 {print $1}' | sort
}

finish() {
  local rc=$?
  if ((rc != 0)); then echo "demo: stopped at: $current" >>"$out/steps.txt"; fi
  if [[ -n ${watcher:-} ]]; then kill "${watcher[@]}" 2>/dev/null || true; fi
  if [[ -n ${nodes_pid:-} ]]; then kill "$nodes_pid" 2>/dev/null || true; fi
  # A script that sources this file may take a last look at the cluster.
  if declare -F last_look >/dev/null; then last_look || true; fi
  if [[ -n ${created:-} && ${DEMO_KEEP:-} != 1 ]]; then
    "$root/hack/kind/cluster.sh" delete "$name" "$out/cluster" || rc=1
  fi
  modules >"$out/modules-after.txt"
  # An Azure VM may load its network card's RDMA driver, mana_ib, and the
  # two modules that it needs at any time.
  local nic='^(ib_core|ib_uverbs|mana_ib)$'
  if ! diff <(grep -vE "$nic" "$out/modules-before.txt") \
    <(grep -vE "$nic" "$out/modules-after.txt") >"$out/modules-diff.txt"; then
    echo "demo: kernel modules changed; this run does not count:" >&2
    cat "$out/modules-diff.txt" >&2
    rc=1
  fi
  exit "$rc"
}

# kind_subnet prints the IPv4 subnet of the cluster's network, which has
# an IPv6 subnet too.
kind_subnet() {
  local subnets='.[0].subnets[].subnet'
  if [[ $runtime == docker ]]; then subnets='.[0].IPAM.Config[].Subnet'; fi
  "$runtime" network inspect "$name" | jq -r "first($subnets | select(contains(\":\") | not))"
}

# start_cluster IMAGE... starts OUT_DIR's records and the trap that ends
# the run, builds the node image and the call's IMAGEs where needed and
# creates the cluster.
start_cluster() {
  current=start
  : >"$out/steps.txt"
  mkdir -p "$out/summary"
  : >"$out/summary/summary.txt"
  modules >"$out/modules-before.txt"
  trap finish EXIT

  # The images build from HEAD, so a change not committed would not be in them.
  git -C "$root" diff --quiet HEAD || fail "the images build from HEAD; commit or stash the changes first"
  # docker's containerd image store gives an image the ID of its manifest, not
  # of its config as the nodes do, so g0run would not find the relay's image.
  # docker info runs on a line of its own, where its failure stops the demo.
  if [[ $runtime == docker ]]; then
    store=$(docker info --format '{{.DriverStatus}}')
    if [[ $store == *io.containerd.snapshotter* ]]; then
      fail "docker runs the containerd image store; the demo needs the classic store (features.containerd-snapshotter false)"
    fi
  fi

  step "the node image"
  if [[ ! -f $KIND_NODE_IMAGE_RECORD ]]; then
    "$root/hack/kind/build-node-image.sh" "$(dirname "$KIND_NODE_IMAGE_RECORD")"
  fi

  # g0run fails a call whose image lacks a build record of the same ID.
  step "the call's images"
  local missing=()
  for img in "$@"; do
    short=${img#localhost/dra-voip/}
    short=${short%%:*}
    id=$("$runtime" image inspect --format '{{.Id}}' "$img" 2>/dev/null) || true
    if [[ -z $id || $(jq -r .imageID "$root/_output/images/$short.json" 2>/dev/null) != "$id" ]]; then
      missing+=("$short")
    fi
  done
  ((${#missing[@]} == 0)) || "$root/hack/build-images.sh" "${missing[@]}"
  "$runtime" image inspect "$kamailio" >/dev/null 2>&1 || fail "image $kamailio is missing; run $runtime pull $kamailio"

  # A failed create deletes what it made and nothing else: the name may be
  # another run's cluster.
  step "the cluster"
  "$root/hack/kind/cluster.sh" create "$name" "$out/cluster"
  created=1
}

# built IMAGE... builds, in one run, the Go images that _output/images does
# not record for HEAD: an image built at another commit holds that commit's
# binary.
built() {
  local img missing=()
  for img; do
    if [[ $(jq -r .upstream.commit "$root/_output/images/$img.json" 2>/dev/null) != "$head" ]]; then
      missing+=("$img")
    fi
  done
  ((${#missing[@]} == 0)) || "$root/hack/build-images.sh" "${missing[@]}"
}

# manifests BLOCKS [ARG...] prints the demo's manifests of both workers,
# with BLOCKS blocks each, media_ports ports wide when set.
manifests() {
  (cd "$root" && go run ./hack/demo/manifests -seed "${DEMO_SEED:-0}" -blocks "$1" -node "$worker,$worker2" -ip "${ips[0]},${ips[1]}" \
    -machine-uuid "${uuids[0]},${uuids[1]}" "${@:2}" ${media_ports:+"-media-ports=$media_ports"})
}

# cluster_up [BLOCKS] starts the cluster and makes it, from the images to
# the nft rules, with BLOCKS blocks on each worker, 1 by default.
cluster_up() {
  start_cluster "$rtpengine" "$pjsua"

  step "the images"
  images=()
  head=$(git -C "$root" rev-parse HEAD)
  built dra-voip-node voip-controller voip-relay
  for img in dra-voip-node voip-controller voip-relay; do
    images+=("$(jq -r .image "$root/_output/images/$img.json")")
  done
  "$root/hack/kind/cluster.sh" load "$name" "${images[@]}" "$rtpengine" >"$out/digests.txt"
  mapfile -t digests <"$out/digests.txt"

  step "the demo's manifests"
  ips=() uuids=()
  for n in "$worker" "$worker2"; do
    ips+=("$("$runtime" inspect --format "{{(index .NetworkSettings.Networks \"$name\").IPAddress}}" "$n")")
    uuids+=("$("${kubectl[@]}" get node "$n" -o jsonpath='{.status.nodeInfo.systemUUID}')")
  done
  ip=${ips[0]}
  subnet=$(kind_subnet)
  manifests "${1:-1}" >"$out/manifests.yaml"

  step "the nft rules"
  for n in "$worker" "$worker2"; do
    "$root/hack/kind/nft.sh" "$n" "$out/manifests.yaml"
  done
}

# install_chart ARG... installs the chart, from chart if set, for the
# relays of both namespaces with the loaded images, and with ARGs, helm's
# own.
install_chart() {
  step "the chart"
  helm=$("$root/hack/fetch-helm.sh")/v4.3.3/helm
  "${kubectl[@]}" create namespace "$ns"
  "${kubectl[@]}" create namespace "$ns2"
  "$helm" install dra-voip "${chart:-$root/deployments/helm/dra-voip}" --kubeconfig "$out/cluster/kubeconfig" \
    --namespace dra-voip-system --create-namespace --wait --timeout 5m \
    --set "managedNamespaces={$ns,$ns2}" \
    --set "images.node=${digests[0]}" --set "images.controller=${digests[1]}" \
    --set "relay.image=${digests[2]}" --set "relay.rtpengineImage=${digests[3]}" --set relay.protocol=1 "$@"
  snapshot 1-chart "the chart installed"
}

# up [BLOCKS] makes the demo's cluster, from the node image to the chart.
up() {
  cluster_up "$@"
  install_chart --set relay.demoMedia=true --set witness.source=none
}

# blocks applies the demo's EndpointOwnerships and waits for the
# ResourceSlice of each worker.
blocks() {
  "${kubectl[@]}" apply -f "$out/manifests.yaml"
  for n in "$worker" "$worker2"; do
    wait_for 120 "ResourceSlice of $n" slice "$n"
  done
}

# A script that sources this file gets the functions above and no demo.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

up 1
step "the relay"
blocks
add_relay "$ns" relay-1 "$worker"
if ! "${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s; then
  # The Pod says why first; the claim would only say it is gone.
  "${kubectl[@]}" get -n "$ns" pod relay-1 -o jsonpath='{.status.phase} {.status.containerStatuses[*].state}{"\n"}' >&2 || true
  "${kubectl[@]}" logs -n "$ns" relay-1 --all-containers >&2 || true
  fail "relay-1 is not Ready"
fi
wait_for 60 RelayEpoch epoch
device=$(claim "$ns" relay-1 | jq -er '.status.allocation.devices.results[0].device')
snapshot 2-relay "relay-1 Ready with a RelayEpoch"

step "the second relay"
add_relay "$ns2" relay-2 ""
"${kubectl[@]}" wait -n "$ns2" --for=condition=Ready pod/relay-2 --timeout=300s || fail "relay-2 is not Ready"
node=$("${kubectl[@]}" get -n "$ns2" pod relay-2 -o jsonpath='{.spec.nodeName}')
[[ $node == "$worker2" ]] || fail "relay-2 runs on $node, not on $worker2"

step "relay-3 waits"
add_relay "$ns" relay-3 ""
wait_for 60 "PodScheduled condition of relay-3 that no node can allocate its claim" unschedulable "$ns" relay-3
claim "$ns" relay-3 | jq -e '.status.allocation == null' >/dev/null || fail "relay-3's claim is allocated"
snapshot 3-pending "relay-1 and relay-2 Ready, relay-3 Pending"

step "the call"
call "$ns" relay-1 "$out/call"

step "the relay's end"
"${kubectl[@]}" logs -n "$ns" relay-1 -c relay >"$out/relay.log"
# relay-1 is gone as soon as its containers stop, so its last status is
# taken from a watch started before the delete.
"${kubectl[@]}" get -n "$ns" pod relay-1 -o json --watch >"$out/relay-watch.json" &
watcher=$!
wait_for 10 "watch of relay-1" test -s "$out/relay-watch.json"
"${kubectl[@]}" delete -n "$ns" pod/relay-1 --wait=false
wait_for 60 "termination message of relay-1" ended
"${kubectl[@]}" wait -n "$ns" --for=delete pod/relay-1 --timeout=60s
kill "$watcher" 2>/dev/null || true
watcher=
not_recreated "$ns" relay-1

step "relay-3 takes the freed block"
# The block is cleaned and cooled for 30 s first. The wait stays well under
# the 5 minutes after which kube-scheduler tries an unschedulable Pod again
# anyway, so relay-3 is placed by the update of the block's ResourceSlice.
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-3 --timeout=120s || fail "relay-3 is not Ready"
node=$("${kubectl[@]}" get -n "$ns" pod relay-3 -o jsonpath='{.spec.nodeName}')
claim3=$(claim "$ns" relay-3)
got=$(jq -r '.status.allocation.devices.results[0].device' <<<"$claim3")
[[ $node == "$worker" && $got == "$device" ]] || fail "relay-3 runs on $node with $got, not on $worker with $device"
snapshot 4-relay-3 "relay-1 gone, relay-3 Ready on its block"

step "the summary"
node_logs
for n in "$ns" "$ns2"; do
  "${kubectl[@]}" get -n "$n" configmap voip-relays-ledger -o json >"$out/summary/ledger-$n.json"
  jq -r --arg f "ledger-$n.json" '"\($f): the relay ledger of voip-controller: " +
    (.data // {} | to_entries | map("\(.key)=\(.value)") | join(" "))' "$out/summary/ledger-$n.json" >>"$out/summary/summary.txt"
done
freed_first "$device" relay-3 "$(jq -r .metadata.uid <<<"$claim3")"
step "done"
