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

# d11.sh runs one variant of D11-G1, D11's serving, or one of COOLING's
# boot variants, on the lab host and collects what the check needs into
# OUT; go test -tags e2e -run 'TestD11$', 'TestD11G2$' or TestCoolingBootLab
# judges it.
#
#   d11.sh starting|prepared|register-early|serving|boot-quiet|boot-inbound|boot-table-late STAGE OUT
#
# It reverts the lab to its base snapshot with labctl, takes the lab lock,
# installs dra-voip on the cluster from STAGE, with voip-controller on cp,
# and D11-G1's observer on worker-a, sets up the variant, resets worker-a
# with virsh and collects the records of the new boot. STAGE holds chart/, images/*.oci.tar,
# images.env (NODE, NODE_FAULTS, CONTROLLER, RELAY: each image's name),
# and bin/ with manifests, nftrules (hack/kind/nftrules), observer,
# dra-voip-observer.service and prepare (with -unprepare). OUT/lab has the lab host's state before and
# after, and OUT.host what of it names other people's tables. From the lab lock on, ~/dra-voip-remote/QUIET
# exists, and the remote gate's jobs have ended before the first records;
# with LAB_PURPOSE=check, for a purpose check, neither: only formal runs,
# the default, keep other work off the host. Once it holds the lock the
# lab is marked to revert; at its end QUIET goes if this run set it.
# serving installs the G2 path from g2stage.sh's stage with seed
# DEMO_SEED and makes relay-1 the only candidate. Calls 1 and 2 are lab
# variant with the words in G0RUN_VARIANT, which give those of a formal
# run their netem, and -seed DEMO_SEED. Call 1 runs to its end; call 2 is
# in progress at the reset, or the run stops before it, and relay-r's
# steps come after its offer. Then it goes on as starting, and at its end
# lib.sh's g2_record writes OUT/record/g2. The install writes Kamailio's
# g2.cfg and Pod to OUT/record/g2-start.
# A boot variant counts a media packet of relay-1's block, deletes relay-1,
# resets worker-a while the block cools and, in the new boot, loads table
# inet dravoip again: at once, or in boot-table-late 45 s after
# dra-voip-node registered; boot-inbound then sends the block a packet.
# A run that stops after the new boot still collects the records of it,
# and its last step names the one it stopped after.
# Exit status: 0 when OUT is complete, 75 when the lab is locked or remote
# jobs did not drain, 1 otherwise.

# Commands for worker-a and for wait_for expand there, not here.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

usage() {
  echo "usage: d11.sh starting|prepared|register-early|serving|boot-quiet|boot-inbound|boot-table-late STAGE OUT" >&2
  exit 2
}
(($# == 3)) || usage
variant=$1 stage=$(realpath -e "$2") out=$3
case $variant in starting | prepared | register-early | boot-quiet | boot-inbound | boot-table-late) ;; serving)
  [[ ${DEMO_SEED:-} =~ ^[1-9][0-9]*$ && -n ${G0RUN_VARIANT:-} ]] || usage
  seed=$DEMO_SEED
  ;;
*) usage ;;
esac
quiet=1
case ${LAB_PURPOSE:-formal} in formal) ;; check) quiet= ;; *) usage ;; esac
mkdir -p "$out/before" "$out/after"
out=$(realpath -e "$out")
exec 2> >(tee -a "$out/stderr.txt" >&2)
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
# worker-a's boot ID after the reset; call 2's g2_call; g0run's lock fd;
# 1 from the new boot until its records are collected; the follower of
# worker-a's node log.
boot='' call2='' lock_fd=9 collect='' follow=''

# inspect_images saves the ID and labels of each image on worker-a, one
# JSON object an image.
inspect_images() {
  on "$a" "for i in $(cut -d' ' -f1 "$out/images-worker-a.txt" | tr '\n' ' '); do sudo crictl inspecti -o json \$i || exit; done" >"$out/images-worker-a.json"
}

