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

# Usage: test/e2e/g3/upgrade_test.sh
#
# Checks, in a shell that sources test/e2e/g3/upgrade.sh, that its three
# steps run with a fake helm and kubectl and no cluster, and scrape the
# metrics after each, and that a failed helm fails the run, but for a
# rollback past HEAD's state schema; that cluster_state names no file of a
# kubectl that failed; that a wait of the setup that fails leaves the
# cluster's state; that the run up to the steps keeps the record of the
# freeze and the log of the base's dra-voip-node, and names the relay at
# which it ends; and that reads and writes find the schemas in this tree's
# internal/state/schema.go and in one with other numbers. Set VERBOSE=1 to
# print passing checks too.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name"
  fi
}

# steps SCHEMAS FAILING: the steps of a run whose schemas.txt is SCHEMAS,
# with a helm that fails in step FAILING, 1 to 3, or 0 for none. It sets rc
# to the run's exit status.
steps() {
  rm -rf "$tmp/out" && mkdir "$tmp/out"
  echo "$1" >"$tmp/out/schemas.txt"
  rc=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    failing=$3
    . "$1" "$2"
    helm=fake_helm n=0 kubectl=(fake_kubectl)
    fake_helm() { n=$((n + 1)); [[ $n != "$failing" ]]; }
    fake_kubectl() {
      case "$*" in
        *"pods/n2:"*) echo half; echo refused >&2; return 1 ;;
        *"pods/n3:"*) ;;
        *--raw*) echo "$3" ;;
        *) [[ -n ${NO_PODS:-} ]] || printf "%s\n" "n1 dra-voip-node w1" "c1 voip-controller w2" "n2 dra-voip-node w3" "n3 dra-voip-node w4"; [[ -z ${PODS_FAIL:-} ]] ;;
      esac
    }
    confirmations() { echo 0; }
    media_after() { :; }
    call() { [[ -z ${CALL_FAILS:-} ]]; }
    mark() { :; }
    cluster_state() { :; }
    make() { :; }
    during upgrade upgrade dra-voip
    during rollback rollback dra-voip 1
    during upgrade-2 upgrade dra-voip
    check_steps' upgrade "$here/upgrade.sh" "$tmp/out" "$2" >/dev/null 2>&1 || rc=$?
}

steps "3 3" 0
check "a run whose helm passes passes" test "$rc" -eq 0
check "each step writes its helm's exit code" test "$(cat "$tmp/out"/helm-{upgrade,rollback,upgrade-2}-rc.txt)" == $'0\n0\n0'
check "each step keeps a scrape of dra-voip-node and voip-controller" test \
  "$(cat "$tmp/out"/metrics-{upgrade,rollback,upgrade-2}/{dra-voip-node-w1,voip-controller-w2}.txt | sort -u)" == \
  $'/api/v1/namespaces/dra-voip-system/pods/c1:9400/proxy/metrics\n/api/v1/namespaces/dra-voip-system/pods/n1:29400/proxy/metrics'
check "a Pod that fails or answers nothing leaves only a .failed file" test "$(cd "$tmp/out/metrics-upgrade" && echo *)" == \
  "dra-voip-node-w1.txt dra-voip-node-w3.failed dra-voip-node-w4.failed voip-controller-w2.txt"
check "the .failed file holds the error" test "$(cat "$tmp/out/metrics-upgrade/dra-voip-node-w3.failed")" == refused
PODS_FAIL=1 steps "3 3" 0
check "a failed list of the Pods leaves only pods.failed" test "$rc $(cd "$tmp/out/metrics-upgrade" && echo *)" == "0 pods.failed"
NO_PODS=1 steps "3 3" 0
check "an empty list of the Pods leaves no file" test "$rc $(ls -A "$tmp/out/metrics-upgrade")" == "0 "
steps "3 3" 2
check "a failed rollback fails the run" test "$rc" -eq 1
check "steps.txt names helm's logs from OUT_DIR" test "$(tail -n 1 "$tmp/out/steps.txt")" == "demo: a helm step failed; see helm-*.log"
CALL_FAILS=1 steps "3 3" 0
check "a failed call fails the run, and steps.txt names its run.json from OUT_DIR" test "$rc $(tail -n 1 "$tmp/out/steps.txt")" == \
  "1 demo: a call failed its checks; see call-*/run.json"
steps "2 3" 2
check "a failed rollback past HEAD's schema passes the run" test "$rc" -eq 0
check "the judge still gets the failed rollback's exit code" test "$(cat "$tmp/out/helm-rollback-rc.txt")" == 1
steps "2 3" 1
check "a failed upgrade fails a run past HEAD's schema" test "$rc" -eq 1
steps "2 3" 3
check "a failed second upgrade fails a run past HEAD's schema" test "$rc" -eq 1

