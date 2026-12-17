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

# d11.sh runs one variant of D11-G1, or one of COOLING's boot variants, on
# the lab host and collects what the check needs into OUT; go test -tags e2e
# -run TestD11, or -run TestCoolingBootLab, judges it.
#
#   d11.sh starting|prepared|register-early|boot-quiet|boot-inbound|boot-table-late STAGE OUT
#
# It reverts the lab to its base snapshot with labctl, takes the lab lock,
# installs dra-voip on the cluster from STAGE and D11-G1's observer on
# worker-a, sets up the variant, resets worker-a with virsh and collects
# the records of the new boot. STAGE holds chart/, images/*.oci.tar,
# images.env (NODE, NODE_FAULTS, CONTROLLER, RELAY: each image's name),
# and bin/ with manifests, nftrules (hack/kind/nftrules), observer,
# dra-voip-observer.service and prepare (with -unprepare). OUT/lab has the lab host's state before and
# after, and OUT.host what of it names other people's tables. From the lab lock on, ~/dra-voip-remote/QUIET
# exists, and the remote gate's jobs have ended before the first records;
# with LAB_PURPOSE=check, for a purpose check, neither: only formal runs,
# the default, keep other work off the host. Once it holds the lock the
# lab is marked to revert; at its end QUIET goes if this run set it.
# A boot variant counts a media packet of relay-1's block, deletes relay-1,
# resets worker-a while the block cools and, in the new boot, loads table
# inet dravoip again: at once, or in boot-table-late 45 s after
# dra-voip-node registered; boot-inbound then sends the block a packet.
# Exit status: 0 when OUT is complete, 75 when the lab is locked or remote
# jobs did not drain, 1 otherwise.

# Commands for worker-a and for wait_for expand there, not here.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

usage() {
  echo "usage: d11.sh starting|prepared|register-early|boot-quiet|boot-inbound|boot-table-late STAGE OUT" >&2
  exit 2
}
(($# == 3)) || usage
variant=$1 stage=$(realpath -e "$2") out=$3
case $variant in starting | prepared | register-early | boot-quiet | boot-inbound | boot-table-late) ;; *) usage ;; esac
quiet=1
case ${LAB_PURPOSE:-formal} in formal) ;; check) quiet= ;; *) usage ;; esac
mkdir -p "$out/before" "$out/after"
out=$(realpath -e "$out")
exec 2> >(tee -a "$out/stderr.txt" >&2)
state=${LAB_STATE:-$HOME/dra-voip-lab}
# The home as the remote jobs' working directories name it.
home=$(cd ~ && pwd -P)
build=$state/builds/$(cat "$state/current")
kc=$build/kubeconfig
# worker-a and worker-b on lab-mgmt (lab.G0b()); worker-a's boot ID after
# the reset.
a=10.78.0.11 b=10.78.0.12 boot=
ssh_opts=(-F none -o BatchMode=yes -o IdentitiesOnly=yes -i "$build/ssh/id_ed25519" -o "UserKnownHostsFile=$build/ssh/known_hosts"
  -o StrictHostKeyChecking=yes -o ConnectTimeout=10 -o ServerAliveInterval=5 -o ServerAliveCountMax=3)

log() { echo "$(date -u +%FT%T.%3NZ) $*" | tee -a "$out/steps.txt" >&2; }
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