install() {
  log "install"
  # shellcheck source=/dev/null
  . "$stage/images.env"
  cp "$stage/images.env" "$out/"
  images "$cp" >"$out/images-cp.txt"
  images "$a" >"$out/images-worker-a.txt"
  images "$b" >"$out/images-worker-b.txt"
  inspect_images
  # shellcheck disable=SC2153 # images.env sets NODE
  local node=$NODE
  [[ $variant == register-early ]] && node=$NODE_FAULTS
  # dra-voip-node's state directory, which the chart's hostPath needs.
  on "$b" 'sudo install -d -o root -g root -m 0700 /var/lib/dra-voip'
  observer
  k create namespace voip-ns1
  helm install dra-voip "$stage/chart" --kubeconfig "$kc" --namespace dra-voip-system --create-namespace --wait --timeout 5m \
    --set witness.source=none --set 'managedNamespaces={voip-ns1}' \
    --set "images.node=$(digest "$node" "$out/images-worker-a.txt")" \
    --set "images.controller=$(digest "$CONTROLLER" "$out/images-cp.txt")" "${on_cp[@]}" \
    --set "relay.image=$(digest "$RELAY" "$out/images-worker-a.txt")" \
    --set "relay.rtpengineImage=$(digest localhost/dra-voip/rtpengine:mr26.0.1.33 "$out/images-worker-a.txt")" \
    --set relay.protocol=1 --set relay.startDeadlineSeconds=0 >"$out/helm.txt"
  "$stage/bin/manifests" -blocks 2 -node worker-a,worker-b -ip "$a,$b" \
    -machine-uuid "$(k get node worker-a -o 'jsonpath={.status.nodeInfo.systemUUID}'),$(k get node worker-b -o 'jsonpath={.status.nodeInfo.systemUUID}')" >"$out/manifests.yaml"
  # Cleaning reads each block's media counter in table inet dravoip:
  # the batch hack/kind/nft.sh loads on kind, checked first.
  local w ip
  for w in worker-a worker-b; do
    ip=$a
    [[ $w == worker-b ]] && ip=$b
    "$stage/bin/nftrules" -node "$w" <"$out/manifests.yaml" >"$out/nft-$w.batch"
    on "$ip" 'sudo nft -c -f -' <"$out/nft-$w.batch"
    on "$ip" 'sudo nft -f -' <"$out/nft-$w.batch"
    on "$ip" 'sudo nft list table inet dravoip' >"$out/nft-$w.txt"
  done
  k apply -f "$out/manifests.yaml"
  wait_for 180 '[[ $(k get resourceslices -o json | jq "[.items[] | select(.spec.nodeName == \"worker-a\") | .spec.devices[]] | length") == 2 ]]'
}

# observer sets kubelet's verbosity to 4 on worker-a and installs
# D11-G1's observer there.
observer() {
  on "$a" 'set -e; sudo install -d -o root -g root -m 0700 /var/lib/dra-voip
    grep -q "^  verbosity: 4$" /var/lib/kubelet/config.yaml || sudo sed -i "s/^logging:$/logging:\n  verbosity: 4/" /var/lib/kubelet/config.yaml
    sudo systemctl restart kubelet'
  put "$a" "$stage/bin/observer" /tmp/observer
  put "$a" "$stage/bin/dra-voip-observer.service" /tmp/dra-voip-observer.service
  on "$a" 'set -e; sudo install -m 0755 /tmp/observer /usr/local/bin/dra-voip-observer
    sudo install -m 0644 /tmp/dra-voip-observer.service /etc/systemd/system/
    sudo systemctl daemon-reload; sudo systemctl enable --now dra-voip-observer'
  wait_for 120 'k wait --for=condition=Ready node/worker-a --timeout=5s'
}

# install_g2 installs the G2 path as g3.sh install g2 hold-relay does.
install_g2() {
  g2_images
  inspect_images
  observer
  g2_manifests
  # shellcheck disable=SC2153 # images.env sets NODE
  g2_chart "$NODE" --set relay.startDeadlineSeconds=0
  g2_kamailio
  # g2_record reads both again at the end.
  g2_config "$out/record/g2-start"
  kamailio_restarts >"$out/record/g2-start/logs/kamailio-restarts.txt"
  g2_blocks
}

ready() { [[ $(k get pod -n voip-ns1 "$1" -o 'jsonpath={.status.conditions[?(@.type=="Ready")].status}') == True ]]; }