# half runs cluster_state, to its end, with a kubectl that always fails
# halfway.
half() {
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    . "$1" "$2"
    kubectl=(fake_kubectl)
    fake_kubectl() { echo half; return 1; }
    cluster_state half || true' half "$here/upgrade.sh" "$tmp/out"
}

half
check "cluster_state gives no file its name when kubectl fails" test "$(cd "$tmp/out" && echo *-half.json*)" == \
  "$(printf '%s-half.json.tmp ' blockquarantines controller leases ledgers relayepochs relayobjects relays resourceclaims resourceslices | sed 's/ $//')"

# wait_of COMMAND [FIRST] runs setup with COMMAND, after FIRST, and a fake
# kubectl and container runtime, and sets rc. kubectl prints the nodes as
# frozen once kubelet was stopped, and fails to read what $bad names.
wait_of() {
  rm -rf "$tmp/out" && mkdir "$tmp/out"
  rc=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    trap "last_look || true; echo ended >>$out/trap.txt" EXIT
    kubectl=(nodes) runtime=kubelet worker2=w2 state=ready
    nodes() { echo "$state"; [[ $* != "get ${bad:-none} "* ]]; }
    kubelet() { case $* in *STOP*) state=frozen ;; *CONT*) state=ready; ls "$out" >"$out/cont.txt" ;; *) echo "stat $state" ;; esac; }
    cluster_state() {
      local k
      for k in relays leases relayobjects; do keep "$out/$k-$1.json" nodes get "$k" -o json; done
    }
    node_logs() { echo "$state" >"$out/logs.txt"; }
    $4
    setup voip-ns1/relay-1 "relay-1 is not Ready" $3
    echo on >"$out/went-on.txt"' setup "$here/upgrade.sh" "$tmp/out" "$1" "${2:-true}" >/dev/null 2>&1 || rc=$?
}

wait_of true
check "a wait of the setup that succeeds goes on" test "$rc $(cd "$tmp/out" && echo *)" == "0 logs.txt pods-last.json trap.txt went-on.txt"
wait_of "fail late"
check "a wait of the setup that fails ends the run with the state" test "$rc $(cd "$tmp/out" && echo *)" == \
  "1 leases-before.json logs.txt node-before.log nodes-before.json nodes-stopped.json pods-last.json relayobjects-before.json relays-before.json steps.txt stopped.txt trap.txt"
check "stopped.txt names the Relay and what is missing" test "$(cat "$tmp/out/stopped.txt")" == "voip-ns1/relay-1: relay-1 is not Ready"
check "the run ends once" test "$(cat "$tmp/out/trap.txt")" == ended
wait_of "fail late" "eval bad=leases"
check "a failed read leaves only its own file out" test "$rc $(cd "$tmp/out" && echo *-before.json stopped.txt)" == \
  "1 nodes-before.json relayobjects-before.json relays-before.json stopped.txt"
check "steps.txt names the file of a failed read" grep -qx "demo: could not read leases-before.json" "$tmp/out/steps.txt"
wait_of "fail late" "eval bad=nodes"
check "without the nodes the rest is kept" test "$rc $(cd "$tmp/out" && echo *-before.json stopped.txt)" == \
  "1 leases-before.json relayobjects-before.json relays-before.json stopped.txt"

wait_of "fail late" freeze
check "with kubelet frozen, a failed wait leaves the nodes from before and those at the stop" \
  test "$(cat "$tmp/out"/nodes-{before,stopped}.json)" == $'ready\nfrozen'
check "freeze keeps kubelet's state after the signal" test "$(cat "$tmp/out/kubelet-frozen.txt")" == "stat frozen"
check "the frozen kubelet goes on after stopped.txt and before the logs are read" \
  test "$rc $(grep -c stopped.txt "$tmp/out/cont.txt") $(cat "$tmp/out/logs.txt" "$tmp/out/node-before.log" | xargs)" == "1 1 ready ready"
# shellcheck disable=SC2016 # expanded by the inner shell
wait_of "fail late" 'eval nodes() { echo half; [[ $1 != logs ]]; }'
check "a failed read of the base's log leaves no node-before.log, and the last look goes on" \
  test -e "$tmp/out/logs.txt" -a ! -e "$tmp/out/node-before.log"
wait_of "fail late" "eval freeze; kubelet() { return 1; }"
check "a second worker that runs no command while frozen leaves no stopped.txt" test "$rc $(cd "$tmp/out" && echo stop*)" == "125 stop*"
wait_of true "eval freeze; thaw"
check "after thaw the next wait takes the nodes anew" test ! -e "$tmp/out/nodes-before.json"
for code in 125 127; do
  wait_of "exit $code"
  check "exit code $code leaves no stopped.txt" test "$rc $(cd "$tmp/out" && echo *)" == "$code logs.txt pods-last.json trap.txt"
