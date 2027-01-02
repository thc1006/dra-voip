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

# g3.sh runs the lab steps of a G3 run for test/e2e/g3/cmd/run -env=lab, on
# the lab host, with the lab lock held by the caller:
#
#   g3.sh install STAGE OUT [g2 seed=N [relays | blocks-on=worker-a] [kamailio-on=worker-a] [media-ports=N] [hash-table-tout=N] [rollback [untracked] | baseline | learning-delayed | kubevoip | kubevoip=hostnetwork] [no-strict-source] [codec-change] [base | base-node] [load-uas | ten-uas] [declare-proxy] [handover]] [hold-relay] [faults] [relay-faults] [blocks=N]
#   g3.sh record STAGE OUT
#   g3.sh preflight STAGE
#
# install loads STAGE's images (as hack/lab/d11.sh's stage holds them) on
# cp and both workers and installs the chart for voip-ns1 and voip-ns2,
# with voip-controller on cp, and with one
# block of the demo's manifests on each worker (blocks=N gives each N, 1
# to 8); hold-relay sets relay.startDeadlineSeconds=0 for a case that
# keeps a relay bound and not started on purpose, and faults runs
# images.env's NODE_FAULTS, the dravoip_faults build that d11.sh's stage
# holds, as dra-voip-node; relay-faults runs RELAY_FAULTS, the relay's
# dravoip_faults build that g2stage.sh's stage holds, as the relays, and
# stops at once when images.env has none. With g2 it installs the G2 path
# as g2path.sh does, from g2stage.sh's stage, with seed N's blocks and
# sets, and with relays also g2path.sh's relay-1 and relay-2; blocks-on=worker-a puts
# the blocks on worker-a only, kamailio-on=worker-a runs Kamailio there, at
# 10.77.0.11:5060, and not on cp, media-ports=N gives each N media ports,
# hash-table-tout=N sets the chart's kamailio.hashTableTout to N s, and
# load-uas lists SIPp's UAs on ua-1 and ua-2 in Kamailio's UA list, and
# ten-uas sipcase lab's ua-e to ua-j, some of them on the same ports;
# declare-proxy tags ua-a's address there as a proxy's and sets
# kamailio.intermediaries;
# rollback sets kamailio.rollback and gives the relays images.env's
# RTPENGINE_ROLLBACK, which g2stage.sh -rollback puts into a stage, and
# stops at once when images.env has none; baseline installs the baseline
# builds that g2stage.sh -baseline puts into a stage, with blocks of their
# authority, in the same way; learning-delayed gives the relays
# RTPENGINE_DELAYED of g2stage.sh -delayed the same way;
# no-strict-source unsets kamailio.strictSource and codec-change sets
# kamailio.codecChange. base installs the chart and the images of the
# commit that g2stage.sh -base put into the stage, and base-node its
# dra-voip-node alone, for a run that upgrades to the stage's own; both
# also load the stage's images, and neither goes with rollback, baseline,
# learning-delayed, kubevoip, faults or relay-faults. kubevoip then also
# installs KubeVoIP as kubevoip.sh does, from a stage of g2stage.sh
# -kubevoip, with kubevoip=hostnetwork its relay on the nodes' network.
# untracked installs OUT/chart, a copy of the stage's whose g2.cfg does not
# set the flag track-state.
# handover sets node.handover and maxSurge 1.
# install keeps its words in OUT/install.txt.
# record writes what the run ran on to OUT/record: the lab host's kernel
# and platform, the cluster, the Pods, the logs of containers that ended
# before a restart, and each worker's containerd CDI module, image list and
# dra-voip-node log, read from the VM at the Node's address; a node
# whose VM does not answer is listed in skipped.txt and not read. After
# an install with g2 it also writes lib.sh's g2_record to OUT/record/g2;
# such an install writes Kamailio's config to OUT/record/g2-start. After
# one with kubevoip it writes KubeVoIP's objects and logs to
# OUT/record/kubevoip.
# preflight checks what a formal run needs of the host: STAGE matches
# its SHA256SUMS, ~/dra-voip-remote/QUIET exists, no remote gate job runs
# and THP_DEFRAG, the host's transparent hugepage defrag file, has defer or
# never, as labctl up wants it. Exit status 0, 2 for usage, 1 otherwise.

