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

# F02's cut on kind, sourced by test/e2e/g3/f02.sh: in worker-a's
# container, table inet f02cut drops its traffic with port 6443 of the
# control plane node, on IPv6 as well as IPv4, since kubelet may use
# either on kind's network. The driver gives runtime, name, worker, out,
# kubectl and fail. Only a host named in F02_CUT_HOSTS takes the table, and only
# when nf_tables, which kind's own table needs too, is loaded already, so
# that the cut makes the kernel load no module. F02_MODULES is the host's
# module list; the driver compares the list before and after the run.
# It also keeps the log of dra-voip-node on worker-a.

# shellcheck disable=SC2154 # the driver sets them
cut_on=
node_log=

# f02_cut_host refuses a host that F02_CUT_HOSTS does not name.
f02_cut_host() {
  local h
  h=$(hostname)
  [[ " ${F02_CUT_HOSTS:-} " == *" $h "* ]] || fail "host $h is not in F02_CUT_HOSTS"
}

# f02_cut_modules refuses, before the table, a host without nf_tables.
f02_cut_modules() {
  if ! awk '{print $1}' "${F02_MODULES:-/proc/modules}" | grep -qx nf_tables; then
    echo nf_tables >"$out/modules.txt"
    fail "module not loaded: nf_tables"
  fi
}

# f02_cut_on loads the table in one batch, its chains before the filter
# chains of iptables, and records when it held. The forward chain cuts
# the worker's Pods that are not on the host network.
f02_cut_on() {
  local f v4 v6 rules
  f="{{(index .NetworkSettings.Networks \"$name\")"
  v4=$("$runtime" inspect --format "$f.IPAddress}}" "$name-control-plane")
  v6=$("$runtime" inspect --format "$f.GlobalIPv6Address}}" "$name-control-plane")
  rules="add table inet f02cut
add chain inet f02cut out { type filter hook output priority filter - 1; policy accept; }
add chain inet f02cut in { type filter hook input priority filter - 1; policy accept; }
add chain inet f02cut pods { type filter hook forward priority filter - 1; policy accept; }"
  local ip c
  for ip in "ip $v4" "ip6 $v6"; do
    [[ -n ${ip#* } ]] || continue
    for c in out pods; do
      rules+="
add rule inet f02cut $c ${ip% *} daddr ${ip#* } tcp dport 6443 counter drop comment \"cut-output\""
    done
    for c in in pods; do
      rules+="
add rule inet f02cut $c ${ip% *} saddr ${ip#* } tcp sport 6443 counter drop comment \"cut-input\""
    done
  done
  "$runtime" exec -i "$worker" nft -f - <<<"$rules"
  cut_on=$(date -u +%FT%T.%NZ)
}

# f02_cut_off reads each rule's count and deletes the table, then writes
# the cut as the faults run records it, to injections/faults.json: one
# drop each way, as on the lab, counting both families.
f02_cut_off() {
  local counts off
  counts=$("$runtime" exec "$worker" nft list table inet f02cut |
    sed -n 's/.* counter packets \([0-9]*\) .* comment "\([a-z0-9-]*\)".*/\2 \1/p')
  # Before the delete: kubelet can be back before the exec returns.
  off=$(date -u +%FT%T.%NZ)
  "$runtime" exec "$worker" nft delete table inet f02cut || fail "table inet f02cut is still in $worker"
  mkdir -p "$out/injections"
  jq -R -s --arg on "$cut_on" --arg off "$off" 'split("\n") | map(select(. != "") | split(" ")) | group_by(.[0]) |
    [.[] | {id: .[0][0], kind: "port-block", observed: true, eMax: $on, nftCounter: {after: (map(.[1] | tonumber) | add)}},
      {id: (.[0][0] + "-off"), kind: "unblock", observed: true, eMin: $off}]' <<<"$counts" >"$out/injections/faults.json"
  cut_on=
}

# f02_node_log starts a copy of the log of dra-voip-node on worker-a and a
# watch of the Pods there in its namespace: the out-of-service taint
# evicts it, and its log goes with its Pod.
f02_node_log() {
  local pod
  pod=$("${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$worker" -o name)
  [[ -n $pod ]] || fail "no dra-voip-node Pod on $worker"
  f02_timed "$out/node-pods-watch.json" pods -n dra-voip-system --field-selector "spec.nodeName=$worker"
  "${kubectl[@]}" logs -f -n dra-voip-system --all-containers "$pod" >"$out/node-stream.log" 2>"$out/node-stream.err" &
  node_log=$!
}

# f02_node_log_stop stops the copy of the log; a second call does nothing.
f02_node_log_stop() {
  kill "$node_log" 2>/dev/null || true
  wait "$node_log" 2>/dev/null || true
  node_log=
}

# f02_node_after writes the log of dra-voip-node on worker-a to
# node-after.log, from the copy when no such Pod is left.
f02_node_after() {
  local pod
  f02_node_log_stop
  pod=$("${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$worker" -o name)
  if [[ -z $pod ]]; then
    cp "$out/node-stream.log" "$out/node-after.log"
    return
  fi
  "${kubectl[@]}" logs -n dra-voip-system --all-containers "$pod" >"$out/node-after.log"
}