done

# shellcheck disable=SC2016 # expanded by the inner shell
wait_of true 'eval kubelet() { [[ $* != *MainPID* ]]; }; freeze'
check "a failed read of kubelet's state leaves no such file, and the run goes on" \
  test -e "$tmp/out/went-on.txt" -a ! -e "$tmp/out/kubelet-frozen.txt"

# unprepare_of CODE [RUNTIME] is wait_of the Unprepare on a node where
# dravoip-prepare exits with CODE, through the container runtime RUNTIME.
unprepare_of() {
  mkdir -p "$tmp/bin"
  printf '#!/bin/sh\nexit %s\n' "$1" >"$tmp/bin/dravoip-prepare"
  chmod +x "$tmp/bin/dravoip-prepare"
  echo '{"metadata": {"name": "c", "uid": "u"}}' >"$tmp/claim.json"
  PATH=$tmp/bin:$PATH wait_of "unprepare voip-ns2 $tmp/claim.json" "eval kubelet() { ${2:-\"\${@:3\}\"}; }"
}
unprepare_of 0
check "an Unprepare that is accepted goes on" test "$rc" -eq 0
unprepare_of 1
check "a refused Unprepare ends the run with stopped.txt" test "$rc $(cd "$tmp/out" && echo stop*)" == "1 stopped.txt"
unprepare_of 124
check "an Unprepare that takes 60 s ends the run with stopped.txt" test "$rc $(cd "$tmp/out" && echo stop*)" == "1 stopped.txt"
unprepare_of 0 "return 1"
check "an Unprepare that the runtime could not start leaves no stopped.txt" test "$rc $(cd "$tmp/out" && echo stop*)" == "125 stop*"
unprepare_of 127
check "a node without dravoip-prepare leaves no stopped.txt" test "$rc $(cd "$tmp/out" && echo stop*)" == "125 stop*"

# shellcheck disable=SC2016 # expanded by the inner shell
wait_of true 'eval cd "$out"; echo old | tee marks.tsv stopped.txt nodes-before.json nodes-stopped.json leases-before.json{,.tmp} kubelet-frozen.txt kubelet-unprepared.txt node-before.log{,.tmp} {claim,pod,unprepare}-relay-2.json; fresh'
check "fresh clears marks.tsv and an earlier run's files of the stop, of the freeze, of relay-2's claim and of the state before" test "$(cd "$tmp/out" && echo * && cat marks.tsv)" == \
  "logs.txt marks.tsv pods-last.json trap.txt went-on.txt"
# shellcheck disable=SC2016 # expanded by the inner shell
wait_of true 'eval cd "$out"; mkdir helm-charts metrics-before {call,metrics}-{upgrade,rollback,upgrade-2};
  echo old | tee call-notes.txt metrics-before/old {call,metrics}-upgrade/old leases-{upgrade,rollback,upgrade-2}.json{,.tmp} {helm,call}-{upgrade,rollback,upgrade-2}-rc.txt helm-{upgrade,rollback,upgrade-2}.log; fresh'
check "fresh clears an earlier run's steps and nothing else" test "$(cd "$tmp/out" && echo *)" == \
  "call-notes.txt helm-charts logs.txt marks.tsv pods-last.json trap.txt went-on.txt"