# lib.sh sets a, b and kc; commands for the VMs and for wait_for expand there.
# shellcheck disable=SC2016,SC2154
set -o errexit -o nounset -o pipefail

usage() {
  echo "usage: g3.sh install STAGE OUT [g2 seed=N [relays | blocks-on=worker-a] [kamailio-on=worker-a] [media-ports=N] [hash-table-tout=N] [rollback [untracked] | baseline | learning-delayed | kubevoip | kubevoip=hostnetwork] [no-strict-source] [codec-change] [base | base-node] [load-uas | ten-uas] [declare-proxy] [handover]] [hold-relay] [faults] [relay-faults] [blocks=N]" \
    "| g3.sh record STAGE OUT | g3.sh preflight STAGE" >&2
  exit 2
}
(($# >= 2)) || usage
case $1 in
install)
  (($# >= 3)) || usage
  for opt in "${@:4}"; do
    case $opt in
    baseline) baseline=1 ;;
    kubevoip) kubevoip=service ;;
    kubevoip=hostnetwork) kubevoip=hostnetwork ;;
    g2 | relays | rollback | untracked | learning-delayed | no-strict-source | codec-change | handover | base | base-node | hold-relay | faults | relay-faults | blocks=[1-8]) ;;
    load-uas) more_uas=-load ;;
    ten-uas) more_uas=-ten ;;
    declare-proxy) declare_proxy=1 ;;
    seed=*) seed=${opt#seed=} ;;
    blocks-on=worker-a) blocks_on=worker-a ;;
    kamailio-on=worker-a) kamailio_on=worker-a ;;
    media-ports=*) media_ports=${opt#media-ports=} ;;
    hash-table-tout=[1-9]*) hash_table_tout=${opt#hash-table-tout=} ;;
    *) usage ;;
    esac
  done
  if [[ " $* " == *" g2 "* ]]; then
    [[ ${seed:-} =~ ^[1-9][0-9]*$ ]] || usage
    # relays puts relay-2 on worker-b, which has no block with blocks-on.
    [[ -z ${blocks_on:-} || " $* " != *" relays "* ]] || usage
    m=${media_ports:-4}
    [[ $m =~ ^[1-9][0-9]*$ ]] || usage
    ((m % 4 == 0 && m <= 512)) || usage
    [[ ${hash_table_tout:-1} =~ ^[1-9][0-9]*$ ]] || usage
    # Each of these brings images of its own.
    [[ -z ${baseline:-} || ! " $* " =~ " "(rollback|learning-delayed|faults|relay-faults)" " ]] || usage
    [[ " $* " != *" rollback "* || " $* " != *" learning-delayed "* ]] || usage
    [[ " $* " != *" load-uas "* || " $* " != *" ten-uas "* ]] || usage
    [[ -z ${kubevoip:-} || ! " $* " =~ " "(rollback|baseline|learning-delayed|base|base-node)" " ]] || usage
    if [[ " $* " == *" base "* || " $* " == *" base-node "* ]]; then
      for opt in rollback baseline learning-delayed faults relay-faults; do [[ " $* " != *" $opt "* ]] || usage; done
      [[ " $* " != *" base "* || " $* " != *" base-node "* ]] || usage
    fi
    [[ " $* " != *" untracked "* || " $* " == *" rollback "* ]] || usage
  elif [[ -n ${baseline:-}${kubevoip:-}${seed:-}${blocks_on:-}${kamailio_on:-}${media_ports:-}${hash_table_tout:-}${more_uas:-}${declare_proxy:-} ]] || grep -qE ' (relays|rollback|untracked|learning-delayed|no-strict-source|codec-change|handover|base|base-node) ' <<<" $* "; then
    usage
  fi
  ;;
