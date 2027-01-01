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

# Usage: hack/demo/sharedip.sh OUT_DIR
#
# Two relays on one IPv4 address, each on a block of its own, carry two
# calls at the same time. The cluster is the one hack/demo/demo.sh makes,
# with two blocks on each worker, its records and DEMO_KEEP; it runs on
# podman only. DRAVOIP_DEMO_CLUSTER names it, dravoip-g1-sharedip by
# default. relay-a in voip-ns1 and relay-b in voip-ns2 may run only on the
# first worker, and DRA gives each a block there. g0run calls ua-b from
# ua-a through relay-a and, at the same time, ua-d from ua-c through
# relay-b; its checks pass only if each side hears its peer and neither
# tone of the other call. tcpdump in the worker's network namespace
# records the calls: no packet of a call may go to or from the other
# relay's block, and no NG request with its Call-ID may go to the other
# relay. Before and during the calls, each relay's processes may hold
# sockets only on their own block's media ports, gate port and backend
# port, and Kamailio's SDP to each UA must name a media port of its
# relay's block. OUT_DIR/summary/sharedip.json has the claims, devices,
# epochs, blocks and SDP addresses of both calls.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-sharedip}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"

if [[ $runtime != podman ]]; then
  echo "sharedip.sh: the worker's capture runs through podman unshare; CONTAINER_RUNTIME must be podman" >&2
  exit 2
fi

# block NS POD prints relay POD's container, claim, device, RelayEpoch and
# block as JSON.
block() {
  local c dev
  c=$(claim "$1" "$2")
  dev=$(jq -er '.status.allocation.devices.results[0].device' <<<"$c")
  jq -cn --arg ns "$1" --arg pod "$2" --argjson c "$c" --argjson epochs "$("${kubectl[@]}" get relayepochs -o json)" \
    --arg container "$("${kubectl[@]}" get -n "$1" pod "$2" -o jsonpath='{.status.containerStatuses[?(@.name=="relay")].containerID}')" \
    --argjson d "$(slice "$worker" | jq -s --arg d "$dev" 'first(.[].spec.devices[] | select(.name == $d))')" '
    $d.attributes as $a | {namespace: $ns, pod: $pod, container: $container, claim: $c.metadata.name, claimUID: $c.metadata.uid, device: $d.name,
      epochs: [$epochs.items[] | select(.spec.claimUID == $c.metadata.uid) | {name: .metadata.name, epoch: .spec.epoch}],
      ip: $a.localIP.string, gate: $a.gateIngressPort.int, backend: $a.relayBackendPort.int,
      mediaFirst: $a.mediaFirst.int, mediaLast: $a.mediaLast.int}'
}