# relay adds relay $1 on worker-a and prints its claim's name and UID once
# the claim is allocated.
relay() {
  # wait_for sees the locals, not $1.
  local name=$1 claim
  jq -n --arg name "$name" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: $name, namespace: "voip-ns1"},
    spec: {nodeNames: ["worker-a"]}}' | k create -f - >/dev/null
  wait_for 120 'k get pod -n voip-ns1 "$name" -o "jsonpath={.status.resourceClaimStatuses[0].resourceClaimName}" | grep -q .'
  claim=$(k get pod -n voip-ns1 "$name" -o 'jsonpath={.status.resourceClaimStatuses[0].resourceClaimName}')
  wait_for 120 'k get resourceclaim -n voip-ns1 "$claim" -o "jsonpath={.status.allocation}" | grep -q .'
  echo "$claim $(k get resourceclaim -n voip-ns1 "$claim" -o jsonpath='{.metadata.uid}')"
}

# save writes what the command $2... prints to the file $1. A file that was
# read whole is not read again, and a read that fails replaces nothing.
declare -A saved
save() {
  local f=$1 rc=0
  [[ -z ${saved[$f]:-} ]] || return 0
  "${@:2}" >"$f.part" || rc=$?
  ((rc != 0)) || saved[$f]=1
  if ((rc == 0)) || [[ ! -s $f ]]; then mv "$f.part" "$f"; else rm "$f.part"; fi
  return "$rc"
}

# capture records worker-a and the cluster into $out/$1.
capture() {
  local d=$out/$1
  save "$d/files.txt" on "$a" "sudo sha256sum /var/run/cdi/dra.voip-claim-$uid.json /var/lib/dra-voip/claims/$uid/endpoint.json" || true
  save "$d/checkpoint.json" on "$a" 'sudo cat /var/lib/kubelet/dra_manager_state' || true
  # A spec that an Unprepare removes meanwhile is skipped; a failed ssh
  # or sudo stops the run.
  save "$d/cdi-specs.json" on "$a" 'sudo sh -s' <<'EOF'
for f in /var/run/cdi/dra.voip-claim-*.json; do cat "$f" 2>/dev/null; done
true
EOF
  save "$d/boot-id.txt" on "$a" 'cat /proc/sys/kernel/random/boot_id'
  save "$d/node-boot-id.txt" k get node worker-a -o 'jsonpath={.status.nodeInfo.bootID}'
  save "$d/claims.json" k get resourceclaims -A -o json
  save "$d/snapshot.json" k get pods,resourceslices,endpointownerships,blockquarantines -A -o json
  save "$d/stat.txt" on "$a" 'exec 2>&1; sudo stat -c "%i %W %n" /var/lib/kubelet/plugins_registry/*; sudo ls -la /var/run/cdi /var/lib/dra-voip/claims' || true
  save "$d/cdi-fs.txt" on "$a" 'stat -f -c %T /var/run/cdi' || true
  state_db "$a" "$d/state"
  save "$d/relay-1-containers.txt" containers || true
}

# containers prints how many containers of relay-1 were made in this boot;
# nothing, not 0, when crictl fails. crictl also lists those of the boot
# before, exited.
containers() {
  on "$a" 'b=$(awk "/^btime /{print \$2}" /proc/stat) && p=$(sudo crictl pods --name "^relay-1$" -q) &&
    c=$(for i in $p; do sudo crictl ps -a --pod "$i" -o json || exit 1; done) &&
    echo "$c" | sed -n "s/.*\"createdAt\": *\"\([0-9]*\)\".*/\1/p" | awk -v b="$b" "\$1 >= b * 1e9 {n++} END {print n + 0}"'
}

# probe prints "spec" and "config" if claim $1's CDI spec and config
# directory are on worker-a, then "checked".
probe() {
  on "$a" "sudo test -e /var/run/cdi/dra.voip-claim-$1.json && echo spec; sudo test -d /var/lib/dra-voip/claims/$1 && echo config; echo checked" || true
}

