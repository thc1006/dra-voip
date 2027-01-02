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

# lib.sh holds the helpers of the lab scripts, which source it after
# setting out, the directory of the run, and stage. It sets the lab's
# build, its kubeconfig kc, the VMs' addresses and the ssh options, from
# LAB_STATE or ~/dra-voip-lab, and approved_oracle, the file of the
# oracle that judges a check.

# Commands for the VMs and for wait_for expand there, not here.
# shellcheck disable=SC2016,SC2034,SC2154
state=${LAB_STATE:-$HOME/dra-voip-lab}
build=$state/builds/$(cat "$state/current")
kc=$build/kubeconfig
approved_oracle=$(dirname "${BASH_SOURCE[0]}")/../../test/media/oracle/approved/d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae.json
# cp, worker-a, worker-b, ua-1 and ua-2 on lab-mgmt (lab.G0b()); the workers on lab-media.
cp=10.78.0.10 a=10.78.0.11 b=10.78.0.12 ua1=10.78.0.21 ua2=10.78.0.22 media_a=10.77.0.11 media_b=10.77.0.12
ssh_opts=(-F none -o BatchMode=yes -o IdentitiesOnly=yes -i "$build/ssh/id_ed25519" -o "UserKnownHostsFile=$build/ssh/known_hosts"
  -o StrictHostKeyChecking=yes -o ConnectTimeout=10 -o ServerAliveInterval=5 -o ServerAliveCountMax=3)

# shellcheck source=hack/lab/relayident.sh
source "$(dirname "${BASH_SOURCE[0]}")/relayident.sh"

log() {
  local at
  # Not %3N: the date of uutils drops its leading zeros.
  at=$(date -u +%FT%T.%N)
  echo "${at:0:23}Z $*" | tee -a "$out/steps.txt" >&2
}
# A hung API server must not hold the lab: no call outlasts the longest wait.
k() { kubectl --kubeconfig "$kc" --request-timeout=6m "$@"; }
# on runs the shell command $2 on the VM at $1, with stdin.
on() { ssh "${ssh_opts[@]}" "dravoip@$1" -- "$2"; }
put() { scp -q "${ssh_opts[@]}" "$2" "dravoip@$1:$3"; }
# wait_for runs $2 every 2 s until it succeeds, for at most $1 s.
wait_for() {
  local end=$((SECONDS + $1))
  until eval "$2" >/dev/null 2>&1; do
    ((SECONDS < end)) || { log "not within $1 s: $2"; return 1; }
    sleep 2
  done
}

# stage_matches fails unless the stage has the files that g2stage.sh's
# SHA256SUMS lists, unchanged, and no other, or if find cannot list them all.
stage_matches() (
  cd "$stage" && sha256sum --quiet -c SHA256SUMS && {
    find . ! -type d ! -path ./SHA256SUMS -printf '%P\n' | grep -vxFf <(cut -c67- SHA256SUMS)
    [[ "${PIPESTATUS[*]}" == "0 1" ]] # grep exits 1 when it selects no line
  }
)

