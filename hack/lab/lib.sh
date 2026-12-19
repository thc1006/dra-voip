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
# build, its kubeconfig kc, the workers' addresses a and b and the ssh
# options, from LAB_STATE or ~/dra-voip-lab.

# Commands for the VMs and for wait_for expand there, not here.
# shellcheck disable=SC2016,SC2034,SC2154
state=${LAB_STATE:-$HOME/dra-voip-lab}
build=$state/builds/$(cat "$state/current")
kc=$build/kubeconfig
# worker-a and worker-b on lab-mgmt (lab.G0b()).
a=10.78.0.11 b=10.78.0.12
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