# scans COUNT prints COUNT scans of the relays' inet sockets, a second
# apart, or fewer if /tmp/sharedip-stop appears in the worker. Each scan
# is a line "scan SECONDS", then one line for each socket of a relay's
# processes: the relay, protocol, state, local and peer address and the
# process's name, as ss in the worker shows them. PROC_ROOT keeps ss off
# sock_diag, which would load kernel modules.
scans() {
  local args=() r
  for r in "${relays[@]}"; do
    args+=("$(jq -r .pod <<<"$r")" "$(jq -r '.container | sub("containerd://"; "")' <<<"$r")")
  done
  # shellcheck disable=SC2016 # expanded in the worker
  "$runtime" exec "$worker" timeout 900 sh -c '
    n=$1 pairs=
    shift
    while [ $# -gt 0 ]; do
      pairs="$pairs $1=$(readlink "/proc/$(crictl inspect -o go-template --template "{{.info.pid}}" "$2")/ns/pid")"
      shift 2
    done
    i=0
    while [ $i -lt "$n" ] && [ ! -e /tmp/sharedip-stop ]; do
      echo "scan $(date +%s)"
      PROC_ROOT=/proc ss -H -n -a -t -u -p | while read -r proto state _ _ local peer users; do
        seen=
        for p in $(echo "$users" | grep -o "pid=[0-9]*" | cut -d= -f2 | sort -u); do
          ns=$(readlink "/proc/$p/ns/pid") || continue
          for pair in $pairs; do
            name=${pair%%=*}
            [ "${pair#*=}" = "$ns" ] || continue
            case " $seen " in *" $name "*) continue ;; esac
            seen="$seen $name"
            echo "$name $proto $state $local $peer $(cat "/proc/$p/comm")"
          done
        done
      done
      i=$((i + 1))
      sleep 1
    done' _ "$1" "${args[@]}"
}

# scanned FILE MIN: in every scan of FILE each relay holds only sockets on
# its media ports, its gate and its backend port, with one gate socket and
# one backend listener, and in at least one scan each relay holds MIN
# media sockets. It prints the number of such scans.
scanned() {
  jq -r '.[] | "\(.pod) \(.ip) \(.gate) \(.backend) \(.mediaFirst) \(.mediaLast)"' "$out/blocks.json" |
    awk -v min="$2" '
      FNR == NR { ip[$1] = $2; gate[$1] = $3; backend[$1] = $4; first[$1] = $5; last[$1] = $6; next }
      function port(a) { sub(/.*:/, "", a); return a + 0 }
      function addr(a) { sub(/:[^:]*$/, "", a); return a }
      function end_scan(p, all) {
        if (!scans) return
        all = 1
        for (p in ip) {
          if (g[p] != 1 || l[p] != 1) {
            print "scan " t ": " p " has " g[p] + 0 " gate sockets and " l[p] + 0 " backend listeners" > "/dev/stderr"
            bad = 1
          }
          if (m[p] < min) all = 0
        }
        full += all
        split("", g); split("", l); split("", m)
      }
      $1 == "scan" { end_scan(); scans++; t = $2; next }
      { p = $1 }
      $2 == "udp" && addr($4) == ip[p] && port($4) >= first[p] && port($4) <= last[p] { m[p]++; next }
      $2 == "udp" && $4 == ip[p] ":" gate[p] { g[p]++; next }
      $2 == "tcp" && $3 == "LISTEN" && $4 == "127.0.0.1:" backend[p] { l[p]++; next }
      $2 == "tcp" && ($4 == "127.0.0.1:" backend[p] || $5 == "127.0.0.1:" backend[p]) { next }
      { print "scan " t ": off the block of " p ": " $0 > "/dev/stderr"; bad = 1 }
      END { end_scan(); print full + 0; exit bad || !full }' - "$1"
}

# epochs sets relays to relay-a's and relay-b's blocks, and fails until
# both claims have a RelayEpoch.
epochs() {
  relays=("$(block "$ns" relay-a)" "$(block "$ns2" relay-b)") &&
    jq -se 'length == 2 and all(.epochs | length > 0)' <<<"${relays[*]}"
}

# stop_capture stops the worker's tcpdump, if it runs, and moves its
# capture to OUT_DIR. The signal is our own: tcpdump runs as a subuid of
# the user namespace this user owns, and a kill through podman unshare
# carries AppArmor's podman label, which Ubuntu's tcpdump profile refuses.
# A tcpdump still there after stop_tries checks 0.2 s apart, 10 s, fails
# the stop instead of hanging it.
stop_tries=50
stop_capture() {
  local i stuck=0
  if [[ -s $out/worker-tcpdump.pid ]]; then
    kill -INT "$(<"$out/worker-tcpdump.pid")" 2>/dev/null || true
    for ((i = 0; i < stop_tries; i++)); do
      kill -0 "$capture" 2>/dev/null || break
      sleep 0.2
    done
    if kill -0 "$capture" 2>/dev/null; then
      echo "sharedip: the worker's tcpdump did not stop within $((stop_tries / 5)) s of SIGINT" >&2
      stuck=1
    else
      wait "$capture" 2>/dev/null || true
    fi
    rm "$out/worker-tcpdump.pid"
  fi
  if [[ -n ${cap:-} ]]; then
    mv "$cap/worker.pcap" "$out/worker.pcap"
    rmdir "$cap"
    cap=
  fi
  return "$stuck"
}

# end_run is the EXIT trap from the capture on. finish, demo.sh's end of
# the run, reads the run's status from $?; under errexit, a failing
# stop_capture would end the trap before it.
end_run() {
  local rc=$?
  set +o errexit
  stop_capture
  (exit "$rc")
  finish
}

# packets FILTER counts the packets of the worker's capture that match
# FILTER. tcpdump reads standard input, which AppArmor allows anywhere.
packets() {
  tcpdump -nn -r - "$1" <"$out/worker.pcap" 2>/dev/null | wc -l
}

# block_packets A B POD_JSON PORTS... counts the packets between the UAs at
# A and B and PORTS, each "port N" or "portrange N-M", of the relay POD_JSON
# names. A UA's own port may have a number in the relay's block.
block_packets() {
  local ip ports filter=
  ip=$(jq -r .ip <<<"$3")
  for ports in "${@:4}"; do
    filter+="${filter:+ or }(src host $ip and src $ports) or (dst host $ip and dst $ports)"
  done
  packets "(host $1 or host $2) and ($filter)"
}

# ng FROM POD_JSON CALL_ID counts the NG requests from FROM to the gate of
# the relay POD_JSON names, in the worker's capture, that carry CALL_ID.
# A failed read fails, not counts 0.
ng() {
  tcpdump -nn -A -r - "udp and src host $1 and dst port $(jq -r .gate <<<"$2")" <"$out/worker.pcap" 2>/dev/null |
    { grep -cF -e "$3" || (($? == 1)); }
}

# sdp FROM TO prints the audio addresses of the SDPs that FROM sent to TO
# in the calls' bridge capture, as IP:PORT. A packet starts with its time;
# the last c= line of a message, which may follow m=, has the address.
sdp() {
  tcpdump -nn -A -r - "udp port 5060 and src host $1 and dst host $2" <"$out/calls/capture/bridge.pcap" 2>/dev/null |
    awk 'function flush() { if (port != "") print ip ":" port; ip = port = "" }
      /^[0-9][0-9]:[0-9][0-9]:[0-9][0-9]\./ { flush() }
      /^c=IN IP4 / { ip = $3 }
      /^m=audio / { port = $2 }
      END { flush() }' | sort -u
}

# A test that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

up 2

step "the blocks"
blocks

step "relay-a and relay-b"
add_relay "$ns" relay-a "$worker"
add_relay "$ns2" relay-b "$worker"
for r in "$ns relay-a" "$ns2 relay-b"; do
  read -r n p <<<"$r"
  "${kubectl[@]}" wait -n "$n" --for=condition=Ready "pod/$p" --timeout=300s || fail "$p is not Ready"
  node=$("${kubectl[@]}" get -n "$n" pod "$p" -o jsonpath='{.spec.nodeName}')
  [[ $node == "$worker" ]] || fail "$p runs on $node, not on $worker"
done
wait_for 60 "RelayEpoch of each relay" epochs
jq -s . <<<"${relays[*]}" >"$out/blocks.json"
jq -e --arg ip "${ips[0]}" 'length == 2 and all(.ip == $ip and (.epochs | length) == 1) and .[0].device != .[1].device and
  (.[0].mediaLast < .[1].mediaFirst or .[1].mediaLast < .[0].mediaFirst) and .[0].gate != .[1].gate and .[0].backend != .[1].backend' \
  "$out/blocks.json" >/dev/null || fail "relay-a and relay-b do not hold two blocks of ${ips[0]} with an epoch each; see $out/blocks.json"
snapshot 2-relays "relay-a and relay-b Ready on the first worker's two blocks"

step "the sockets before the calls"
scans 1 >"$out/sockets-before.txt"
scanned "$out/sockets-before.txt" 0 >/dev/null 2>"$out/sockets-before.err" ||
  fail "the relays' sockets before the calls are not those of their blocks; see $out/sockets-before.txt and $out/sockets-before.err"

step "the calls"
# ua-a's call goes through relay-a, ua-c's through relay-b.
relay_flags "$ns2" relay-b
second=("${flags[@]}")
pid=$("$runtime" inspect --format '{{.State.Pid}}' "$worker")
# The snapshot length sizes the ring's frames, 64 KiB each on an interface
# with offloads; and a write to tmpfs does not wait for the disk.
cap=$(mktemp -d /dev/shm/sharedip.XXXXXX)
# shellcheck disable=SC2016 # expanded by sh
podman unshare sh -c 'echo $$ >"$1"; exec nsenter -t "$2" -n tcpdump -i eth0 --immediate-mode -B 16384 -s 2048 -w - udp' _ \
  "$out/worker-tcpdump.pid" "$pid" >"$cap/worker.pcap" 2>"$out/worker-tcpdump.stderr" &
capture=$!
trap end_run EXIT
wait_for 10 "the worker's capture" grep -q "listening on eth0" "$out/worker-tcpdump.stderr"
# One exec scans through the calls: a kubectl or podman exec call for each
# scan could wait out the calls while g0run starts its containers.
"$runtime" exec "$worker" rm -f /tmp/sharedip-stop
scans 900 >"$out/sockets-during.txt" &
watcher=$!
rc=0
call "$ns" relay-a "$out/calls" -duration 30s "${second[@]}" || rc=$?
"$runtime" exec "$worker" touch /tmp/sharedip-stop
stop_capture
wait "$watcher" || true
watcher=
((rc == 0)) || fail "g0run exited with $rc; see its smoke checks in $out/calls/smoke.txt"
n=$(scanned "$out/sockets-during.txt" 4 2>"$out/sockets-during.err") ||
  fail "the relays' sockets during the calls are not those of their blocks, or no scan saw both calls; see $out/sockets-during.txt and $out/sockets-during.err"
echo "sockets-during.txt: $n scans with both relays' media sockets of a call, every socket on its relay's block" >>"$out/summary/summary.txt"
# A capture that dropped packets cannot show that none went astray.
grep -qx "0 packets dropped by kernel" "$out/worker-tcpdump.stderr" ||
  fail "the worker's capture dropped packets or did not end; see $out/worker-tcpdump.stderr"

step "the packets on the worker"
mapfile -t ua < <(jq -r '.uas[] | "\(.name) \(.argv[] | select(startswith("--ip-addr=")) | ltrimstr("--ip-addr="))"' "$out/calls/run.json" | sort)
declare -A at
for u in "${ua[@]}"; do at[${u% *}]=${u#* }; done
kam=$(jq -r '[.uas[].argv[] | select(startswith("--outbound=sip:"))][0] | ltrimstr("--outbound=sip:") | sub(";.*"; "")' "$out/calls/run.json")
calls=("ua-a ua-b" "ua-c ua-d")
: >"$out/packets.txt"
for i in 0 1; do
  read -r x y <<<"${calls[i]}"
  own=${relays[i]} other=${relays[1 - i]}
  mine=$(block_packets "${at[$x]}" "${at[$y]}" "$own" "portrange $(jq -r '"\(.mediaFirst)-\(.mediaLast)"' <<<"$own")")
  theirs=$(block_packets "${at[$x]}" "${at[$y]}" "$other" "portrange $(jq -r '"\(.mediaFirst)-\(.mediaLast)"' <<<"$other")" \
    "port $(jq -r .gate <<<"$other")")
  echo "$x and $y: $mine packets to or from $(jq -r .pod <<<"$own")'s block, $theirs to or from $(jq -r .pod <<<"$other")'s" >>"$out/packets.txt"
  ((mine > 0 && theirs == 0)) || fail "the packets of $x's call did not stay on $(jq -r .pod <<<"$own")'s block; see $out/packets.txt"
  id=$(jq -r --arg x "$x" 'first(.directions[] | select(.from == $x)) | .callID' "$out/calls/run.json")
  mine=$(ng "$kam" "$own" "$id")
  theirs=$(ng "$kam" "$other" "$id")
  echo "$x's call, Call-ID $id: $mine NG requests to $(jq -r .pod <<<"$own")'s gate, $theirs to $(jq -r .pod <<<"$other")'s" >>"$out/packets.txt"
  ((mine > 0 && theirs == 0)) || fail "the NG requests of $x's call did not all go to $(jq -r .pod <<<"$own"); see $out/packets.txt"
done

step "the summary"
node_logs
for i in 0 1; do
  "${kubectl[@]}" logs -n "$(jq -r .namespace <<<"${relays[i]}")" "$(jq -r .pod <<<"${relays[i]}")" -c relay \
    >"$out/$(jq -r .pod <<<"${relays[i]}").log"
  for u in ${calls[i]}; do
    got=$(sdp "$kam" "${at[$u]}")
    jq -e -R -s --argjson r "${relays[i]}" 'split("\n") | map(select(. != "") | split(":")) |
      length == 1 and (.[0] | .[0] == $r.ip and (.[1] | tonumber) >= $r.mediaFirst and (.[1] | tonumber) <= $r.mediaLast)' \
      <<<"$got" >/dev/null || fail "Kamailio's SDP to $u named ${got:-nothing}, not one media port of $(jq -r .pod <<<"${relays[i]}")'s block"
    echo "$u $got"
  done
done >"$out/sdp.txt"
jq -n --slurpfile blocks "$out/blocks.json" --slurpfile run "$out/calls/run.json" --rawfile sdp "$out/sdp.txt" '
  ($sdp | split("\n") | map(select(. != "") | split(" ") | {(.[0]): .[1]}) | add) as $s |
  [$blocks[0], [["ua-a", "ua-b"], ["ua-c", "ua-d"]]] | transpose | map(. as [$r, [$x, $y]] | $r + {call: {
    callID: first($run[0].directions[] | select(.from == $x) | .callID), caller: $x, callee: $y,
    sdp: {($x): $s[$x], ($y): $s[$y]},
    endToEnd: [$run[0].directions[] | select(.from == $x or .from == $y) | {from, to, lost: .loss.endToEnd.lost, of: .loss.endToEnd.denominator}]}})' \
  >"$out/summary/sharedip.json"
echo "sharedip.json: relay-a and relay-b on ${ips[0]}, their claims, devices, epochs and blocks, and their calls' SDP addresses" \
  >>"$out/summary/summary.txt"
step "done"