# images imports the archives, and those of the stage's directory
# more_images when it is set, into the containerd of the VM at $1 and
# names each by its digest too, as the chart takes images.
images() {
  local f
  for f in "$stage"/images/*.oci.tar ${more_images:+"$stage/$more_images"/*.oci.tar}; do put "$1" "$f" /tmp/; done
  on "$1" 'set -e; for f in /tmp/*.oci.tar; do sudo ctr -n k8s.io images import --platform linux/amd64 "$f" >/dev/null; rm "$f"; done
    sudo ctr -n k8s.io images ls | awk '\''$1 ~ /^localhost\/dra-voip\// && $1 !~ /@/ {print $1, $3}'\'' |
    while read -r n d; do sudo ctr -n k8s.io images tag --force "$n" "${n%:*}@$d" >/dev/null; echo "$n $d"; done'
}

# sipp_load loads the stage's SIPp image into podman on the UA VM at $1
# and prints its name, unless it is not the image that sipp.json records.
sipp_load() {
  local img id got
  img=$(jq -re .image "$stage/sipp/sipp.json") && id=$(jq -re .imageID "$stage/sipp/sipp.json") || return
  put "$1" "$stage/sipp/sipp.oci.tar" /tmp/sipp.oci.tar || return
  got=$(on "$1" "sudo podman load -q -i /tmp/sipp.oci.tar >/dev/null && rm /tmp/sipp.oci.tar && sudo podman image inspect --format '{{.Id}}' $img") || return
  [[ ${got#sha256:} == "${id#sha256:}" ]] || { log "$img on $1 is $got, not the stage's $id"; return 1; }
  echo "$img"
}

# sipp_vms loads SIPp on ua-1 and ua-2, with the scenarios of
# test/e2e/g2/load in /tmp/load, and starts the UAS on ua-2.
sipp_vms() {
  local ip f
  for ip in "$ua1" "$ua2"; do
    sipp=$(sipp_load "$ip") || return
    on "$ip" 'mkdir -m 0777 /tmp/load' || return
    for f in uac uas; do put "$ip" "$(dirname "${BASH_SOURCE[0]}")/../../test/e2e/g2/load/$f.xml" /tmp/load/ || return; done
  done
  sipp_ua "$ua2" uas 10.77.0.22 -sf uas.xml
}

# sipp_ua VM NAME IP ARG... starts SIPp in container dravoip-load-NAME of
# the VM, on the VM's network and in /tmp/load.
sipp_ua() {
  on "$1" "sudo podman run -d --name dravoip-load-$2 --network host -v /tmp/load:/load -w /load $sipp \
    sipp -i $3 -p 5070 -nostdin -trace_err -error_file $2.err ${*:4}" >/dev/null
}

# sipp_answers says whether the UAS on ua-2 still runs. A call that fails
# without it says nothing about the relay.
sipp_answers() {
  [[ $(on "$ua2" "sudo podman inspect --format '{{.State.Running}}' dravoip-load-uas" </dev/null) == true ]] ||
    { log "SIPp's UAS on ua-2 has ended"; return 1; }
}

# digest prints the digest name of image $1 in list $2.
digest() { awk -v n="$1" '$1 == n {split(n, p, ":"); print p[1] "@" $2}' "$2"; }

# on_cp are helm's values that run voip-controller on cp, off the workers
# that cases pause, revert or reset.
on_cp=(--set-json 'controller.nodeSelector={"node-role.kubernetes.io/control-plane": ""}'
  --set-json 'controller.tolerations=[{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists", "effect": "NoSchedule"}]')

# node_settings prints the port sysctls and the kubelet's cgroup settings
# and flags of the VM at $1, the values hack/kind/cluster.sh's probe reads
# in a kind node; STAGE holds no cluster.sh to share them from.
node_settings() {
  on "$1" 'sudo sh -s' <<'EOF'
echo "ipLocalPortRange=$(tr "\t" - </proc/sys/net/ipv4/ip_local_port_range)"
echo "ipLocalReservedPorts=$(cat /proc/sys/net/ipv4/ip_local_reserved_ports)"
echo "ipUnprivilegedPortStart=$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start)"
sed -n "s/^\(cgroupDriver\|cgroupRoot\): /\1=/p" /var/lib/kubelet/config.yaml
sed -n "s/^KUBELET_KUBEADM_ARGS=\"\(.*\)\"$/kubeletFlags=\1/p" /var/lib/kubelet/kubeadm-flags.env
EOF
}

# cdi_module prints the line of the CDI module in the build information of
# the running containerd on the VM at $1; the binary holds that line twice.
cdi_module() {
  on "$1" 'sudo sh -s' <<'EOF'
for p in /proc/[0-9]*; do
  [ "$(cat "$p/comm" 2>/dev/null)" = containerd ] &&
    exec grep -a -m1 -o -E 'dep[[:blank:]]tags\.cncf\.io/container-device-interface[[:blank:]][^[:space:]]+([[:blank:]][^[:space:]]+)?' "$p/exe"
done
exit 1
EOF
}

# previous_logs writes the logs of containers that ended before a restart
# to OUT/previous.
previous_logs() {
  "$(dirname "${BASH_SOURCE[0]}")/previous-logs.sh" "$out/previous" kubectl --kubeconfig "$kc" --request-timeout=6m
}

# record_cluster writes OUT/cluster.json from the running cluster, as
# cluster.sh record does on kind where it applies: the server version, the
# NodePort range and, for each node, whether it is a control plane, its
# nodeInfo, Ready condition and what node_settings prints. In place of a
# node image, it names the lab build the VMs come from. A node whose VM
# does not answer is written without the settings and named, with its
# address, in OUT/skipped.txt.
record_cluster() {
  local pods range n ip
  pods=$(k get pods -n kube-system -l component=kube-apiserver -o json)
  # Without a Pod read, the default range below would be a guess.
  jq -e '.items | length > 0' >/dev/null <<<"$pods" || { log "no kube-apiserver Pod read"; return 1; }
  range=$(jq -r 'first(.items[].spec.containers[].command[]
    | select(startswith("--service-node-port-range=")) | ltrimstr("--service-node-port-range=")) // ""' <<<"$pods")
  k get nodes -o 'jsonpath={range .items[*]}{.metadata.name} {.status.addresses[?(@.type=="InternalIP")].address}{"\n"}{end}' |
    while read -r n ip; do
      # A VM that does not answer, fenced or cut, has no settings and is
      # named in skipped.txt.
      if on "$ip" true </dev/null; then node_settings "$ip"; else echo "$n $ip" >>"$out/skipped.txt"; fi | jq -nR --arg name "$n" --argjson node "$(k get node "$n" -o json)" \
        '[inputs | capture("^(?<k>[^=]+)=(?<v>.*)") | {(.k): .v}] | add + {name: $name, nodeInfo: $node.status.nodeInfo,
          controlPlane: ($node.metadata.labels | has("node-role.kubernetes.io/control-plane")),
          ready: (first($node.status.conditions[]? | select(.type == "Ready") | {status, lastTransitionTime}) // null)}'
    done | jq -s --argjson server "$(k version -o json)" --arg range "${range:-30000-32767}" \
    --arg source "$([[ -n $range ]] && echo flag || echo default)" \
    --arg buildID "${build##*/}" --arg buildSHA256 "$(sha256sum <"$build/build.json" | cut -d' ' -f1)" \
    '{server: $server.serverVersion, serviceNodePortRange: $range, serviceNodePortRangeSource: $source, nodes: sort_by(.name),
      nodeImage: {notApplicable: "kubeadm on the lab VMs", labBuild: $buildID, labBuildSHA256: $buildSHA256}}' >"$out/cluster.json"
}