# lab_state records the lab host into $out/lab/$1 for run.json's lab block:
# its kernel release, libvirt, QEMU and CPU model, the lab's nft table,
# the qdiscs of the lab's bridges and their ports, what the bridge
# netfilter check reads, and the SHA-256 of the host's nftables ruleset,
# ip rules and routing table 52, as name, size and bytes of each in name
# order. Those three name other people's tables, so they stay next to OUT,
# not in it.
# shellcheck disable=SC2024 # the user writes the files, not root
lab_state() {
  local d=$out/lab/$1 h=$out.host/$1 l f PATH=$PATH:/usr/sbin
  mkdir -p "$d"
  (umask 077 && mkdir -p "$h")
  date -u +%FT%T.%NZ >"$d/at.txt"
  jq -er .commit "$build/build.json" >"$d/lab-commit.txt"
  host_platform "$d"
  sudo -n nft -s list table bridge dravoip_lab >"$d/nft-ruleset.txt"
  sudo -n nft -j list ruleset bridge >"$d/bridge-ruleset.json"
  lsmod >"$d/lsmod.txt"
  for f in iptables ip6tables arptables; do
    f=/proc/sys/net/bridge/bridge-nf-call-$f
    [[ ! -e $f ]] || echo "${f##*/} $(cat "$f")"
  done >"$d/bridge-nf-call.txt"
  for l in lab-media lab-mgmt; do
    ip -d -j link show "$l" >"$d/link-$l.json"
    for f in "$l" $(ip -j link show master "$l" | jq -r '.[].ifname'); do
      echo "dev $f"
      tc qdisc show dev "$f"
    done
  done >"$d/qdiscs.txt"
  sudo -n nft -s list ruleset >"$h/nft-ruleset.txt"
  ip rule >"$h/ip-rule.txt"
  # With no table 52, ip prints [] and exits 2.
  ip -j route show table 52 >"$h/table52.json" || [[ $? == 2 && $(tr -d '[:space:]' <"$h/table52.json") == "[]" ]]
  for f in "$h"/*; do
    printf '%s\n%d\n' "${f##*/}" "$(stat -c %s "$f")"
    cat "$f"
  done | sha256sum | cut -d' ' -f1 >"$d/host-state-sha256.txt"
}

# packets prints the packets of the media counter of relay-1's block $dev
# on worker-a, then the time there in ns since the epoch. It fails and
# prints nothing when the counter is not read.
packets() { on "$a" "n=\$(sudo nft list counter inet dravoip media-$dev | sed -n 's/.*packets \\([0-9]*\\).*/\\1/p') && [ -n \"\$n\" ] && echo \"\$n\" && date +%s%N"; }

# send sends a UDP packet from worker-b to $media, relay-1's block's first
# media port, as COOLING does on kind.
send() {
  on "$b" "perl -MIO::Socket::INET - $media" <<'EOF'
IO::Socket::INET->new(Proto => "udp", PeerAddr => $ARGV[0])->send("x") or die "send: $!\n";
EOF
}

# moved greps dra-voip-node's events in the boot $boot for $dev moving
# from state $1, to $2 if given.
moved() { events block-state "\"block\":\"$dev\",\"from\":\"$1\",\"to\":\"${2:-}"; }

# follow_log copies dra-voip-node's log on worker-a to $followed as it is
# written, until unfollow: the reset takes from the VM what is not yet on
# its disk. It returns once the copy has begun.
followed=$out/before/dra-voip-node-followed.log
follow_log() {
  node_log worker-a -f >"$followed" 9>&- &
  follow=$!
  wait_for 30 '[[ -s $followed ]]' || true
}
unfollow() {
  [[ -z $follow ]] || { pkill -TERM -P "$follow"; wait "$follow"; } 2>/dev/null || true
  follow=
}

# reset resets worker-a and waits for its new boot and for dra-voip-node
# to register there.
reset() {
  local old
  # shellcheck disable=SC2034 # wait_for reads it
  old=$(cat "$out/before/boot-id.txt")
  # A copy that ended early does not show the log up to the reset.
  kill -0 "$follow" 2>/dev/null || mv "$followed" "$followed.ended"
  log "virsh reset"
  virsh -c qemu:///system reset dravoip-lab-worker-a >>"$out/steps.txt"
  wait_for 300 'boot=$(on "$a" "cat /proc/sys/kernel/random/boot_id") && [[ -n $boot && $boot != "$old" ]]'
  log "new boot $boot"
  unfollow
  collect=1
  wait_for 300 'events register'
  log "dra-voip-node registered"
}

# events greps dra-voip-node's events of kind $1 in the boot $boot for $2:
# kubectl logs may still show the container of the boot before.
events() { node_log worker-a | grep -F "\"bootID\":\"$boot\"" | grep -F "\"kind\":\"$1\"" | grep -q -F "${2:-}"; }