# images imports the archives into worker $1's containerd and names each
# by its digest too, as the chart takes images.
images() {
  local f
  for f in "$stage"/images/*.oci.tar; do put "$1" "$f" /tmp/; done
  on "$1" 'set -e; for f in /tmp/*.oci.tar; do sudo ctr -n k8s.io images import --platform linux/amd64 "$f" >/dev/null; rm "$f"; done
    sudo ctr -n k8s.io images ls | awk '\''$1 ~ /^localhost\/dra-voip\// && $1 !~ /@/ {print $1, $3}'\'' |
    while read -r n d; do sudo ctr -n k8s.io images tag --force "$n" "${n%:*}@$d" >/dev/null; echo "$n $d"; done'
}

# digest prints the digest name of image $1 in worker-a's list $2.
digest() { awk -v n="$1" '$1 == n {split(n, p, ":"); print p[1] "@" $2}' "$2"; }

install() {
  log "install"
  # shellcheck source=/dev/null
  . "$stage/images.env"
  cp "$stage/images.env" "$out/"
  images "$a" >"$out/images-worker-a.txt"
  images "$b" >"$out/images-worker-b.txt"
  # shellcheck disable=SC2153 # images.env sets NODE
  local node=$NODE
  [[ $variant == register-early ]] && node=$NODE_FAULTS
  # dra-voip-node's state directory, which the chart's hostPath needs.
  on "$b" 'sudo install -d -o root -g root -m 0700 /var/lib/dra-voip'
  on "$a" 'set -e; sudo install -d -o root -g root -m 0700 /var/lib/dra-voip
    grep -q "^  verbosity: 4$" /var/lib/kubelet/config.yaml || sudo sed -i "s/^logging:$/logging:\n  verbosity: 4/" /var/lib/kubelet/config.yaml
    sudo systemctl restart kubelet'
  put "$a" "$stage/bin/observer" /tmp/observer
  put "$a" "$stage/bin/dra-voip-observer.service" /tmp/dra-voip-observer.service
  on "$a" 'set -e; sudo install -m 0755 /tmp/observer /usr/local/bin/dra-voip-observer
    sudo install -m 0644 /tmp/dra-voip-observer.service /etc/systemd/system/
    sudo systemctl daemon-reload; sudo systemctl enable --now dra-voip-observer'
  wait_for 120 'k wait --for=condition=Ready node/worker-a --timeout=5s'
  k create namespace voip-ns1
  helm install dra-voip "$stage/chart" --kubeconfig "$kc" --namespace dra-voip-system --create-namespace --wait --timeout 5m \
    --set witness.source=none --set 'managedNamespaces={voip-ns1}' \
    --set "images.node=$(digest "$node" "$out/images-worker-a.txt")" \
    --set "images.controller=$(digest "$CONTROLLER" "$out/images-worker-a.txt")" \
    --set "relay.image=$(digest "$RELAY" "$out/images-worker-a.txt")" \
    --set "relay.rtpengineImage=$(digest localhost/dra-voip/rtpengine:mr26.0.1.30 "$out/images-worker-a.txt")" \
    --set relay.startDeadlineSeconds=0 >"$out/helm.txt"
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

# state_db copies worker-a's state.db to $1.db and $1-again.db, one right
# after the other, until the two agree, at most five times: a write of
# dra-voip-node during a copy makes them differ.
state_db() {
  on "$a" 'sudo cat /var/lib/dra-voip/state.db' >"$1-again.db"
  for _ in 1 2 3 4; do
    mv "$1-again.db" "$1.db"
    on "$a" 'sudo cat /var/lib/dra-voip/state.db' >"$1-again.db"
    cmp -s "$1.db" "$1-again.db" && return
  done
  log "${1#"$out/"}.db: no two of five copies in a row agree"
}

# capture records worker-a and the cluster into $out/$1.
capture() {
  local d=$out/$1
  on "$a" "sudo sha256sum /var/run/cdi/dra.voip-claim-$uid.json /var/lib/dra-voip/claims/$uid/endpoint.json" >"$d/files.txt" || true
  on "$a" 'sudo cat /var/lib/kubelet/dra_manager_state' >"$d/checkpoint.json" || true
  # A spec that an Unprepare removes meanwhile is skipped; a failed ssh
  # or sudo stops the run.
  on "$a" 'sudo sh -s' >"$d/cdi-specs.json" <<'EOF'
for f in /var/run/cdi/dra.voip-claim-*.json; do cat "$f" 2>/dev/null; done
true
EOF
  on "$a" 'cat /proc/sys/kernel/random/boot_id' >"$d/boot-id.txt"
  k get node worker-a -o 'jsonpath={.status.nodeInfo.bootID}' >"$d/node-boot-id.txt"
  k get resourceclaims -A -o json >"$d/claims.json"
  k get pods,resourceslices,endpointownerships,blockquarantines -A -o json >"$d/snapshot.json"
  on "$a" 'sudo stat -c "%i %W %n" /var/lib/kubelet/plugins_registry/*; sudo ls -la /var/run/cdi /var/lib/dra-voip/claims' >"$d/stat.txt" 2>&1 || true
  state_db "$d/state"
  # Empty, not 0, when crictl fails.
  on "$a" 'p=$(sudo crictl pods --name "^relay-1$" -q) && c=$(for i in $p; do sudo crictl ps -a --pod "$i" -q || exit 1; done) &&
    echo "$c" | grep -c .' >"$d/relay-1-containers.txt" || true
}

# probe prints "spec" and "config" if claim $1's CDI spec and config
# directory are on worker-a, then "checked".
probe() {
  on "$a" "sudo test -e /var/run/cdi/dra.voip-claim-$1.json && echo spec; sudo test -d /var/lib/dra-voip/claims/$1 && echo config; echo checked" || true
}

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

# record_cluster writes OUT/cluster.json from the running cluster, as
# cluster.sh record does on kind where it applies: the server version, the
# NodePort range and, for each node, whether it is a control plane, its
# nodeInfo, Ready condition and what node_settings prints. In place of a
# node image, it names the lab build the VMs come from.
record_cluster() {
  local pods range n ip
  pods=$(k get pods -n kube-system -l component=kube-apiserver -o json)
  # Without a Pod read, the default range below would be a guess.
  jq -e '.items | length > 0' >/dev/null <<<"$pods" || { log "no kube-apiserver Pod read"; return 1; }
  range=$(jq -r 'first(.items[].spec.containers[].command[]
    | select(startswith("--service-node-port-range=")) | ltrimstr("--service-node-port-range=")) // ""' <<<"$pods")
  k get nodes -o 'jsonpath={range .items[*]}{.metadata.name} {.status.addresses[?(@.type=="InternalIP")].address}{"\n"}{end}' |
    while read -r n ip; do
      node_settings "$ip" | jq -nR --arg name "$n" --argjson node "$(k get node "$n" -o json)" \
        '[inputs | capture("^(?<k>[^=]+)=(?<v>.*)") | {(.k): .v}] | add + {name: $name, nodeInfo: $node.status.nodeInfo,
          controlPlane: ($node.metadata.labels | has("node-role.kubernetes.io/control-plane")),
          ready: (first($node.status.conditions[]? | select(.type == "Ready") | {status, lastTransitionTime}) // null)}'
    done | jq -s --argjson server "$(k version -o json)" --arg range "${range:-30000-32767}" \
    --arg source "$([[ -n $range ]] && echo flag || echo default)" \
    --arg buildID "${build##*/}" --arg buildSHA256 "$(sha256sum <"$build/build.json" | cut -d' ' -f1)" \
    '{server: $server.serverVersion, serviceNodePortRange: $range, serviceNodePortRangeSource: $source, nodes: sort_by(.name),
      nodeImage: {notApplicable: "kubeadm on the lab VMs", labBuild: $buildID, labBuildSHA256: $buildSHA256}}' >"$out/cluster.json"
}