record) (($# == 3)) || usage ;;
preflight) (($# == 2)) || usage ;;
*) usage ;;
esac
cmd=$1 stage=$(realpath -e "$2") out=
if (($# >= 3)); then
  mkdir -p "$3/record"
  out=$(realpath -e "$3")
fi
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
# shellcheck source=hack/lab/kubevoip.sh
. "$(dirname "${BASH_SOURCE[0]}")/kubevoip.sh"

# untracked_chart copies the stage's chart to OUT/chart and takes the flag
# track-state out of its offers of a re-INVITE, so that RTPengine keeps no
# exchange to roll back to.
untracked_chart() {
  local cfg on='$var(ofl) = "track-state " + $shv(ngf);' off='$var(ofl) = $shv(ngf);'
  cp -r --no-preserve=mode "$stage/chart/" "$out/chart"
  cfg=$(<"$out/chart/files/g2.cfg")
  [[ $(grep -cF -- "$on" <<<"$cfg") == 1 ]] || { echo "g3.sh: the stage's g2.cfg does not set track-state once" >&2; exit 1; }
  printf '%s\n' "${cfg/"$on"/"$off"}" >"$out/chart/files/g2.cfg"
}

# kamailio_image copies the chart's Kamailio image from cp, the only VM that
# labctl pulls it on, to worker-a.
kamailio_image() {
  local ref
  ref=$(sed -nE 's/^  kamailio: ([^ ]+):[^:@/]+@/\1@/p' "$stage/chart/values.yaml")
  [[ -n $ref ]] || { echo "g3.sh: the stage's chart names no Kamailio image by its digest" >&2; exit 1; }
  on "$cp" "sudo ctr -n k8s.io images export --platform linux/amd64 - $ref" </dev/null |
    on "$a" 'sudo ctr -n k8s.io images import --platform linux/amd64 - >/dev/null'
}

install() {
  local hold="" blocks=1 node w ip opt relay_image="" rtpengine_image="" more_images="" chart="" images_env="" sets=()
  [[ " $* " != *" hold-relay "* ]] || hold=1
  for opt in "$@"; do [[ $opt != blocks=* ]] || blocks=${opt#blocks=}; done
  log "install"
  echo "$*" >"$out/install.txt"
  # shellcheck source=/dev/null
  . "$stage/images.env"
  # shellcheck disable=SC2153 # images.env sets NODE and NODE_FAULTS
  node=$NODE
  [[ " $* " != *" faults "* ]] || node=$NODE_FAULTS
  if [[ " $* " == *" relay-faults "* ]]; then
    [[ -n ${RELAY_FAULTS:-} ]] || { echo "g3.sh: $stage/images.env has no RELAY_FAULTS" >&2; exit 1; }
    relay_image=$RELAY_FAULTS
  fi
  if [[ " $* " == *" rollback "* ]]; then
    [[ -n ${RTPENGINE_ROLLBACK:-} ]] || { echo "g3.sh: $stage/images.env has no RTPENGINE_ROLLBACK; g2stage.sh -rollback makes a stage with it" >&2; exit 1; }
    rtpengine_image=$RTPENGINE_ROLLBACK more_images=images-rollback
    sets+=(--set kamailio.rollback=true)
  fi
  if [[ -n ${baseline:-} ]]; then
    [[ -n ${NODE_BASELINE:-} ]] || { echo "g3.sh: $stage/images.env has no NODE_BASELINE; g2stage.sh -baseline makes a stage with it" >&2; exit 1; }
    node=$NODE_BASELINE relay_image=$RELAY_BASELINE more_images=images-baseline
    sets+=(--set baseline=true)
  fi
  if [[ " $* " == *" learning-delayed "* ]]; then
    [[ -n ${RTPENGINE_DELAYED:-} ]] || { echo "g3.sh: $stage/images.env has no RTPENGINE_DELAYED; g2stage.sh -delayed makes a stage with it" >&2; exit 1; }
    rtpengine_image=$RTPENGINE_DELAYED more_images=images-delayed
  fi
  [[ " $* " != *" no-strict-source "* ]] || sets+=(--set kamailio.strictSource=false)
  [[ " $* " != *" codec-change "* ]] || sets+=(--set kamailio.codecChange=true)
  [[ " $* " != *" handover "* ]] || sets+=(--set node.handover=true --set node.metricsPort=0
    --set node.updateStrategy.maxSurge=1 --set node.updateStrategy.maxUnavailable=0)
  if [[ " $* " == *" base "* || " $* " == *" base-node "* ]]; then
    [[ -f $stage/images-base.env ]] || { echo "g3.sh: $stage has no images-base.env; g2stage.sh -base makes a stage with it" >&2; exit 1; }
    more_images=images-base
    # shellcheck source=/dev/null
    node=$(. "$stage/images-base.env" && echo "$NODE")
    cp "$stage/images-base.env" "$stage/commit-base" "$out/"
    [[ " $* " != *" base "* ]] || chart=$stage/chart-base images_env=images-base.env
  fi
  if [[ -n ${kubevoip:-} ]]; then
    [[ -d $stage/images-kubevoip ]] || { echo "g3.sh: $stage has no images-kubevoip; g2stage.sh -kubevoip makes a stage with it" >&2; exit 1; }
    more_images=images-kubevoip
  fi
  [[ -z ${declare_proxy:-} ]] || sets+=(--set kamailio.intermediaries=true)
  # The null takes the chart's own selector away.
  [[ -z ${kamailio_on:-} ]] || sets+=(--set "kamailio.listen=$media_a:5060"
    --set-json "kamailio.nodeSelector={\"node-role.kubernetes.io/control-plane\": null, \"kubernetes.io/hostname\": \"$kamailio_on\"}")
  if [[ " $* " == *" untracked "* ]]; then
    untracked_chart
    chart=$out/chart
  fi
  if [[ " $* " == *" g2 "* ]]; then
    g2_images
    [[ -z ${kamailio_on:-} ]] || kamailio_image
    # g2_images has read images.env again.
    [[ -z ${baseline:-} ]] || CONTROLLER=$CONTROLLER_BASELINE
    g2_manifests
    g2_chart "$node" ${hold:+--set relay.startDeadlineSeconds=0} ${hash_table_tout:+--set kamailio.hashTableTout=$hash_table_tout} \
      "${sets[@]}"
    g2_kamailio
    # record reads both again at the end.
    g2_config "$out/record/g2-start"
    kamailio_restarts >"$out/record/g2-start/logs/kamailio-restarts.txt"
    [[ -z $chart ]] || g2cfg_sha256 "$chart/files/g2.cfg" >"$out/record/g2-start/stage-g2.cfg.sha256"
    g2_blocks
    [[ " $* " != *" relays "* ]] || g2_relays
    [[ -z ${kubevoip:-} ]] || kv_install "$kubevoip"
    return
  fi
  images "$cp" >"$out/images-cp.txt"
  images "$a" >"$out/images-worker-a.txt"
  images "$b" >"$out/images-worker-b.txt"
  on "$a" 'sudo install -d -o root -g root -m 0700 /var/lib/dra-voip'
  on "$b" 'sudo install -d -o root -g root -m 0700 /var/lib/dra-voip'
  k create namespace voip-ns1
  k create namespace voip-ns2
  helm install dra-voip "$stage/chart" --kubeconfig "$kc" --namespace dra-voip-system --create-namespace --wait --timeout 5m \
    --set witness.source=none --set 'managedNamespaces={voip-ns1,voip-ns2}' \
    --set "images.node=$(digest "$node" "$out/images-worker-a.txt")" \
    --set "images.controller=$(digest "$CONTROLLER" "$out/images-cp.txt")" "${on_cp[@]}" \
    --set "relay.image=$(digest "${relay_image:-$RELAY}" "$out/images-worker-a.txt")" \
    --set "relay.rtpengineImage=$(digest localhost/dra-voip/rtpengine:mr26.0.1.33 "$out/images-worker-a.txt")" \
    --set relay.protocol=1 ${hold:+--set relay.startDeadlineSeconds=0} >"$out/helm.txt"
  "$stage/bin/manifests" -blocks "$blocks" -node worker-a,worker-b -ip "$a,$b" \
    -machine-uuid "$(k get node worker-a -o 'jsonpath={.status.nodeInfo.systemUUID}'),$(k get node worker-b -o 'jsonpath={.status.nodeInfo.systemUUID}')" >"$out/manifests.yaml"
  for w in worker-a worker-b; do
    ip=$a
    [[ $w == worker-b ]] && ip=$b
    "$stage/bin/nftrules" -node "$w" <"$out/manifests.yaml" >"$out/nft-$w.batch"
    on "$ip" 'sudo nft -c -f -' <"$out/nft-$w.batch"
    on "$ip" 'sudo nft -f -' <"$out/nft-$w.batch"
  done
  k apply -f "$out/manifests.yaml"
  wait_for 180 '[[ $(k get resourceslices -o json | jq "[.items[] | select(.spec.driver == \"dra.voip\") | .spec.devices[]] | length") == $((2 * blocks)) ]]'
}

# A worker's read that fails does not keep record from the others.
record() {
  local w ip words rc=0
  words=$(cat "$out/install.txt" 2>/dev/null) || true
  [[ " $words " != *" untracked "* ]] || chart=$out/chart
  out=$out/record
  # The runner refuses a record without these files.
  host_platform "$out" || log "the lab host's platform not read"
  record_cluster
  k get pods -A -o json >"$out/pods.json"
  previous_logs || log "the logs before a restart were not saved"
  for w in worker-a worker-b; do
    # record_cluster named a VM that does not answer.
    if grep -q "^$w " "$out/skipped.txt" 2>/dev/null; then continue; fi
    ip=$(node_ip "$w")
    cdi_module "$ip" >"$out/containerd-$w.txt" || rc=1
    on "$ip" 'sudo crictl images -o json' </dev/null >"$out/images-$w.json" || rc=1
    node_log "$w" --all-containers >"$out/dra-voip-node-$w.log" || rc=1
    [[ " $words " != *" kubevoip"* ]] || kv_proxy "$ip" >"$out/kube-proxy-$w.txt" || rc=1
  done
  # g2_record stops the workers' kubelets, which serve the logs.
  [[ " $words " != *" kubevoip"* ]] || kv_record "$out/kubevoip" || rc=1
  [[ " $words " != *" g2 "* ]] || g2_record "$out/g2" || rc=1
  return "$rc"
}

preflight() {
  (cd "$stage" && sha256sum --quiet -c SHA256SUMS) || { echo "g3.sh: the stage does not match its SHA256SUMS" >&2; exit 1; }
  [[ -e ~/dra-voip-remote/QUIET ]] || { echo "g3.sh: no ~/dra-voip-remote/QUIET" >&2; exit 1; }
  local jobs
  jobs=$(remote_jobs) || { echo "g3.sh: cannot count the remote gate jobs" >&2; exit 1; }
  ((jobs == 0)) || { echo "g3.sh: remote gate jobs run on this host" >&2; exit 1; }
  local defrag=${THP_DEFRAG:-/sys/kernel/mm/transparent_hugepage/defrag}
  grep -q '\[\(defer\|never\)\]' "$defrag" || { echo "g3.sh: $defrag is not at defer or never" >&2; exit 1; }
}

"$cmd" "${@:4}"