# main_of FAILING runs the script from its first line on, in a used
# OUT_DIR, with no step and a cluster whose every Pod is Ready, but for
# relay-1: the first look at it fails and the second finds it not Ready.
# A call of kubectl that is or ends in FAILING fails each time, and FAILING
# unprepare refuses the Unprepare. It sets rc.
main_of() {
  rm -rf "$tmp/out" "$tmp/root" && mkdir -p "$tmp/out" "$tmp/root/hack/kind"
  echo old >"$tmp/out/stopped.txt"
  printf '#!/bin/sh\nprintf "%%s\\n" node controller relay\n' >"$tmp/root/hack/kind/cluster.sh"
  chmod +x "$tmp/root/hack/kind/cluster.sh"
  rc=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER UPGRADE_BASE=base bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    root=$3 failing=$4 kubectl=(cluster) helm=true runtime=kubelet worker=w1 worker2=w2
    trace() { echo "$1" >>"$out/trace.txt"; }
    cluster() {
      local ready=True
      if [[ $* == wait* || $* == *"$failing" || $1 == "$failing" ]]; then return 1; fi
      case $* in
        *"pod relay-1 -o json")
          echo look >>"$out/looks.txt"
          case $(wc -l <"$out/looks.txt") in 1) return 1 ;; 2) ready=False ;; esac ;;
        *"relay-2 -o json") trace pod ;;
        logs*) trace log ;;
      esac
      echo "{\"metadata\": {\"name\": \"c\", \"uid\": \"u\"}, \"spec\": {\"nodeName\": \"w2\"},
        \"status\": {\"allocation\": {}, \"conditions\": [{\"type\": \"Ready\", \"status\": \"$ready\"}]}}"
    }
    kubelet() {
      case $* in
        *STOP*) trace STOP ;;
        *CONT*) trace CONT ;;
        *-unprepare*) trace unprepare; [[ $failing != unprepare ]] || return 3 ;;
        */stat*) trace stat; echo stat ;;
      esac
    }
    sleep() { SECONDS=$((SECONDS + 100)); }
    git() { echo base; }
    go() { :; }
    reads() { echo 1; }
    writes() { echo 1; }
    built() {
      local img
      mkdir -p "$root/_output/images"
      for img in "$@"; do echo "{\"image\": \"$img\"}" >"$root/_output/images/$img.json"; done
    }
    cluster_up() { digests=(node controller relay rtpengine); }
    unschedulable() { cluster unschedulable; }
    starting() { cluster starting; }
    during() { trace "$1"; }
    for f in install_chart blocks scrape check_steps; do eval "$f() { :; }"; done
    eval "$(sed "1,/^\[\[ .*return 0\$/d" "$1")"' run "$here/upgrade.sh" "$tmp/out" "$tmp/root" "$1" >"$tmp/run.log" 2>&1 || rc=$?
}

main_of none
check "a run whose relays come up reaches its end" test "$rc $(tail -n 1 "$tmp/out/steps.txt")" == "0 demo: done"
check "the run clears what an earlier one left" test ! -e "$tmp/out/stopped.txt"
check "the run looks at relay-1 until it is Ready" test "$(wc -l <"$tmp/out/looks.txt")" -eq 3
check "the run records relay-2 and kubelet while kubelet is frozen and reads the base's log before the steps" \
  test "$(xargs <"$tmp/out/trace.txt")" == "STOP stat pod unprepare pod stat CONT log upgrade rollback upgrade-2"
check "the run keeps the record of the freeze and the base's log and drops the nodes from before the freeze" \
  test "$(cd "$tmp/out" && echo kubelet* node* pod-*)" == "kubelet-frozen.txt kubelet-unprepared.txt node-before.log pod-relay-2.json"
for failing in "-o name" logs; do
  main_of "$failing"
  check "a run without the base's log for want of \"$failing\" reaches its end" \
    test "$rc $(tail -n 1 "$tmp/out/steps.txt")" == "0 demo: done" -a ! -e "$tmp/out/node-before.log"
done
while IFS='|' read -r failing want; do
  main_of "$failing"
  check "stopped.txt says where a run without \"$failing\" ends" test "$rc $(cat "$tmp/out/stopped.txt")" == "1 $want"
done <<'EOF'
pod relay-1|voip-ns1/relay-1: no Pod relay-1
pod relay-1 -o json|voip-ns1/relay-1: relay-1 is not Ready
pod relay-2|voip-ns2/relay-2: no Pod relay-2
pod relay-2 -o json|voip-ns2/relay-2: relay-2 is not bound with its claim allocated
unprepare|voip-ns2/relay-2: relay-2's claim was not unprepared
pod relay-2.2|voip-ns2/relay-2: no Pod relay-2.2
pod relay-2.2 -o json|voip-ns2/relay-2: relay-2.2 is not Ready
pod relay-3|voip-ns1/relay-3: no Pod relay-3
unschedulable|voip-ns1/relay-3: relay-3 is not Pending for want of a block
starting|voip-ns1/relay-3: not every block is Starting in the slices
EOF

# schemas TREE prints what reads and writes print for TREE.
schemas() {
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    echo "$(reads "$3") $(writes "$3")"' schemas "$here/upgrade.sh" "$tmp/out" "$1" 2>&1
}

read -r r w <<<"$(schemas "${here%/test/e2e/g3}")"
check "this tree's schema.go gives one schema read and one written" test "$w" -gt 0 -a "$r" -ge "$w"
mkdir -p "$tmp/tree/internal/state"
sed -e 's/^const TargetSchema = .*/const TargetSchema = 10/' -e 's/^var SupportedSchemas = .*/var SupportedSchemas = []uint32{2, 10, 9}/' \
  "${here%/test/e2e/g3}/internal/state/schema.go" >"$tmp/tree/internal/state/schema.go"
check "the highest schema read is taken as a number" test "$(schemas "$tmp/tree")" == "10 10"

if ((fails)); then
  echo "upgrade_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "upgrade_test: $passes checks passed"