# records collects the logs of the new boot.
records() {
  # The container before the current one may have started in the new boot
  # too.
  save "$out/after/dra-voip-node-previous.log" node_log worker-a --previous || log "kubectl logs --previous: exit $?"
  save "$out/after/dra-voip-node.log" node_log worker-a
  save "$out/after/dra-voip-node-worker-b.log" node_log worker-b
  save "$out/after/observer.txt" on "$a" 'sudo cat /var/lib/dra-voip-observer/record; systemctl show -p ActiveState -p MainPID -p NRestarts dra-voip-observer'
  if [[ $variant == register-early ]]; then
    save "$out/after/fault-hits.log" on "$a" 'sudo cat /var/lib/dra-voip/fault-hits.log' || true
  fi
  save "$out/after/events.json" k get events -A -o json
  save "$out/after/journal.txt" on "$a" 'sudo journalctl -b -u kubelet -u containerd -u dra-voip-observer --no-pager -o short-iso-precise' || true
  collect=
}

# record_g2 writes the G2 record that NoteG2 reads. g2_record stops
# kubelet: after the run's last API read. NoteG2 needs the Pods as they
# are when g2_record reads the logs.
record_g2() {
  k get pods -A -o json >"$out/record/pods.json" || log "record/pods.json: exit $?"
  g2_record "$out/record/g2" || log "g2_record: exit $?"
}

labctl=$state/bin/current/labctl
log "revert"
"$labctl" revert -state "$state" >"$out/revert.txt" 2>&1 || {
  grep -q 'the lab is locked' "$out/revert.txt" && { log "the lab is locked"; exit 75; }
  log "revert failed"
  exit 1
}
exec 9>>"$HOME/.dra-voip-lab.lock"
flock -n 9 || { log "the lab is locked"; exit 75; }
printf 'pid %d\ncommand d11 %s\nstate %s\n' $$ "$variant" "$state" >"$HOME/.dra-voip-lab.lock"
# The mark first: from here on the lab may hold dra-voip, and only a
# revert removes the mark, also after a SIGKILL.
printf '{"schema": 1, "runID": "d11-%s", "reason": "d11.sh installs dra-voip", "at": "%s"}\n' \
  "$variant" "$(date -u +%FT%TZ)" >"$build/needs-revert"
# shellcheck disable=SC2329 # the trap calls it
finish() {
  local rc=$? last
  [[ -z $call2 ]] || { pkill -TERM -P "$call2"; wait "$call2"; } 2>/dev/null || true
  unfollow
  if ((rc != 0)); then
    last=$(sed -n 's/^20[0-9T:.-]*Z //p' "$out/steps.txt" | tail -1) || true
    if [[ -n $collect ]]; then
      # What the new boot shows and was not read; capture's last file says it ran.
      [[ -e $out/after/relay-1-containers.txt ]] || capture after || true
      records || true
    fi
    log "stopped, exit $rc, after: $last"
  fi
  [[ -z ${own_quiet:-} ]] || rm -f ~/dra-voip-remote/QUIET
}
trap finish EXIT
if [[ -n $quiet ]]; then
  mkdir -p ~/dra-voip-remote
  [[ -e ~/dra-voip-remote/QUIET ]] || own_quiet=1
  touch ~/dra-voip-remote/QUIET
  log "QUIET set"
fi
lab_state before
if [[ $variant == serving ]]; then
  # The build's record of Kamailio's image, which it pulled.
  cp "$build/images.json" "$out/lab-images.json"
  install_g2
  g2_relay voip-ns1 relay-1 worker-a
  claim voip-ns1 relay-1 >"$out/relay-1-claim.json"
  jq -r '"\(.metadata.name) \(.metadata.uid)"' "$out/relay-1-claim.json" >"$out/relay-1.txt"
  dev=$(jq -r '.status.allocation.devices.results[0].device' "$out/relay-1-claim.json")
  [[ -z $quiet ]] || drained
  log "call 1, then call 2 through relay-1's block $dev"
  read -ra words <<<"$G0RUN_VARIANT -seed $seed"
  g2_call call-1 20s "${words[@]}"
  wait_for 30 'packets >"$out/packets-call-1.txt"' || true
  g2_call call-2 3m "${words[@]}" </dev/null &
  call2=$!
  # Before the call g0run waits up to 15 min for the VMs' clocks, and its
  # other setup takes about 100 s.
  wait_for 1080 '[[ -e $out/call-2.exit ]] || (($(packets | head -1) > $(head -1 "$out/packets-call-1.txt")))' || true