# host_platform writes the lab host's kernel release, its libvirt and QEMU
# versions and its CPU model to files in directory $1.
host_platform() {
  local v
  cat /proc/sys/kernel/osrelease >"$1/kernel-release.txt"
  v=$(LC_ALL=C virsh -c qemu:///system version) || return
  sed -n 's/^Using library: libvirt //p' <<<"$v" >"$1/libvirt-version.txt"
  sed -n 's/^Running hypervisor: QEMU //p' <<<"$v" >"$1/qemu-version.txt"
  sed -n '/^model name/{s/^model name[[:space:]]*: //p;q}' /proc/cpuinfo >"$1/cpu-model.txt"
}

# node_ip prints Node $1's lab-mgmt address, worker-c's for worker-a after D13.
node_ip() {
  local ip
  ip=$(k get node "$1" -o 'jsonpath={.status.addresses[?(@.type=="InternalIP")].address}') || return
  [[ -n $ip ]] || { log "Node $1 has no InternalIP address"; return 1; }
  echo "$ip"
}

# nodes_watch IMAGE [NODE] records whether a node could have kept a
# component from starting, for NODE or for all nodes: $out/image-nodes.txt
# lists those that have IMAGE, and nodes-watch.json watches NODE or all nodes.
nodes_watch() {
  local n
  for n in ${2:-$(k get nodes -o jsonpath='{.items[*].metadata.name}')}; do
    if on "$(node_ip "$n")" "sudo crictl inspecti -q '$1'" >/dev/null </dev/null; then echo "$n"; fi
  done >"$out/image-nodes.txt"
  kubectl --kubeconfig "$kc" get nodes ${2:+"$2"} --watch --output-watch-events -o json >"$out/nodes-watch.json" 3>&- &
  nodes_pid=$! nodes_name=${2:-}
  # shellcheck disable=SC2016 # wait_for evaluates it
  wait_for 30 'test -s "$out/nodes-watch.json"'
}

# nodes_unwatch ends the watch; nodes-whole says that it ran until then and
# has the last version. The caller sources test/e2e/g3/watchlib.sh.
nodes_unwatch() {
  if kill -0 "$nodes_pid" 2>/dev/null &&
    watch_current "$out/nodes-watch.json" k get nodes ${nodes_name:+"$nodes_name"} -o json --request-timeout=10s; then touch "$out/nodes-whole"; fi
  kill "$nodes_pid" 2>/dev/null || true
  nodes_pid=
}

# node_pod prints the name of dra-voip-node's Pod on node $1.
node_pod() { k get pod -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$1" -o name; }

# node_restart deletes dra-voip-node's Pod on node $1 and waits up to $2 s
# for another Pod of it there to register in the same boot.
node_restart() {
  local node=$1 old boot
  boot=$(k get node "$node" -o 'jsonpath={.status.nodeInfo.bootID}')
  old=$(node_pod "$node")
  log "restart dra-voip-node on $node, $old, boot $boot"
  k delete -n dra-voip-system "$old" || return 1
  wait_for "$2" 'registered "$node" "$boot" "$old"'
}

# registered: a Pod of dra-voip-node on node $1 other than $3 registered
# in boot $2.
registered() {
  local p
  p=$(node_pod "$1")
  [[ $p != "$3" ]] && k logs -n dra-voip-system "$p" | sed -n 's/^dravoip-event //p' |
    jq -s -e --arg b "$2" 'any(.[]; .kind == "register-result" and .bootID == $b and (.data | has("error") | not))'
}

# node_log prints the log of dra-voip-node on node $1, with the other
# arguments for kubectl logs.
node_log() {
  k logs -n dra-voip-system "$(node_pod "$1")" "${@:2}"
}
# block_ended says whether dra-voip-node on node $1 has logged block $2
# Available or Quarantined and nothing after it.
block_ended() {
  node_log "$1" | sed -n 's/^dravoip-event //p' |
    jq -s -e --arg b "$2" '[.[] | select(.kind == "block-state" and .data.block == $b)] | last | .data.to == "Available" or .data.to == "Quarantined"'
}

# freed NODE BLOCK: BLOCK of NODE drained and is Available again.
freed() {
  node_log "$1" --all-containers | sed -n 's/^dravoip-event //p' |
    jq -e -s --arg b "$2" '[.[] | select(.kind == "block-state" and .data.block == $b) | .data] |
      (map(.to) | index("Draining")) as $d | $d != null and any(.[$d:][]; .from == "Cooling" and .to == "Available")'
}

# state_db copies the state.db of the VM at $1 to $2.db and $2-again.db,
# one right after the other, until the two agree, at most five times: a
# write of dra-voip-node during a copy makes them differ. A copy that fails
# ends it and leaves $2.db as it was.
state_db() {
  on "$1" 'sudo cat /var/lib/dra-voip/state.db' >"$2-again.db" || return
  for _ in 1 2 3 4; do
    mv "$2-again.db" "$2.db"
    on "$1" 'sudo cat /var/lib/dra-voip/state.db' >"$2-again.db" || return
    cmp -s "$2.db" "$2-again.db" && return
  done
  log "${2#"$out/"}.db: no two of five copies in a row agree"
}

# node_state copies the state.db of the VM at $1 to OUT/state-$2.db, with
# kubelet stopped first and then dra-voip-node, so that no restarted node
# writes it; the revert that follows starts both again. It runs after a
# run's last API read. state-$2.db.sha256 is what the VM reads after the
# copy; a copy that differs is logged and kept. A failed step returns
# non-zero.
node_state() {
  local f=$out/state-$2.db c
  on "$1" 'sudo systemctl stop kubelet' || return
  c=$(on "$1" 'sudo crictl ps -q --label io.kubernetes.pod.namespace=dra-voip-system --label io.kubernetes.container.name=node') || return
  # A node in CrashLoopBackOff has no running container to stop.
  if [[ -n $c ]]; then on "$1" "sudo crictl stop ${c//$'\n'/ }" >/dev/null || return; fi
  on "$1" 'sudo cat /var/lib/dra-voip/state.db' >"$f" || return
  on "$1" 'sudo sha256sum /var/lib/dra-voip/state.db' | cut -d' ' -f1 >"$f.sha256" || return
  [[ $(sha256sum <"$f" | cut -d' ' -f1) == "$(cat "$f.sha256")" ]] || log "state-$2.db differs from the SHA-256 that $2 read after the copy"
}

# remote_jobs prints how many processes of the remote gate's jobs run
# in this home; a job's shell that only waits, as one does for QUIET to
# go, does not count. It fails when pgrep does not list processes.
remote_jobs() {
  local p home pids
  # The home as the jobs' working directories name it.
  home=$(cd ~ && pwd -P) || return
  # bash always sets EUID; the environment may lack USER.
  pids=$(pgrep -u "$EUID") || return
  # This shell is a process of that user, so the list is never empty.
  [[ $pids =~ ^[1-9][0-9]*($'\n'[1-9][0-9]*)*$ ]] || return
  for p in $pids; do
    case $(readlink "/proc/$p/cwd" 2>/dev/null) in
    *" (deleted)") ;;
    "$home"/dra-voip-remote/jobs/*) case $(cat "/proc/$p/comm" 2>/dev/null) in bash | sh | sleep | flock) ;; *) echo "$p" ;; esac ;;
    esac
  done | wc -l
}

# drained waits up to 40 min for the remote gate's jobs to end; QUIET,
# set with the lab lock and again each time round, keeps new ones from
# starting.
drained() {
  local n=0 jobs
  while :; do
    jobs=$(remote_jobs) || { log "cannot count the remote jobs"; exit 75; }
    ((jobs != 0)) || break
    ((n++ < 240)) || { log "remote jobs did not drain in 40 min"; exit 75; }
    touch ~/dra-voip-remote/QUIET
    sleep 10
  done
  log "remote jobs drained"
}

# The G2 path's install: g2path.sh and g3.sh run g2_images, g2_manifests,
# g2_chart, g2_kamailio, g2_blocks and g2_relays in this order, with seed
# set and blocks, the blocks per worker, 2 unless set. blocks_on=worker-a
# puts them on worker-a only, and media_ports sets their width.

fenced() {
  k get controlterm kamailio-0 -o json |
    jq -e '.spec.term >= 1 and .status.fenceAck.term == .spec.term and .status.admission == "Open"'
}
acked() {
  k get setauthorities -o json |
    jq -e '.items | length > 0 and all(.status.revision >= .spec.revision and .status.readBack == "Matched")'
}
candidate() {
  k get setauthorities -o json | jq -e --arg c "$1" 'any(.items[];
    .spec.claimUID == $c and .spec.candidate and .status.revision >= .spec.revision and .status.readBack == "Matched")'
}
# claim_uid prints the UID that Pod $2 of namespace $1 holds its block
# with: its claim's, or in the baseline build its grant's.
claim_uid() {
  if [[ -n ${baseline:-} ]]; then
    k get -n "$1" pod "$2" -o jsonpath='{.metadata.annotations.dra\.voip/grant}'
  else
    claim "$1" "$2" | jq -r .metadata.uid
  fi
}
claim() { k get -n "$1" resourceclaim -o json "$(k get -n "$1" pod "$2" -o jsonpath='{.status.resourceClaimStatuses[0].resourceClaimName}')"; }
slices_of() { k get resourceslices -o json | jq --arg n "$1" '[.items[] | select(.spec.nodeName == $n) | .spec.devices[]] | length'; }
relay_epoch() { k get relayepochs -o json | jq -e --arg c "$1" 'first(.items[] | select(.spec.claimUID == $c))'; }
relay_ended() { relay_epoch "$1" | jq -e '.status.node.phase == "Ended"'; }

# g2cfg_sha256 hashes g2.cfg file $1 without the final newlines the chart drops.
g2cfg_sha256() { sed -z 's/\n*$//' "$1" | sha256sum | cut -d' ' -f1; }

# kamailio_restarts prints the UID of the Kamailio Pod and, of its
# kamailio container, the restart count, the container ID and the one in
# lastState, or -. The two IDs are the same while the container waits to
# restart. It fails unless exactly one Pod has that status.
kamailio_restarts() {
  k get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json |
    jq -er '[.items[] | .metadata.uid as $uid | .status.containerStatuses[]? | select(.name == "kamailio") |
      "\($uid) \(.restartCount) \(.containerID // "-") \(.lastState.terminated.containerID // "-")"] |
      if length == 1 then .[0] else error("\(length) Kamailio Pods have a status of container kamailio") end'
}

# follow_kamailio UID writes the log of Kamailio's Pod UID to its end, and
# fails when the Pod may stay: its container restarted or the read broke off.
follow_kamailio() {
  local pod got
  pod=$(k get pods -n kamailio -l app.kubernetes.io/name=kamailio -o jsonpath='{.items[0].metadata.name}') || return
  # In the foreground it stays in the script's process group, whose TERM ends it.
  timeout --foreground 1800 kubectl --kubeconfig "$kc" logs -n kamailio "$pod" -c kamailio -f >"$out/kamailio-pods/$1.log" || return
  got=$(k get pod -n kamailio "$pod" --ignore-not-found -o jsonpath='{.metadata.uid} {.metadata.deletionTimestamp}') || return
  [[ $got != "$1 " ]]
}

follower=
stop_follower() {
  [[ -n $follower ]] || return 0
  { pkill -TERM -P "$follower"; kill "$follower"; wait "$follower"; } 2>/dev/null || true
  follower=
}

# follow_end UID RESTARTS NEXT waits for the log of Pod UID, which Pod NEXT
# replaced, and adds to kamailio-pods.txt whether all of it was read.
follow_end() {
  local whole=cut
  if [[ -n $follower ]] && wait "$follower" && [[ $2 == 0 ]]; then whole=whole; fi
  follower=
  echo "$1 $3 $whole" >>"$out/kamailio-pods.txt"
}

# g2_images loads STAGE's images on cp and both workers.
g2_images() {
  local w
  log "images"
  # shellcheck source=/dev/null
  . "$stage/${images_env:-images.env}"
  cp "$stage/images.env" "$stage/commit" "$out/"
  images "$cp" >"$out/images-cp.txt"
  images "$a" >"$out/images-worker-a.txt"
  images "$b" >"$out/images-worker-b.txt"
  for w in "$a" "$b"; do on "$w" 'sudo install -d -o root -g root -m 0700 /var/lib/dra-voip'; done
}

# g2_inventory runs manifests for the seed's blocks on the lab-media addresses.
g2_inventory() {
  local n=worker-a,worker-b ip=$media_a,$media_b u=$uuids
  [[ ${blocks_on:-} != worker-a ]] || n=worker-a ip=$media_a u=${uuids%,*}
  "$stage/bin/manifests" -seed "$seed" -blocks "${blocks:-2}" -node "$n" -ip "$ip" -machine-uuid "$u" ${media_ports:+-media-ports "$media_ports"} ${baseline:+-baseline} "$@"
}

# g2_manifests writes the UA list, with the UAs that more_uas, a flag of
# path lab-ualist, adds, and ua-a's address tagged proxy when declare_proxy
# is set, and the seed's EndpointOwnerships.
g2_manifests() {
  log "the chart, seed $seed"
  "$stage/bin/path" lab-ualist ${more_uas:+"$more_uas"} >"$out/ua.list"
  if [[ -n ${declare_proxy:-} ]]; then
    sed -i 's/^1 10\.77\.0\.21 32 5060$/& proxy/' "$out/ua.list"
    grep -q ' proxy$' "$out/ua.list" || { log "no line of ua-a to declare a proxy in $out/ua.list"; return 1; }
  fi
  uuids=$(k get node worker-a -o 'jsonpath={.status.nodeInfo.systemUUID}'),$(k get node worker-b -o 'jsonpath={.status.nodeInfo.systemUUID}')
  g2_inventory >"$out/manifests.yaml"
}

# g2_chart installs the chart with Kamailio, its executor, relays of
# protocol 2 and dra-voip-node image $1, passing helm the rest. The relays
# run relay_image when it is set, else images.env's RELAY, and
# rtpengine_image, else the lab's RTPengine. chart is the chart's
# directory, the stage's unless set, for g2_record too, and images_env the
# file that names its images.
g2_chart() {
  local ns
  g2_inventory -sets >"$out/sets.yaml"
  for ns in kamailio voip-ns1 voip-ns2; do k create namespace "$ns"; done
  # shellcheck disable=SC2153 # images.env sets them
  helm install dra-voip "${chart:-$stage/chart}" --kubeconfig "$kc" --namespace dra-voip-system --create-namespace --wait --timeout 5m \
    --set witness.source=kamailio --set relay.protocol=2 --set 'managedNamespaces={voip-ns1,voip-ns2}' \
    --set "images.node=$(digest "$1" "$out/images-worker-a.txt")" \
    --set "images.controller=$(digest "$CONTROLLER" "$out/images-cp.txt")" "${on_cp[@]}" \
    --set "images.executor=$(digest "$EXECUTOR" "$out/images-cp.txt")" \
    --set "images.postgres=$(digest "$POSTGRES" "$out/images-cp.txt")" \
    --set "relay.image=$(digest "${relay_image:-$RELAY}" "$out/images-worker-a.txt")" \
    --set "relay.rtpengineImage=$(digest "${rtpengine_image:-localhost/dra-voip/rtpengine:mr26.0.1.33}" "$out/images-worker-a.txt")" \
    --set kamailio.listen=10.77.0.10:5060 --set-file "kamailio.uaList=$out/ua.list" "${@:2}" >"$out/helm.txt"
}

# g2_kamailio waits for Kamailio, the fence and the sets' read back.
g2_kamailio() {
  log "Kamailio and its executor"
  k wait -n kamailio --for=condition=Ready pod -l app.kubernetes.io/name=kamailio --timeout=300s
  wait_for 240 fenced
  k apply -f "$out/sets.yaml"
  wait_for 120 acked
}

# g2_config writes Kamailio's g2.cfg and the log of kamailio -c, which
# says whether Kamailio accepted it, into $1, and into kamailio/cfg-get.txt
# there what cfg.get answers for each setting of g2.cfg: a line with the
# setting as GROUP.NAME, a tab and the answer.
g2_config() {
  local kam=(k exec -n kamailio deploy/kamailio -c kamailio --) settings
  mkdir -p "$1/kamailio" "$1/logs"
  "${kam[@]}" kamailio -c -f /cfg/g2.cfg -M 16 >"$1/logs/kamailio-check.log" 2>&1 || true
  "${kam[@]}" cat /cfg/g2.cfg >"$1/kamailio/g2.cfg" || return
  mapfile -t settings < <(sed -nE 's/^([a-z_]+)[ \t]*=.*/core.\1/p; s/^modparam\("([a-z_]+)",[ \t]*"([a-z_0-9]+)".*/\1.\2/p' "$1/kamailio/g2.cfg" | sort -u)
  # shellcheck disable=SC2016 # the container's sh expands it
  "${kam[@]}" sh -c 'for s; do printf "%s\t%s\n" "$s" "$(kamcmd cfg.get "${s%%.*}" "${s#*.}" 2>&1 | tr "\n" " ")"; done' \
    _ "${settings[@]}" >"$1/kamailio/cfg-get.txt"
}

# g2_blocks loads each worker's table inet dravoip and publishes the blocks.
g2_blocks() {
  local w ip
  log "the blocks"
  for w in ${blocks_on:-worker-a worker-b}; do
    ip=$a
    [[ $w == worker-b ]] && ip=$b
    "$stage/bin/nftrules" -node "$w" <"$out/manifests.yaml" >"$out/nft-$w.batch"
    on "$ip" 'sudo nft -c -f -' <"$out/nft-$w.batch"
    on "$ip" 'sudo nft -f -' <"$out/nft-$w.batch"
    on "$ip" 'sudo nft list table inet dravoip' >"$out/nft-$w.txt"
  done
  k apply -f "$out/manifests.yaml"
  # The baseline build publishes no blocks.
  [[ -z ${baseline:-} ]] || return 0
  for w in ${blocks_on:-worker-a worker-b}; do
    wait_for 180 '[[ $(slices_of "$w") == ${blocks:-2} ]]'
  done
}

# g2_relay starts Relay $2 in namespace $1 on node $3, or on any node
# when $3 is empty, and waits for its Pod; unless $4 is nowait, for a
# relay that is to stay Pending, also for the Pod to be Ready and its
# claim's set to be a candidate. The waits are pod_s, ready_s and
# candidate_s seconds, 60, 300 and 120 unless set.
# A step that fails returns non-zero. uids keeps the claims' UIDs by
# relay: a stopped relay's claim is gone after the call.
g2_relay() {
  local n=$1 p=$2 w=$3
  declare -gA uids
  jq -n --arg ns "$n" --arg name "$p" --arg node "$w" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay",
    metadata: {name: $name, namespace: $ns}, spec: (if $node == "" then {} else {nodeNames: [$node]} end)}' | k create -f - || return
  wait_for "${pod_s:-60}" 'k get -n "$n" pod "$p"' || return
  [[ ${4:-} != nowait ]] || return 0
  k wait -n "$n" --for=condition=Ready "pod/$p" --timeout="${ready_s:-300}s" || return
  uids[$p]=$(claim_uid "$n" "$p") || return
  wait_for "${candidate_s:-120}" 'candidate "${uids[$p]}"'
}

# take_block NS POD NEW [PODFILE CLAIMFILE] makes Pod NEW in NS as
# voip-controller, with POD's spec on POD's node, and gives NEW's claim the
# allocation of POD's, which D02's test identity writes. POD and its claim
# are read from the files if given, as both may be gone, else from the API
# server. OUT keeps NEW.json and NEW-patch.json.
# What kubectl prints stays out of steps.txt, whose lines X04's judges read.
take_block() {
  local n=$1 p=$2 new=$3 writer=system:serviceaccount:default:e2e-allocation-writer uid
  (($# == 3)) || [[ -s $4 && -s $5 ]] || { echo "take_block: $4 or $5 is missing or empty" >&2; return 1; }
  k apply -f - <<'EOF' || return
apiVersion: v1
kind: ServiceAccount
metadata: {name: e2e-allocation-writer, namespace: default}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: e2e-allocation-writer}
rules:
- {apiGroups: [resource.k8s.io], resources: [resourceclaims/status], verbs: [get, update, patch]}
- {apiGroups: [resource.k8s.io], resources: [resourceclaims/binding], verbs: [update, patch]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: e2e-allocation-writer}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: e2e-allocation-writer}
subjects: [{kind: ServiceAccount, name: e2e-allocation-writer, namespace: default}]
EOF
  if (($# > 3)); then cat "$4"; else k get pod -n "$n" "$p" -o json; fi |
    jq --arg new "$new" '{apiVersion, kind, metadata: {name: $new, namespace: .metadata.namespace}, spec}' >"$out/$new.json" || return
  k --as system:serviceaccount:dra-voip-system:voip-controller create -f "$out/$new.json" || return
  wait_for 60 'claim "$n" "$new" | jq -e .metadata.uid' || return
  uid=$(k get pod -n "$n" "$new" -o jsonpath='{.metadata.uid}') || return
  if (($# > 3)); then cat "$5"; else claim "$n" "$p"; fi | jq --arg new "$new" --arg uid "$uid" \
    '{status: {allocation: .status.allocation, reservedFor: [{resource: "pods", name: $new, uid: $uid}]}}' >"$out/$new-patch.json" || return
  # RBAC applies the binding a moment after its create.
  wait_for 30 'k auth can-i patch resourceclaims.resource.k8s.io --subresource status -n "$n" --as "$writer"' || return
  k --as "$writer" patch -n "$n" resourceclaim "$(claim "$n" "$new" | jq -r .metadata.name)" \
    --subresource status --type merge --patch-file "$out/$new-patch.json"
}

# g2_relays starts relay-1 on worker-a and relay-2 on worker-b.
g2_relays() {
  log "the relays"
  g2_relay voip-ns1 relay-1 worker-a
  g2_relay voip-ns2 relay-2 worker-b
  k get endpointownerships -o json >"$out/endpointownerships.json"
}

# relay_media: RTPengine in relay $2 of namespace $1 has confirmed both
# sides' RTP and RTCP.
relay_media() { (($(k logs -n "$1" "$2" -c relay | grep -c 'Confirmed peer address') >= 4)); }

# relay_identity NS POD prints what relay POD on worker-a keeps while it runs,
# as handover.sh reads it on kind: its RelayEpoch, the taints its block
# is published with, and what relay_ident prints of it. It stops at the
# first read that fails, also where errexit is off.
relay_identity() {
  local c id
  c=$(claim "$1" "$2") || return
  k get relayepochs -o json | jq -r --arg c "$(jq -r .metadata.uid <<<"$c")" \
    '.items[] | select(.spec.claimUID == $c) | "epoch \(.metadata.name) \(.spec.epoch)"' || return
  k get resourceslices -o json | jq -r --arg d "$(jq -r '.status.allocation.devices.results[0].device' <<<"$c")" \
    '.items[] | select(.spec.nodeName == "worker-a") | .spec.devices[] | select(.name == $d) |
      "taints \([.taints[]? | "\(.key)=\(.value)"] | join(","))"' || return
  id=$(k get -n "$1" pod "$2" -o jsonpath='{.status.containerStatuses[?(@.name=="relay")].containerID}') || return
  on "$a" 'sudo bash -s' <<<"$(declare -f relay_ident)"$'\n'"relay_ident ${id#containerd://}"
}

# mark_id prints the run ID of the lab's mark to revert.
mark_id() { jq -r .runID "$build/needs-revert"; }

# g2_objects keeps the RelayEpochs, EndpointOwnerships and Pods that
# g0run's -g2 reads.
g2_objects() {
  k get relayepochs -o json >"$out/relayepochs.json"
  k get endpointownerships -o json >"$out/endpointownerships.json"
  k get pods -A -o json >"$out/relaypods.json"
}

# g2_call places call $1, lab m01 for Go duration $2, or lab variant
# with the words after $2, over the G2 path with the stage's g0run, under
# the run's mark and the lab lock on fd lock_fd, 3 when unset. OUT keeps
# the objects that -g2 reads, copies of them and the objects after the
# call named for it, and its exit status in $1.exit. With call_reverted set,
# lab m01 reads there the record of the worker reverted during the call. With
# call_g2cfg set to from or to, a helm step takes Kamailio during the call
# from the g2.cfg of the stage's older chart, or back to it.
g2_call() {
  local name=$1 rc=0 f how=(m01 ${call_reverted:+-reverted "$call_reverted"}
    ${call_g2cfg:+"-g2cfg-$call_g2cfg" "$stage/chart-base/files/g2.cfg"})
  (($# == 2)) || how=(variant "${@:3}")
  g2_objects
  for f in relayepochs endpointownerships; do cp "$out/$f.json" "$out/$name-$f.json"; done
  "$stage/bin/g0run" lab "${how[@]}" -state "$state" -out "$out/$name" -lock-fd "${lock_fd:-3}" -g2 "$out" \
    -g2-mark "$(mark_id)" -duration "$2" >"$out/$name.log" 2>&1 || rc=$?
  echo "$rc" >"$out/$name.exit"
  k get setauthorities -o json >"$out/$name-setauthorities.json"
  k get controlterms -o json >"$out/$name-controlterms.json"
}

# call_media returns once $2 shows the media of the call that g2_call, as PID
# $1, places. g0run waits up to 15 min for the VMs' clocks first. It returns 1
# when the call ended without media, or after 1080 s.
call_media() {
  local end=$((SECONDS + 1080)) ended=
  until eval "$2" >/dev/null 2>&1; do
    if [[ -n $ended ]] || ((SECONDS >= end)); then
      log "no media of the call: $2"
      return 1
    fi
    kill -0 "$1" 2>/dev/null || ended=1
    sleep 2
  done
}

# g2_pair starts g0run lab-pair with the arguments given over the G2 path
# into OUT/call, under the lab lock on fd 3, and puts its PID in pair.
g2_pair() {
  g2_objects
  "$stage/bin/g0run" lab-pair -g2 "$out" -state "$state" -out "$out/call" -lock-fd 3 "$@" >"$out/call.log" 2>&1 &
  pair=$!
}

# cut_ua starts the drops that cut lab UA $1 off for Go duration $2, with
# -media as $3 also those of its media, and puts g0run faults' PID in
# cut. Their records go to OUT/cut/injections/faults.json as they end.
cut_ua() {
  "$stage/bin/g0run" faults -cut "$1" -off "$2" "${@:3}" >"$out/cut-plan.json" || return
  "$stage/bin/g0run" faults -plan "$out/cut-plan.json" -out "$out/cut" -state "$state" -lock-fd 3 >"$out/cut.log" 2>&1 &
  cut=$!
}

# clock_probes probes the lab's five VMs as labctl's epsilon check does,
# every 2 ms for 10 s, into $1/clock/probe-VM.txt, but no VM that file $2
# names. It returns 1 when a probe failed, ended before TERM or had to be
# killed about 6 s after it.
clock_probes() {
  local rc=0 w ip p pids=()
  mkdir -p "$1/clock"
  for w in cp worker-a worker-b ua-1 ua-2; do
    grep -q "^$w " "$2" 2>/dev/null && continue
    case $w in
    # As in test/media/lab's inventory.
    ua-1) ip=10.78.0.21 ;;
    ua-2) ip=10.78.0.22 ;;
    *) ip=$(node_ip "$w") || { rc=1; continue; } ;;
    esac
    # In the foreground the probe stays in the run's process group, so that
    # Ctrl-C stops it too.
    timeout --foreground -k 5 60 "$stage/bin/probe" "$ip" 9500 2000 "$1/clock/probe-$w.txt" 2>"$1/clock/probe-$w.stderr" &
    pids+=($!)
  done
  sleep 10
  # To the probe, not to its timeout: with -k, uutils' timeout returns 124
  # when it gets a TERM, whatever the probe returned.
  for p in "${pids[@]}"; do pkill -TERM -P "$p" || rc=1; done
  # shellcheck disable=SC2016 # wait_for evaluates it
  wait_for 5 '! kill -0 "${pids[@]}"' || for p in "${pids[@]}"; do pkill -KILL -P "$p"; done
  for p in "${pids[@]}"; do wait "$p" || rc=1; done
  return "$rc"
}

# g2_kept copies FILE $1, which a driver kept in OUT for g2_record, to $2.
# It returns 1 when there is none or it is empty.
g2_kept() {
  [[ -s $kept/$1 ]] || return
  log "$1 is the copy that the driver kept"
  cp "$kept/$1" "$2"
}

# rtpengine_argv prints the arguments of the RTPengine in relay container $1.
rtpengine_argv() {
  local pid c kids
  pid=$(crictl inspect -o go-template --template "{{.info.pid}}" "$1") || return
  kids=$(cat /proc/"$pid"/task/*/children) || return
  for c in $kids; do
    [[ $(<"/proc/$c/comm") != rtpengine ]] || { tr '\0' ' ' <"/proc/$c/cmdline"; echo; return; }
  done
  return 1
}

# media_flags WHEN writes to OUT/media-WHEN what the media path runs with at
# a step of an upgrade: in argv.txt each relay's Pod, UID, image and its
# RTPengine's arguments, and in offer-flags.txt Kamailio's Pod and its
# $shv(ngf), the flags g2.cfg puts in every offer and answer.
media_flags() {
  local d=$out/media-$1 rc=0 pods node n p uid image id argv
  mkdir -p "$d"
  pods=$(k get pods -A -o json) || return
  while read -r node n p uid image id; do
    argv=$(on "$(node_ip "$node")" 'sudo bash -s' <<<"$(declare -f rtpengine_argv)"$'\n'"rtpengine_argv ${id#containerd://}") || { log "no RTPengine arguments of $n/$p"; rc=1; continue; }
    echo "$n/$p $uid $image $argv"
  done < <(jq -r '.items[] | . as $p | .status.containerStatuses[]? | select(.name == "relay" and .state.running) |
    "\($p.spec.nodeName) \($p.metadata.namespace) \($p.metadata.name) \($p.metadata.uid) \(.imageID) \(.containerID)"' <<<"$pods") >"$d/argv.txt"
  [[ -s $d/argv.txt ]] || rc=1
  { kamailio_restarts && k exec -n kamailio deploy/kamailio -c kamailio -- kamcmd pv.shvGet ngf; } >"$d/offer-flags.txt" || rc=1
  return "$rc"
}

# g2_record writes the record of the G2 path into $1, its log lines
# too: Kamailio's g2.cfg, UA list, kamailio -c log, cfg.get answers,
# logs and restart counts, the stage's g2.cfg hash, the executor's log
# and Events, the log of each relay whose container ran, the
# SetAuthorities, ControlTerms and RelayEpochs, the NG journal of each
# epoch, but of no owner that another replaced under the same Node name,
# 10 s of clock probes to each VM, and last each worker's state.db. It
# reads no VM that OUT/skipped.txt names, and no journal of a claim UID
# that is not a UID.
# It takes a journal that a driver kept as OUT/journal-NODE-UID.ng.journal
# and a relay's log as OUT/relay-NAMESPACE-NAME.log from there.
# A failed step does not stop the others; then it returns 1.
g2_record() {
  local kept=$out skipped=$out/skipped.txt out=$1 rc=0 n m c node uid w pods f
  g2_config "$out" || rc=1
  k exec -n kamailio deploy/kamailio -c kamailio -- cat /etc/kamailio/dra-voip/ua.list >"$out/kamailio/ua.list" || rc=1
  g2cfg_sha256 "${chart:-$stage/chart}/files/g2.cfg" >"$out/stage-g2.cfg.sha256" || rc=1
  n=$(kamailio_restarts) || rc=1
  k logs -n kamailio deploy/kamailio -c kamailio >"$out/logs/kamailio.log" || rc=1
  if [[ $n =~ ^[^\ ]+\ [1-9] ]]; then k logs -n kamailio deploy/kamailio -c kamailio --previous >"$out/logs/kamailio-previous.log" || rc=1; fi
  # The logs can show that Kamailio logged no guard line only when the
  # reads before and after them agree: then no restart or new Pod came
  # between.
  m=$(kamailio_restarts) || rc=1
  printf '%s\n' "$n" "$m" >"$out/logs/kamailio-restarts.txt" || rc=1
  k logs -n kamailio deploy/kamailio -c executor >"$out/logs/executor.log" || rc=1
  k get events -n kamailio -o json >"$out/events.json" || rc=1
  pods=$(k get pods -A -o json) || rc=1
  while read -r node n c; do
    grep -q "^$node " "$skipped" 2>/dev/null && continue
    f=relay-$n-$c.log
    g2_kept "$f" "$out/logs/$f" || k logs -n "$n" "$c" -c relay >"$out/logs/$f" || rc=1
  done < <(jq -r '.items[] | select(any(.status.containerStatuses[]?; .name == "relay" and .containerID)) |
    "\(.spec.nodeName) \(.metadata.namespace) \(.metadata.name)"' <<<"$pods")
  for c in setauthorities controlterms relayepochs endpointownerships; do k get "$c" -o json >"$out/$c.json" || rc=1; done
  while read -r node uid; do
    grep -q "^$node " "$skipped" 2>/dev/null && continue
    # The UID goes into a shell command on the VM.
    [[ $uid =~ ^[0-9a-f-]{36}$ ]] || { log "claim UID ${uid@Q} of a RelayEpoch on $node is not a UID"; rc=1; continue; }
    f=journal-$node-$uid.ng.journal
    g2_kept "$f" "$out/$f" ||
      on "$(node_ip "$node")" "sudo cat /var/lib/dra-voip/journal/$uid/ng.journal" </dev/null >"$out/$f" || rc=1
  done < <(jq -r --slurpfile eos "$out/endpointownerships.json" '.items[].spec as $re |
    select(any($eos[].items[]?.spec; .owners[-1].nodeName == $re.node and (.owners[-1].incarnation // 0) > ($re.incarnation // 0) and
      any(.blocks[]?; .name == $re.block)) | not) |
    "\($re.node) \($re.claimUID)"' "$out/relayepochs.json" 2>/dev/null)
  clock_probes "$out" "$skipped" || rc=1
  for w in worker-a worker-b; do
    grep -q "^$w " "$skipped" 2>/dev/null && continue
    node_state "$(node_ip "$w")" "$w" || { log "$w's state.db was not copied"; rc=1; }
  done
  return "$rc"
}