# lab_state records the lab host into $out/lab/$1 for run.json's lab block:
# the lab's nft table, the qdiscs of the lab's bridges and their ports,
# what the bridge netfilter check reads, and the SHA-256 of the host's
# nftables ruleset, ip rules and routing table 52, as name, size and
# bytes of each in name order. Those three name other people's tables, so
# they stay next to OUT, not in it.
# shellcheck disable=SC2024 # the user writes the files, not root
lab_state() {
  local d=$out/lab/$1 h=$out.host/$1 l f
  mkdir -p "$d"
  (umask 077 && mkdir -p "$h")
  date -u +%FT%T.%NZ >"$d/at.txt"
  jq -r .commit "$build/build.json" >"$d/lab-commit.txt"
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
      /usr/sbin/tc qdisc show dev "$f"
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

# drained waits up to 40 min for the remote gate's jobs to end; QUIET,
# set with the lab lock and again each time round, keeps new ones from
# starting. A job's shell that only waits, as one does for QUIET to go,
# does not count.
drained() {
  local n=0
  jobs() {
    for p in $(pgrep -u "$USER"); do
      case $(readlink "/proc/$p/cwd" 2>/dev/null) in
      *" (deleted)") ;;
      "$home"/dra-voip-remote/jobs/*) case $(cat "/proc/$p/comm" 2>/dev/null) in bash | sh | sleep | flock) ;; *) echo "$p" ;; esac ;;
      esac
    done | wc -l
  }
  while [[ $(jobs) != 0 ]]; do
    ((n++ < 240)) || { log "remote jobs did not drain in 40 min"; exit 75; }
    touch ~/dra-voip-remote/QUIET
    sleep 10
  done
  log "remote jobs drained"
}

# packets prints the packets of the media counter of relay-1's block $dev
# on worker-a, then the time there in ns since the epoch.
packets() { on "$a" "sudo nft list counter inet dravoip media-$dev | sed -n 's/.*packets \\([0-9]*\\).*/\\1/p'; date +%s%N"; }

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

# reset resets worker-a and waits for its new boot and for dra-voip-node
# to register there.
reset() {
  local old
  # shellcheck disable=SC2034 # wait_for reads it
  old=$(cat "$out/before/boot-id.txt")
  log "virsh reset"
  virsh -c qemu:///system reset dravoip-lab-worker-a >>"$out/steps.txt"
  wait_for 300 'boot=$(on "$a" "cat /proc/sys/kernel/random/boot_id") && [[ -n $boot && $boot != "$old" ]]'
  log "new boot $boot"
  wait_for 300 'events register'
  log "dra-voip-node registered"
}

# node_log prints the log of dra-voip-node on node $1, with the other
# arguments for kubectl logs.
node_log() {
  k logs -n dra-voip-system "$(k get pod -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$1" -o name)" "${@:2}"
}

# events greps dra-voip-node's events of kind $1 in the boot $boot for $2:
# kubectl logs may still show the container of the boot before.
events() { node_log worker-a | grep -F "\"bootID\":\"$boot\"" | grep -F "\"kind\":\"$1\"" | grep -q -F "${2:-}"; }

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
trap '[[ -z ${own_quiet:-} ]] || rm -f ~/dra-voip-remote/QUIET' EXIT
if [[ -n $quiet ]]; then
  [[ -e ~/dra-voip-remote/QUIET ]] || own_quiet=1
  touch ~/dra-voip-remote/QUIET
  log "QUIET set"
fi
lab_state before
install
if [[ $variant == starting || $variant == prepared ]]; then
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
relay relay-1 >"$out/relay-1.txt"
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
node_log worker-a >"$out/before/dra-voip-node.log"
if [[ $variant == register-early ]]; then
  # Its hits are counted across restarts: the point fires in the new boot,
  # once the file is on the disk the reset keeps.
  on "$a" 'echo "[{\"point\":\"start/register-early\",\"action\":\"reorder\",\"count\":1}]" | sudo tee /var/lib/dra-voip/faults.json && sudo sync -f /var/lib/dra-voip' >>"$out/steps.txt"
fi
if [[ $variant == boot-* ]]; then
  log "relay-1 deleted"
  k delete pod -n voip-ns1 relay-1 --wait=false
  boot=$(cat "$out/before/boot-id.txt")
  wait_for 120 'moved Cleaning Cooling'
  wait_for 60 'events unprepare-result "\"claim\":\"$uid\"}"'
  log "$dev Cooling, relay-1's claim unprepared"
  mkdir "$out/cooling"
  state_db "$out/cooling/state"
  node_log worker-a >"$out/cooling/dra-voip-node.log"
fi
reset
if [[ $variant == boot-* ]]; then
  # dra-voip-node's first round, before it registered, set the new base.
  state_db "$out/after/state-boot"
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
    packets >"$out/after/packets-before.txt"
    log "a packet to $dev"
    send
    wait_for 30 'packets >"$out/after/packets-after.txt" && (($(head -1 "$out/after/packets-after.txt") > 0))'
  fi
  wait_for 120 'moved Cooling'
  log "$dev left Cooling"
  k get blockquarantines -A -o json >"$out/after/quarantines.json"
fi
if [[ $variant == starting || $variant == prepared ]]; then
  # At once: relay-r's Pod fails across the boot, and its claim goes with it.
  log "relay-r's Prepare again"
  k get resourceclaim -n voip-ns1 "$rclaim" -o json >"$out/after/relay-r-claim.json" || true
  put "$a" "$stage/bin/prepare" /tmp/prepare
  on "$a" "sudo /tmp/prepare -namespace voip-ns1 -name $rclaim -uid $ruid" >"$out/after/prepare-relay-r.json" ||
    log "prepare of relay-r's claim: exit $?"
  probe "$ruid" >"$out/after/relay-r-files.txt"
  state_db "$out/after/state-relay-r"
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
if [[ $variant == starting ]]; then
  log "C6: a Pod made as voip-controller, its claim given relay-1's device"
  # The test identity that writes a claim's allocation (D02's).
  k apply -f - >>"$out/steps.txt" <<'EOF'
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
  k get pod -n voip-ns1 relay-1 -o json | jq '{apiVersion, kind, metadata: {name: "relay-new", namespace: "voip-ns1"}, spec: (.spec | .nodeName = "worker-a")}' >"$out/relay-new.json"
  k --as system:serviceaccount:dra-voip-system:voip-controller create -f "$out/relay-new.json"
  wait_for 60 'k get pod -n voip-ns1 relay-new -o "jsonpath={.status.resourceClaimStatuses[0].resourceClaimName}" | grep -q .'
  nclaim=$(k get pod -n voip-ns1 relay-new -o jsonpath='{.status.resourceClaimStatuses[0].resourceClaimName}')
  k get resourceclaim -n voip-ns1 "$claim" -o json |
    jq --arg uid "$(k get pod -n voip-ns1 relay-new -o jsonpath='{.metadata.uid}')" \
      '{status: {allocation: .status.allocation, reservedFor: [{resource: "pods", name: "relay-new", uid: $uid}]}}' >"$out/c6-patch.json"
  # RBAC applies the binding a moment after its create.
  wait_for 30 'k auth can-i patch resourceclaims.resource.k8s.io --subresource status -n voip-ns1 --as system:serviceaccount:default:e2e-allocation-writer'
  k --as system:serviceaccount:default:e2e-allocation-writer patch -n voip-ns1 resourceclaim "$nclaim" --subresource status --type merge --patch-file "$out/c6-patch.json"
  k get resourceclaim -n voip-ns1 "$nclaim" -o json >"$out/after/c6-claim.json"
  nuid=$(jq -r .metadata.uid "$out/after/c6-claim.json")
  wait_for 120 'events prepare-result "$nuid"' || true
  probe "$nuid" >"$out/after/c6-files.txt"
  state_db "$out/after/state-c6"
fi
# The container before the current one may have started in the new boot
# too.
node_log worker-a --previous >"$out/after/dra-voip-node-previous.log" || log "kubectl logs --previous: exit $?"
node_log worker-a >"$out/after/dra-voip-node.log"
node_log worker-b >"$out/after/dra-voip-node-worker-b.log"
on "$a" 'sudo cat /var/lib/dra-voip-observer/record; systemctl show -p ActiveState -p MainPID -p NRestarts dra-voip-observer' >"$out/after/observer.txt"
if [[ $variant == register-early ]]; then
  on "$a" 'sudo cat /var/lib/dra-voip/fault-hits.log' >"$out/after/fault-hits.log" || true
fi
k get events -A -o json >"$out/after/events.json"
on "$a" 'sudo journalctl -b -u kubelet -u containerd -u dra-voip-observer --no-pager -o short-iso-precise' >"$out/after/journal.txt" || true
lab_state after
log "done"