else
  install
fi
if [[ $variant == starting || $variant == prepared || $variant == serving ]]; then
  log "relay-r, then its Unprepare through the plugin socket"
  relay relay-r >"$out/relay-r.txt"
  read -r rclaim ruid <"$out/relay-r.txt"
  wait_for 300 'ready relay-r'
  put "$a" "$stage/bin/prepare" /tmp/prepare
  on "$a" "sudo /tmp/prepare -unprepare -namespace voip-ns1 -name $rclaim -uid $ruid" >"$out/before/unprepare-relay-r.json"
fi
if [[ $variant == prepared || $variant == register-early ]]; then
  log "voip-relay's image removed from worker-a"
  on "$a" "sudo ctr -n k8s.io images ls -q | grep '^${RELAY%:*}[:@]' | xargs sudo ctr -n k8s.io images rm" >>"$out/steps.txt"
fi
[[ $variant == serving ]] || relay relay-1 >"$out/relay-1.txt"
read -r claim uid <"$out/relay-1.txt"
if [[ $variant == prepared || $variant == register-early ]]; then
  wait_for 180 'on "$a" "sudo test -e /var/lib/dra-voip/claims/$uid/endpoint.json"'
else
  wait_for 300 'ready relay-1'
fi
if [[ $variant == boot-* ]]; then
  dev=$(k get resourceclaim -n voip-ns1 "$claim" -o 'jsonpath={.status.allocation.devices.results[0].device}')
  media=$(k get resourceslices -o json | jq -r --arg d "$dev" \
    'first(.items[].spec.devices[]? | select(.name == $d) | "\(.attributes.localIP.string):\(.attributes.mediaFirst.int)")')
  echo "$dev $media" >"$out/cooling.txt"
  log "a packet to $dev, counted in the base it cools from"
  send
  wait_for 30 '(($(packets | head -1) > 0))'
fi
[[ -z $quiet ]] || drained
record_cluster
cdi_module "$a" >"$out/containerd-worker-a.txt"
cdi_module "$b" >"$out/containerd-worker-b.txt"
capture before
follow_log
node_log worker-a >"$out/before/dra-voip-node.log"
if [[ $variant == register-early ]]; then
  # Its hits are counted across restarts: the point fires in the new boot,
  # once the file is on the disk the reset keeps.
  on "$a" 'echo "[{\"point\":\"start/register-early\",\"action\":\"reorder\",\"count\":1}]" | sudo tee /var/lib/dra-voip/faults.json.tmp && sudo mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json && sudo sync -f /var/lib/dra-voip' >>"$out/steps.txt"
fi
if [[ $variant == boot-* ]]; then
  log "relay-1 deleted"
  k delete pod -n voip-ns1 relay-1 --wait=false
  boot=$(cat "$out/before/boot-id.txt")
  wait_for 120 'moved Cleaning Cooling'
  wait_for 60 'events unprepare-result "\"claim\":\"$uid\"}"'
  log "$dev Cooling, relay-1's claim unprepared"
  mkdir "$out/cooling"
  state_db "$a" "$out/cooling/state"
  node_log worker-a >"$out/cooling/dra-voip-node.log"
fi
if [[ $variant == starting || $variant == serving ]]; then
  # For C6: after the reset relay-1 and its claim may be gone.
  k get pod -n voip-ns1 relay-1 -o json >"$out/before/relay-1.json"
  claim voip-ns1 relay-1 >"$out/before/relay-1-claim.json"
fi
if [[ $variant == serving ]]; then
  # Last, to tell of call 2 right before the reset.
  packets >"$out/before/packets-first.txt" || true
  sleep 1
  packets >"$out/before/packets.txt" || true
  if [[ -e $out/call-2.exit ]]; then echo ended; else echo running; fi >"$out/before/call-2.txt"
  if [[ $(<"$out/before/call-2.txt") == ended ]] || ! (($(head -1 "$out/before/packets.txt") > $(head -1 "$out/before/packets-first.txt"))); then
    log "no reset: call 2 is not in progress through relay-1"
    # Call 1 is still judged, with the G2 record.
    wait "$call2" || true
    call2=
    record_g2
    exit 1
  fi
fi
reset
if [[ $variant == boot-* ]]; then
  # dra-voip-node's first round, before it registered, set the new base.
  state_db "$a" "$out/after/state-boot"
  if [[ $variant == boot-table-late ]]; then
    # Not wait_for: the block staying in Cooling is the expected end.
    log "no table inet dravoip for 45 s"
    end=$((SECONDS + 45))
    until moved Cooling || ((SECONDS >= end)); do sleep 2; done
    if moved Cooling; then
      log "$dev left Cooling without the table"
    else
      log "$dev stayed in Cooling for 45 s without the table"
    fi
  fi
  log "table inet dravoip again"
  on "$a" 'cut -d" " -f1 /proc/uptime; sudo nft -f -; sudo nft -a list table inet dravoip' <"$out/nft-worker-a.batch" >"$out/after/table.txt"
  if [[ $variant == boot-inbound ]]; then
    wait_for 30 'packets >"$out/after/packets-before.txt"'
    log "a packet to $dev"
    send
    wait_for 30 'packets >"$out/after/packets-after.txt" && (($(head -1 "$out/after/packets-after.txt") > 0))'
  fi
  # A block that stays is for the judge: the run goes on to its records.
  if wait_for 120 'moved Cooling'; then log "$dev left Cooling"; else log "$dev is still in Cooling"; fi
  k get blockquarantines -A -o json >"$out/after/quarantines.json"
fi
if [[ $variant == starting || $variant == prepared || $variant == serving ]]; then
  # At once: relay-r's Pod fails across the boot, and its claim goes with it.
  log "relay-r's Prepare again"
  k get resourceclaim -n voip-ns1 "$rclaim" -o json >"$out/after/relay-r-claim.json" || true
  put "$a" "$stage/bin/prepare" /tmp/prepare
  on "$a" "sudo /tmp/prepare -namespace voip-ns1 -name $rclaim -uid $ruid" >"$out/after/prepare-relay-r.json" ||
    log "prepare of relay-r's claim: exit $?"
  probe "$ruid" >"$out/after/relay-r-files.txt"
  state_db "$a" "$out/after/state-relay-r"
fi
if [[ $variant == prepared || $variant == register-early ]]; then
  wait_for 180 'events prepare-result "$uid"'
  log "kubelet prepared relay-1 again; voip-relay's image back"
  images "$a" >"$out/images-worker-a-after.txt"
  # The kubelet's back-off for the image pull reaches 5 min.
  wait_for 600 'ready relay-1'
  # Through the runtime: the chart's admission refuses kubectl exec.
  on "$a" 'c=$(sudo crictl ps --name "^relay$" --pod "$(sudo crictl pods --name "^relay-1$" --state ready -q)" -q)
    sudo crictl exec "$c" cat /etc/dra-voip/endpoint.json | sha256sum | cut -d" " -f1' >"$out/after/container-endpoint-sha256.txt"
fi
capture after
if [[ $variant == starting || $variant == serving ]]; then
  log "C6: a Pod made as voip-controller, its claim given relay-1's device"
  take_block voip-ns1 relay-1 relay-new "$out/before/relay-1.json" "$out/before/relay-1-claim.json"
  claim voip-ns1 relay-new >"$out/after/c6-claim.json"
  nuid=$(jq -r .metadata.uid "$out/after/c6-claim.json")
  wait_for 120 'events prepare-result "$nuid"' || true
  probe "$nuid" >"$out/after/c6-files.txt"
  state_db "$a" "$out/after/state-c6"
fi
records
if [[ $variant == serving ]]; then
  wait "$call2" || true
  call2=
  # Again: kubelet may try the Pod again only about a minute after
  # dra-voip-node registered. A Pod that failed is not started again.
  wait_for 120 'k get pod -n voip-ns1 relay-1 -o "jsonpath={.status.phase}" | grep -q -x Failed' || true
  log "relay-1's containers again"
  containers >"$out/record/relay-1-containers.txt" || log "record/relay-1-containers.txt: exit $?"
  record_g2
fi
lab_state after
log "done"
