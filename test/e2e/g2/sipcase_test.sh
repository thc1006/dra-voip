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

# sipcase_test.sh runs sipcase.sh against a fake lib.sh, go, podman,
# tcpdump, sleep and sipcase, and checks what it gives sipcase kind, its
# scripts, when it creates the trigger files, how it captures, how it
# queries M13's relay, and what it keeps and judges.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0
fail() {
  echo "FAIL: $*" >&2
  tail -n 5 "$T"/out/capture/*.stderr >&2 2>/dev/null || true
  fails=$((fails + 1))
}

mkdir -p "$T/root/test/e2e/g2" "$T/bin"
cp "$here/sipcase.sh" "$here/siplib.sh" "$here/capture.sh" "$T/root/test/e2e/g2/"
cp -r "$root/test/media/sipua/testdata" "$T/scripts"
mkdir -p "$T/root/test/media/sipua"
ln -s "$T/scripts" "$T/root/test/media/sipua/testdata"
cat >"$T/root/test/e2e/g2/lib.sh" <<'SH'
root=$T/root runtime=${RT:-podman} name=dravoip-g1-g2-sipcase subnet=10.89.0.0/24 cp_ip=10.89.0.4
cgroupfs=$T/cg
pjsua=localhost/dra-voip/pjsua:x
mkdir -p "$1"
out=$(cd "$1" && pwd)
g2_up() {
  # install_chart takes the path of the chart from chart, if set.
  echo "g2_up $* relays ${g2_relays:-2}${g2_relay_faults:+ with faults}${chart:+ of $chart}" >>"$T/calls"
  local i
  for ((i = 1; i <= $1; i++)); do echo "1 10.89.0.22$i 32 5060"; done >"$out/ua.list"
  jq -n '{items: [{spec: {blocks: [{name: "b1", advertisedIP: "10.89.0.2", gateIngress: {bindIP: "10.89.0.2", port: 25101},
    mediaFirst: 30000, mediaLast: 30099, kamailioSetID: 7}]}}, {spec: {blocks: [{name: "b2", advertisedIP: "10.89.0.3",
    gateIngress: {port: 25202}, mediaFirst: 31000, mediaLast: 31099, kamailioSetID: 8}]}}]}' >"$out/endpointownerships.json"
  placing=() relays=("voip-ns1 relay-1")
}
claim() { echo "{\"metadata\": {\"uid\": \"claim-$2\"}}"; }
relay_epoch() {
  jq -n --arg c "$1" '{spec: {claimUID: $c, epoch: "e-\($c)", node: "node-\($c)", block: "b1"}}'
}
kubectl=(kubectl)
# Without errexit it would go on after the log that fails.
evidence() {
  echo evidence >>"$T/calls"
  : >"$out/relayepochs.json"
  [[ -z ${NO_LOG:-} ]]
  echo '{"items": []}' >"$out/relayepochs.json"
  echo '{"items": []}' >"$out/blockquarantines.json"
}
finish() {
  local rc=$? p
  if ((${#placing[@]})); then
    for p in "${placing[@]}"; do kill -0 "$p" 2>/dev/null || echo "stopped $p after its end" >>"$T/calls"; done
    kill "${placing[@]}" 2>/dev/null || true
    wait "${placing[@]}" || true
  fi
  [[ -n ${collected:-} ]] || echo "evidence again" >>"$T/calls"
  echo "finish $rc" >>"$T/calls"
  exit "$rc"
}
step() { echo "step $*" >>"$out/steps.txt"; }
fail() {
  echo "fail $*" >>"$out/steps.txt"
  exit 1
}
# The polls do not wait on the fake sleep.
wait_for() {
  local end=$((SECONDS + $1))
  until "${@:3}" >/dev/null 2>&1; do
    ((SECONDS < end)) || fail "no $2"
    /bin/sleep 0.05
  done
}
SH
# The fake go builds each binary as a script that logs its arguments, or
# as the fake of that name. The fake sipcase kind writes ua-a's call step,
# ended T0_AGO seconds ago, and waits for the BYE's trigger.
cat >"$T/bin/go" <<'SH'
#!/bin/bash
echo "go CGO_ENABLED=${CGO_ENABLED:-} $*" >>"$T/calls"
printf '#!/bin/bash\necho "%s $*" >>"$T/calls"\n' "${4##*/}" >"$3"
if [[ -e $T/fake/${4##*/} ]]; then cat "$T/fake/${4##*/}" >>"$3"; fi
chmod +x "$3"
SH
mkdir "$T/fake"
cat >"$T/fake/sipcase" <<'SH'
out=$(sed -n 's/.* -out \([^ ]*\).*/\1/p' <<<"$*")
case $1 in
kind)
  if [[ $* == *" -a-ua ua-c "* ]]; then
    mkdir -p "$out/ua-c/out" "$out/triggers"
    echo "{\"id\": \"call\", \"callID\": \"id-${out##*/}\"}" >"$out/ua-c/out/steps.jsonl"
    ls "${out%/*}/triggers" >"$T/beside" 2>/dev/null
    if [[ ${out##*/} == "${HANG:-}" ]]; then
      trap 'echo "stopped ${out##*/}" >>"$T/calls"; exit 1' TERM
      echo "$PPID" >"$T/driver"
      for i in {1..200}; do /bin/sleep 0.05; done
    fi
    # An M14 call with a BYE goes on until its trigger comes.
    if grep -q m14-bye "$T/out/scripts/ua-c.json" 2>/dev/null; then
      for i in {1..200}; do
        [[ ! -e $out/triggers/m14-bye ]] || break
        /bin/sleep 0.05
      done
    fi
    [[ ${out##*/} != "${CALL_FAILS:-}" ]]
    exit
  fi
  mkdir -p "$out/ua-a/out"
  echo "$PPID" >"$T/placer"
  if [[ -n ${CGROUP_GONE:-} ]]; then mv "$T/cg/node/kubelet.slice" "$T/cg/gone"; fi
  if [[ -n ${STALL:-} ]]; then /bin/sleep 1; fi
  echo '{"Network": "n", "Relays": null}' >"$out/topology.json"
  ns=$(($(date +%s%N) - T0_AGO * 1000000000))
  jq -cn --arg end "$(date -u -d "@${ns:0:-9}.${ns: -9}" +%FT%T.%NZ)" '{id: "call", end: $end, callID: "call-1"}' >"$out/ua-a/out/steps.jsonl"
  for i in {1..200}; do
    if ls "$out/triggers/"*-bye >/dev/null 2>&1; then exit "${KIND_EXIT:-0}"; fi
    /bin/sleep 0.05
  done
  exit 3
  ;;
query) exit "${QUERY_EXIT:-0}" ;;
judge)
  kase=${*: -2:1}
  echo "${kase%%-*}-${JUDGED:-sip: holds}"
  exit "${JUDGE_EXIT:-0}"
  ;;
esac
SH
echo 'echo "[\"$*\"]"' >"$T/fake/gatefault"
cat >"$T/bin/kubectl" <<'SH'
#!/bin/bash
echo "kubectl $*" >>"$T/calls"
if [[ $1 == exec && $* == *"htable.get tok boot" ]]; then
  inc=1-a
  if grep -q 'crictl stop' "$T/calls"; then inc=2-b; fi
  printf '{\n\titem: {\n\t\tname: boot\n\t\tvalue: %s\n\t}\n}\n' "$inc"
  exit "${BOOT_EXIT:-0}"
fi
# Kamailio counts the held call's entry until the second call went.
if [[ $1 == exec ]]; then
  if [[ -e $T/out/second ]]; then echo 0; else echo 1; fi
  exit
fi
case $2 in
-n) if [[ -z ${NO_CONTAINER:-} ]]; then echo containerd://abc123; fi ;;
resourceslices)
  jq -n '{items: [{spec: {devices: [{name: "b2", attributes: {relayBackendPort: {int: 26002}}}, {name: "b1", attributes: {relayBackendPort: {int: 26001}}}]}}]}'
  ;;
# After its container was stopped, Kamailio has the old incarnation for one
# look more, and its sets have it for two. NOT_OPEN is its admission in place
# of Open, and SETS a jq filter that changes the sets.
controlterm)
  new=1-a
  if grep -q 'crictl stop' "$T/calls"; then
    echo look >>"$T/out/looks"
    if [[ $(wc -l <"$T/out/looks") != 1 ]]; then new=2-b; fi
  fi
  jq -n --arg i "$new" --arg a "${NOT_OPEN:-Open}" '{status: {admission: $a, incarnation: $i}}'
  ;;
setauthorities)
  new=1-a
  if [[ -e $T/out/looks && $(wc -l <"$T/out/looks") -ge 3 ]]; then new=2-b; fi
  jq -n --arg i "$new" '{items: [{spec: {revision: 3}, status: {revision: 3, readBack: "Matched", incarnation: $i}}]}' | jq "${SETS:-.}"
  ;;
pods)
  n=0
  if grep -q 'crictl stop' "$T/calls"; then n=1; fi
  jq -n --argjson n "$n" '{items: [{spec: {nodeName: "cp-node"}, status: {containerStatuses: [{name: "kamailio", restartCount: $n}]}}]}'
  exit "${PODS_EXIT:-0}"
  ;;
*) echo "{\"kind\": \"$2\"}" ;;
esac
SH
cat >"$T/bin/podman" <<'SH'
#!/bin/bash
echo "podman $*" >>"$T/calls"
case $1 in
ps) cat "$T/ps" 2>/dev/null || true ;;
network) echo podman9 ;;
exec)
  echo "$4"
  [[ $* != *"crictl stop"* ]] || exit "${STOP_EXIT:-0}"
  exit "${JOURNAL_EXIT:-0}"
  ;;
inspect) if [[ $* == *CgroupPath* ]]; then echo /node; else echo 4242; fi ;;
unshare)
  shift
  if [[ $1 == --rootless-netns ]]; then shift; fi
  exec "$@"
  ;;
esac
SH
# The fake kubectl gives the relay's container the ID abc123, or none
# with NO_CONTAINER.
# The cgroups of the relay's node and, inside it, its container.
relay_cg=$T/cg/node/kubelet.slice/kubelet-kubepods.slice/cri-containerd-abc123.scope
mkdir -p "$relay_cg"
for d in "$T/cg/node" "$relay_cg"; do
  n=1
  [[ $d == "$relay_cg" ]] && n=2
  printf 'some avg10=0.00 avg60=0.00 avg300=0.00 total=%d1\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=%d2\n' "$n" "$n" >"$d/cpu.pressure"
  printf 'usage_usec %d3\nuser_usec 5\nnr_periods %d4\nnr_throttled %d5\nthrottled_usec %d6\n' "$n" "$n" "$n" "$n" >"$d/cpu.stat"
done
cat >"$T/bin/nsenter" <<'SH'
#!/bin/bash
echo "nsenter ${*:1:3}" >>"$T/calls"
exec "${@:4}"
SH
# The fake tcpdump reads Kamailio's delete of ua-a's call from a capture, or
# with NO_DELETE only that of another call. It sets its own SIGINT handler,
# as tcpdump does: bash cannot trap a signal that a background job ignores
# from its start. The NG capture ignores SIGINT with TCPDUMP_STUCK, and the
# bridge's exits with TCPDUMP_EXIT, or after its first counts with
# TCPDUMP_SHORT.
cat >"$T/bin/tcpdump" <<'PY'
#!/usr/bin/env python3
import os, signal, sys, time
def log(line):
    with open(os.environ["T"] + "/calls", "a") as f:
        f.write(line + "\n")
def stop(*_):
    log("tcpdump stopped")
    sys.stderr.write("0 packets captured\n")
    sys.exit(0 if ng or sys.argv[2] in ("eth0", "lo") else int(os.environ.get("TCPDUMP_EXIT", "0")))
if "-r" in sys.argv:
    print("....d7:call-id6:%s8:from-tag1:a7:command6:deletee" % ("call-2" if os.environ.get("NO_DELETE") else "call-1"))
    sys.exit(0)
ng = sys.argv[2] != "lo" and "10.89.0.221" not in sys.argv[-1]
log("tcpdump " + " ".join(sys.argv[1:]))
# SIGUSR1 can come while sys.stderr writes "listening on", when Python lets
# nothing else write to it, or before the exit of TCPDUMP_GONE.
def counts(*_):
    os.write(2, b"tcpdump: 0 packets captured, 3 packets received by filter, 0 packets dropped by kernel\n")
    if os.environ.get("TCPDUMP_SHORT") and "10.89.0.221" in sys.argv[-1] and sys.argv[2] != "eth0":
        os._exit(0)
signal.signal(signal.SIGUSR1, signal.SIG_IGN if os.environ.get("TCPDUMP_GONE") else counts)
signal.signal(signal.SIGINT, signal.SIG_IGN if ng and os.environ.get("TCPDUMP_STUCK") else stop)
if ng:
    with open(os.environ["T"] + "/pid", "w") as f:
        f.write(str(os.getpid()))
print("packets", flush=True)
if not os.environ.get("TCPDUMP_DEAF"):
    sys.stderr.write("listening on " + sys.argv[2] + "\n")
    sys.stderr.flush()
if os.environ.get("TCPDUMP_GONE"):
    sys.exit(1)
while True:
    time.sleep(0.05)
PY
# The fake sleep keeps how long it was asked to sleep, the triggers there
# were, and when the sleep would end, in seconds after the call step, but
# for the samplers' 1 s and 0.1 s and a poll's 0.2 s, which it sleeps. The
# driver's own 1 s is in $T/calls.
cat >"$T/bin/sleep" <<'SH'
#!/bin/bash
if [[ $1 == 0.1 && -n ${STALL:-} && ! -e $T/stalled ]]; then
  : >"$T/stalled"
  exec /bin/sleep 0.7
fi
if [[ $1 == 1 && $PPID == "$(cat "$T/placer" 2>/dev/null)" ]]; then echo "the driver slept 1" >>"$T/calls"; fi
if [[ $1 == 1 || $1 == 0.1 || $1 == 0.2 ]]; then exec /bin/sleep "$1"; fi
now=$(date +%s.%N)
end=$(date -d "$(jq -r .end "$T/out/ua-a/out/steps.jsonl")" +%s.%N)
due=$(awk -v now="$now" -v s="$1" -v end="$end" 'BEGIN { printf "%.3f", now + s - end }')
echo "$1 $(ls "$T/out/triggers" | paste -sd,) $due" >>"$T/sleeps"
SH
chmod +x "$T/bin/"*

# drive VARIANT ENV... runs sipcase.sh for VARIANT with ENV in a new
# OUT_DIR, $T/out, and sets rc to its exit status.
drive() {
  rm -rf "$T/out" "$T/calls" "$T/sleeps"
  mkdir "$T/out" "$T/out/triggers"
  run_in "$T/out" "$@"
}

# run_in OUT_DIR VARIANT ENV... is drive in OUT_DIR as it is.
run_in() {
  rc=0
  (cd "$T" && env T="$T" PATH="$T/bin:$PATH" T0_AGO=4 SIPCASE_VARIANT="$2" "${@:3}" "$T/root/test/e2e/g2/sipcase.sh" "$1" >"$T/stdout" 2>"$T/stderr") || rc=$?
}

# stops VARIANT CALL: a SIGTERM to the driver while CALL of ua-c hangs
# stops CALL before the cluster goes.
stops() {
  local i
  rm -f "$T/driver"
  drive "$1" HANG="$2" &
  for i in {1..200}; do
    [[ ! -s $T/driver ]] || break
    /bin/sleep 0.05
  done
  kill "$(cat "$T/driver")"
  wait "$!" || true
  [[ $(grep -e '^stopped' -e '^finish' "$T/calls" | cut -d' ' -f1 | paste -sd' ') == "stopped finish" ]]
}

# sleeps WANT...: the driver's sleeps would end WANT seconds after the call
# step, or up to 0.9 s later on a busy host, in order.
sleeps() {
  (($(wc -l <"$T/sleeps") == $#)) &&
    paste -d' ' "$T/sleeps" <(printf '%s\n' "$@") | awk '$1 !~ /^[0-9]+\.[0-9][0-9][0-9]$/ || $(NF - 1) - $NF < -0.01 || $(NF - 1) - $NF > 0.9 { exit 1 }'
}

# triggers WANT...: before each sleep, the triggers were WANT.
triggers() {
  [[ $(cut -d' ' -f2 "$T/sleeps" | paste -sd' ') == "$*" ]]
}

kind="kind -network dravoip-g1-g2-sipcase -subnet 10.89.0.0/24 -kamailio 10.89.0.4 -sipua $T/out/bin/sipua -out $T/out -limit 3m"
for v in ng14-cancel m13-refuse m13-slow-refusal; do
  kase=${v%%-*} a=m13-ua-a.json
  [[ $kase == m13 ]] || a=$v-ua-a.json
  drive "$v"
  ((rc == 0)) || fail "$v: exit $rc: $(cat "$T/out/steps.txt")"
  grep -qx "g2_up 2 relays 1" "$T/calls" || fail "$v: not on relay-1 alone: $(cat "$T/calls")"
  grep -qx "sipcase $kind -a $T/out/scripts/ua-a.json -b $T/out/scripts/ua-b.json" "$T/calls" || fail "$v: kind: $(cat "$T/calls")"
  cmp -s "$T/scripts/$v-ua-b.json" "$T/out/scripts/ua-b.json" || fail "$v: ua-b's script: $(cat "$T/out/scripts/ua-b.json")"
  cmp -s "$T/scripts/$a" "$T/out/scripts/ua-a.json" || fail "$v: ua-a's script: $(cat "$T/out/scripts/ua-a.json")"
  grep -A1 '^the driver slept 1' "$T/calls" | grep -q '^tcpdump stopped' || fail "$v: no second for the delete's reply before the captures stop: $(cat "$T/calls")"
  sleeps 10 20 25 30 || fail "$v: slept $(paste -s "$T/sleeps"), want ends at 10 20 25 30"
  triggers "" "$kase-reinvite-1" "$kase-reinvite-1,$kase-reinvite-2" "$kase-reinvite-1,$kase-reinvite-2" || fail "$v: triggers before each sleep: $(paste -s "$T/sleeps")"
  [[ $(grep '^sipcase query' "$T/calls") == "sipcase query -capture $T/out/capture/ng.pcap.part -relay 10.89.0.2:25101 -claim claim-relay-1 -epoch e-claim-relay-1 -call call-1 -out $T/out podman exec dravoip-g1-g2-sipcase-control-plane /usr/local/bin/ngquery" ]] ||
    fail "$v: query: $(cat "$T/calls")"
  jq -e '.G2 and .Network == "n" and .Sets == {"ua-a": 7} and .Relays == [
    {Name: "relay-1", IP: "10.89.0.2", SetID: 7, NGPort: 25101, MediaMin: 30000, MediaMax: 30099}]' "$T/out/topology.json" >/dev/null ||
    fail "$v: topology.json: $(cat "$T/out/topology.json")"
  [[ $(cat "$T/out/journals/relay-1.journal") == /var/lib/dra-voip/journal/claim-relay-1/ng.journal ]] || fail "$v: journals: $(ls "$T/out/journals")"
  for t in resf resu; do
    if ! grep -qx "kubectl exec -n kamailio deploy/kamailio -c kamailio -- kamcmd htable.dump $t" "$T/calls" || [[ ! -s $T/out/kamailio-$t.txt ]]; then
      fail "$v: $t not kept: $(cat "$T/calls")"
    fi
  done
  [[ $(grep -e '^evidence' -e '^sipcase judge' "$T/calls" | paste -sd'|') == "evidence|sipcase judge -oracle d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae -env g0a-podman $kase $T/out" ]] ||
    fail "$v: evidence and judge: $(cat "$T/calls")"
  [[ $(cat "$T/out/verdict.txt") == "$kase-sip: holds" ]] || fail "$v: verdict.txt: $(cat "$T/out/verdict.txt")"
  for f in "$kase-reinvite-1" "$kase-reinvite-2" "$kase-bye"; do
    [[ -e $T/out/triggers/$f ]] || fail "$v: no trigger $f"
  done
  if ! grep -qx "go CGO_ENABLED=0 build -o $T/out/bin/ngquery ./test/media/cmd/ngquery" "$T/calls" ||
    ! grep -qx "podman cp $T/out/bin/ngquery dravoip-g1-g2-sipcase-control-plane:/usr/local/bin/ngquery" "$T/calls"; then
    fail "$v: ngquery is not static on the control plane: $(cat "$T/calls")"
  fi
done
grep -qx "go CGO_ENABLED=0 build -o $T/out/bin/sipua ./test/media/cmd/sipua" "$T/calls" || fail "sipua is not static: $(cat "$T/calls")"
jq -e '[.name, .claimUID, .epoch, .node, .block.name] == ["relay-1", "claim-relay-1", "e-claim-relay-1", "node-claim-relay-1", "b1"]' \
  "$T/out/relay.json" >/dev/null || fail "relay.json: $(cat "$T/out/relay.json")"
grep -qx "podman ps --filter network=dravoip-g1-g2-sipcase --filter ancestor=localhost/dra-voip/pjsua:x --format {{.Names}}" \
  "$T/calls" || fail "no check for pjsua containers: $(cat "$T/calls")"

# The captures listen and print their first counts before sipcase kind, and
# get SIGINT after it.
counts="tcpdump: 0 packets captured, 3 packets received by filter, 0 packets dropped by kernel
0 packets captured"
for f in bridge ng relay; do
  if [[ $(cat "$T/out/capture/$f.pcap") != packets || $(ls "$T/out/capture") == *.p[ai]* ]] || [[ $(sed 1d "$T/out/capture/$f.stderr") != "$counts" ]]; then
    fail "capture $f: $(ls "$T/out/capture"), $(cat "$T/out/capture/$f.stderr")"
  fi
done
# The sampler wrote the host's pressure and load, and stopped with the
# captures.
n=$(wc -l <"$T/out/host.tsv")
/bin/sleep 1.5
if ((n == 0 || n != $(wc -l <"$T/out/host.tsv"))) || grep -qvP '^\d+\.\d{9}\t\d+\.\d\d\t\d+\.\d\d$' "$T/out/host.tsv"; then
  fail "host.tsv: $n lines, then $(wc -l <"$T/out/host.tsv"): $(cat "$T/out/host.tsv")"
fi
# cgroup.tsv has its header, then rows of the host's totals and the fake
# cgroups' counters, and stopped with the captures too.
n=$(wc -l <"$T/out/capture/cgroup.tsv")
/bin/sleep 0.5
if ((n < 3 || n != $(wc -l <"$T/out/capture/cgroup.tsv"))) ||
  [[ $(head -n1 "$T/out/capture/cgroup.tsv") != "$(printf '%s\t' time host_some host_full relay_some relay_full relay_usage_usec relay_nr_periods \
    relay_nr_throttled relay_throttled_usec node_some node_full node_usage_usec node_nr_periods node_nr_throttled node_throttled_usec | sed 's/\t$//')" ]] ||
  grep -vxP '\d+\.\d{6}\t\d+\t\d+\t21\t22\t23\t24\t25\t26\t11\t12\t13\t14\t15\t16' <(tail -n +2 "$T/out/capture/cgroup.tsv") >/dev/null; then
  fail "cgroup.tsv: $n lines, then $(wc -l <"$T/out/capture/cgroup.tsv"): $(head -n3 "$T/out/capture/cgroup.tsv")"
fi
grep -qx "kubectl get -n voip-ns1 pod relay-1 -o jsonpath={.status.containerStatuses\[?(@.name==\"relay\")\].containerID}" "$T/calls" ||
  fail "the relay's container: $(grep '^kubectl' "$T/calls")"
# load1 moves little within seconds.
read -r load _ </proc/loadavg
awk -v l="$load" -F'\t' '{ d = $3 - l } d > 1 + l / 2 || -d > 1 + l / 2 { exit 1 }' "$T/out/host.tsv" ||
  fail "host.tsv's load1 is not near $load: $(cat "$T/out/host.tsv")"
g='port 25101 or port 25202 or ip[6:2] & 0x1fff != 0'
order=$(grep -e '^tcpdump' -e '^sipcase kind' -e '^evidence' "$T/calls" | sed 's/^sipcase kind.*/sipcase kind/' | paste -sd'|')
[[ $order == "tcpdump -i podman9 --immediate-mode -B 16384 -s 0 -U -w - udp and (host 10.89.0.221 or host 10.89.0.222 or (host 10.89.0.4 and ($g)))|tcpdump -i podman9 --immediate-mode -B 16384 -s 0 -U -w - udp and host 10.89.0.4 and ($g)|tcpdump -i eth0 --immediate-mode -B 16384 -s 0 -U -w - udp and (host 10.89.0.221 or host 10.89.0.222)|sipcase kind|tcpdump stopped|tcpdump stopped|tcpdump stopped|evidence" ]] ||
  fail "captures and kind: $order"
if ! grep -qx "podman inspect --format {{.State.Pid}} node-claim-relay-1" "$T/calls" || ! grep -qx "nsenter -t 4242 -n" "$T/calls" ||
  ! grep -q "^podman unshare sh -c .* $T/out/capture/relay.pid nsenter " "$T/calls"; then
  fail "the relay capture is not in the relay's node: $(cat "$T/calls")"
fi
# Each filter, read by the real tcpdump, takes from a capture of six
# packets only those of its own: SIP, RTP, NG and both fragments of an
# NG reply on the bridge, the NG alone on the NG capture, the UAs' on the relay's.
python3 - "$T/six.pcap" <<'PY'
import struct, sys
def udp(src, dst, sport, dport, frag=0):
    ip = lambda a: bytes(int(x) for x in a.split("."))
    u = struct.pack("!HHHH", sport, dport, 16, 0) + b"datadata"
    h = struct.pack("!BBHHHBBH4s4s", 0x45, 0, 20 + len(u), 1, frag, 64, 17, 0, ip(src), ip(dst))
    f = b"\x02" * 12 + b"\x08\x00" + h + u
    return struct.pack("<IIII", 0, 0, len(f), len(f)) + f
with open(sys.argv[1], "wb") as f:
    f.write(struct.pack("<IHHiIII", 0xa1b2c3d4, 2, 4, 0, 0, 65535, 1))
    for d in [("10.89.0.221", "10.89.0.4", 5060, 5060), ("10.89.0.2", "10.89.0.222", 30000, 4000),
              ("10.89.0.4", "10.89.0.2", 40000, 25101), ("10.89.0.4", "10.89.0.3", 53, 53),
              ("10.89.0.2", "10.89.0.4", 25101, 40000, 0x2000), ("10.89.0.2", "10.89.0.4", 0, 0, 2)]:
        f.write(udp(*d))
PY
mapfile -t filters < <(sed -n 's/^tcpdump .* -w - //p' "$T/calls")
want=(5 3 2)
for i in 0 1 2; do
  # tcpdump reads standard input, which AppArmor allows anywhere.
  n=$(tcpdump -nn -r - "${filters[i]}" <"$T/six.pcap" 2>/dev/null | wc -l)
  ((n == want[i])) || fail "filter ${filters[i]} takes $n of the six packets, want ${want[i]}"
done

for v in m19-refuse ng15-untracked ng15-node ng15-controller ng15-rtpengine ng15-gate; do
  drive "$v"
  if ((rc != 2)) || [[ -e $T/calls ]]; then fail "$v on kind: exit $rc, $(cat "$T/stderr")"; fi
done

drive ng13-refused T0_AGO=40
((rc == 0)) || fail "ng13: exit $rc: $(cat "$T/out/steps.txt")"
grep -qx "sipcase $kind -a $T/out/scripts/ua-a.json" "$T/calls" || fail "ng13: kind: $(cat "$T/calls")"
cmp -s "$T/scripts/ng13-refused-ua-a.json" "$T/out/scripts/ua-a.json" || fail "ng13: ua-a's script: $(cat "$T/out/scripts/ua-a.json")"
# A call step that ended 40 s ago leaves no time to wait.
[[ $(cut -d" " -f1 "$T/sleeps" | paste -sd" ") == "0.000 0.000 0.000" ]] || fail "ng13: slept $(paste -s "$T/sleeps"), want 0 0 0"
triggers "" ng13-reinvite-1 ng13-reinvite-1,ng13-reinvite-2 || fail "ng13: triggers before each sleep: $(paste -s "$T/sleeps")"
t=("$T/out/triggers"/*)
[[ ${t[*]##*/} == "ng13-bye ng13-reinvite-1 ng13-reinvite-2" ]] || fail "ng13: triggers ${t[*]##*/}"
if grep -q -e '^sipcase query' -e ngquery "$T/calls"; then fail "ng13: a query: $(cat "$T/calls")"; fi
grep -q " -env g0a-podman ng13 $T/out$" "$T/calls" || fail "ng13: judge: $(cat "$T/calls")"

drive m09 JUDGED="direction: holds"
((rc == 0)) || fail "m09: exit $rc: $(cat "$T/out/steps.txt")"
grep -qx "sipcase $kind -a $T/out/scripts/ua-a.json" "$T/calls" || fail "m09: kind: $(cat "$T/calls")"
cmp -s "$T/scripts/m09-ua-a.json" "$T/out/scripts/ua-a.json" || fail "m09: ua-a's script: $(cat "$T/out/scripts/ua-a.json")"
sleeps 10 20 30 40 50 || fail "m09: slept $(paste -s "$T/sleeps"), want ends at 10 20 30 40 50"
triggers "" m09-hold m09-hold,m09-resume m09-hold,m09-reinvite-1,m09-resume m09-hold,m09-reinvite-1,m09-reinvite-2,m09-resume ||
  fail "m09: triggers before each sleep: $(paste -s "$T/sleeps")"
# Each file that the script waits for is there at the end.
for f in $(jq -r '.[].file // empty' "$T/out/scripts/ua-a.json"); do
  [[ -e $T/out$f ]] || fail "m09: no $f"
done
if grep -q -e '^sipcase query' -e ngquery "$T/calls"; then fail "m09: a query: $(cat "$T/calls")"; fi
grep -q " -env g0a-podman m09 $T/out$" "$T/calls" || fail "m09: judge: $(cat "$T/calls")"
[[ $(cat "$T/out/verdict.txt") == "m09-direction: holds" ]] || fail "m09: verdict.txt: $(ls "$T/out")"
drive m09 JUDGE_EXIT=1 JUDGED="direction: void"
if ((rc != 1)) || [[ -e $T/out/verdict.txt ]]; then fail "m09 not judged: exit $rc, $(ls "$T/out")"; fi

# M08 places its four calls beside the bystander's, then queries all five.
drive m08
((rc == 0)) || fail "m08: exit $rc: $(cat "$T/out/steps.txt")"
grep -qx "g2_up 4 relays 1" "$T/calls" || fail "m08: not four UAs on relay-1 alone: $(cat "$T/calls")"
s=$T/out/scripts n="-network dravoip-g1-g2-sipcase -subnet 10.89.0.0/24 -kamailio 10.89.0.4 -sipua $T/out/bin/sipua -out $T/out"
diff <(grep -e '^sipcase kind' -e '^sipcase query' "$T/calls" | sed 's/ -relay .* -call / /; s/ podman exec.*//') - <<EOF || fail "m08: calls and queries"
sipcase kind $n -limit 6m -a $s/ua-a.json
sipcase kind $n/calls/ringing -a-ua ua-c -b-ua ua-d -a $s/m08-ringing-ua-a.json -b $s/m08-ring-ua-b.json
sipcase kind $n/calls/busy -a-ua ua-c -b-ua ua-d -a $s/m08-busy-ua-a.json -b $s/m08-busy-ua-b.json
sipcase kind $n/calls/early -a-ua ua-c -b-ua ua-d -a $s/m08-early-ua-a.json -b $s/m08-ring-ua-b.json
sipcase kind $n/calls/timeout -a-ua ua-c -b-ua ua-d -a $s/m08-timeout-ua-a.json -b $s/m08-timeout-ua-b.json
sipcase query -capture $T/out/capture/ng.pcap.part id-ringing -out $T/out
sipcase query -capture $T/out/capture/ng.pcap.part id-busy -out $T/out
sipcase query -capture $T/out/capture/ng.pcap.part id-early -out $T/out
sipcase query -capture $T/out/capture/ng.pcap.part id-timeout -out $T/out
sipcase query -capture $T/out/capture/ng.pcap.part call-1 -out $T/out
EOF
for f in ua-a.json m08-{ringing,busy,early,timeout}-ua-a.json m08-{ring,busy,timeout}-ua-b.json; do
  [[ -s $s/$f ]] || fail "m08: no script $f"
done
[[ $(cut -d' ' -f1 "$T/sleeps" | head -n 1) == 45 && $(wc -l <"$T/sleeps") == 2 ]] || fail "m08: slept $(paste -s "$T/sleeps"), want 45 before the queries"
awk 'NR == 2 { exit !($NF >= 124.99 && $NF < 125.9) }' "$T/sleeps" || fail "m08: the BYE is due at $(tail -n 1 "$T/sleeps"), want 125"
[[ -e $T/out/triggers/bystander-bye ]] || fail "m08: no trigger of the BYE"
if ! grep -qx "tcpdump -i lo --immediate-mode -B 16384 -s 0 -U -w - tcp port 26001" "$T/calls" || [[ ! -s $T/out/capture/backend.pcap || ! -s $T/out/capture/backend.pcap.stderr ]]; then
  fail "m08: the backend capture: $(grep '^tcpdump' "$T/calls")"
fi
grep -q "host 10.89.0.223 or host 10.89.0.224 or (host 10.89.0.4 and " "$T/calls" || fail "m08: ua-c and ua-d not captured: $(grep '^tcpdump' "$T/calls")"
grep -q " -env g0a-podman m08 $T/out$" "$T/calls" || fail "m08: judge: $(cat "$T/calls")"
drive m08 CALL_FAILS=busy
if ((rc != 1)) || ! grep -q "sipcase kind of busy exited with 1" "$T/out/steps.txt" || [[ $(grep -c '^sipcase query' "$T/calls") != 5 ]]; then
  fail "m08, a call that failed: exit $rc, $(cat "$T/out/steps.txt")"
fi
stops m08 timeout || fail "m08, a SIGTERM: $(cat "$T/calls")"

# M14 places its variant's call 5 s after the bystander's stood and queries
# the relay about the bystander's 10 s after its end. The gate's test build
# holds the offer of two variants.
while read -r v callee held waits; do
  drive "m14-$v"
  ((rc == 0)) || fail "m14-$v: exit $rc: $(cat "$T/out/steps.txt")"
  faults=" with faults"
  [[ $held == + ]] || faults=
  limit=3m
  [[ $v != cancel-in-offer ]] || limit=30s
  grep -qx "g2_up 4 relays 1$faults" "$T/calls" || fail "m14-$v: g2_up: $(grep '^g2_up' "$T/calls")"
  diff <(grep -e '^sipcase kind' -e '^sipcase query' "$T/calls" | sed 's/ -relay .* -call / /; s/ podman exec.*//') - <<EOF || fail "m14-$v: call and query"
sipcase kind $n -limit 6m -a $s/ua-a.json
sipcase kind $n/calls/$v -a-ua ua-c -b-ua ua-d -limit $limit -a $s/ua-c.json -b $s/ua-d.json
sipcase query -capture $T/out/capture/ng.pcap.part call-1 -out $T/out
EOF
  if ! cmp -s "$T/scripts/bystander-ua-a.json" "$s/ua-a.json" || ! cmp -s "$T/scripts/m14-$v-ua-a.json" "$s/ua-c.json" || ! cmp -s "$T/scripts/$callee-ua-b.json" "$s/ua-d.json"; then
    fail "m14-$v: scripts $(tail -n +1 "$s"/*)"
  fi
  # Every trigger that the scripts wait for is there at the end.
  for f in $(jq -r '.[].file // empty' "$s/ua-c.json"); do
    [[ -e $T/out/calls/$v$f ]] || fail "m14-$v: no $f"
  done
  [[ $(cut -d. -f1 <(cut -d' ' -f1 "$T/sleeps") | sed '1d; $d' | paste -sd,) == "$waits" ]] || fail "m14-$v: slept $(paste -s "$T/sleeps"), want $waits between the call's start and the BYE"
  awk 'NR == 1 { exit !($NF >= 4.99 && $NF < 5.9) }' "$T/sleeps" || fail "m14-$v: the call is due at $(head -n 1 "$T/sleeps"), want 5"
  awk 'END { exit !($NF >= 44.99 && $NF < 45.9) }' "$T/sleeps" || fail "m14-$v: the BYE is due at $(tail -n 1 "$T/sleeps"), want 45"
  [[ -e $T/out/triggers/bystander-bye ]] || fail "m14-$v: no trigger of the bystander's BYE"
  for c in "backend lo tcp port 26001" "gate any udp and host 10.89.0.2 and (port 25101 or ip[6:2] & 0x1fff != 0)"; do
    read -r f dev filter <<<"$c"
    if ! grep -qxF "tcpdump -i $dev --immediate-mode -B 16384 -s 0 -U -w - $filter" "$T/calls" || [[ ! -s $T/out/capture/$f.pcap ]] ||
      ! grep -qx "0 packets captured" "$T/out/capture/$f.pcap.stderr"; then
      fail "m14-$v: the $f capture: $(grep '^tcpdump' "$T/calls"), $(ls "$T/out/capture")"
    fi
  done
  # The gate is armed before the first call.
  armed=$(grep -n "printf %s '\[\"faults M14\"\]' >faults.json.tmp" "$T/calls" | cut -d: -f1) || true
  if [[ $held == - ]]; then
    if [[ -n $armed || -e $T/out/fault-hits.log ]]; then fail "m14-$v: the gate was armed: $(cat "$T/calls")"; fi
  elif [[ -z $armed ]] || ((armed > $(grep -n '^sipcase kind' "$T/calls" | head -n 1 | cut -d: -f1))) || [[ ! -s $T/out/fault-hits.log ]]; then
    fail "m14-$v: the gate was not armed before the calls: $(cat "$T/calls")"
  fi
  grep -q " -env g0a-podman m14 $T/out$" "$T/calls" || fail "m14-$v: judge: $(cat "$T/calls")"
done <<'EOF'
retransmit m14-answer + 9,10
cancel-in-offer m08-ring + 10
crossing-cancel-first m14-cross - 9,10
crossing-200-first m14-answer - 9,10
reinvite-cancel m14-reinvite-cancel - 4,14,10
EOF
# The judge says what a UA that failed means.
drive m14-cancel-in-offer CALL_FAILS=cancel-in-offer
if ((rc != 0)) || ! grep -q "sipcase kind of cancel-in-offer exited with 1" "$T/out/steps.txt" || [[ $(grep -c '^sipcase query' "$T/calls") != 1 ]]; then
  fail "m14, a call that failed: exit $rc, $(cat "$T/out/steps.txt")"
fi
stops m14-cancel-in-offer cancel-in-offer || fail "m14, a SIGTERM: $(cat "$T/calls")"

# M09's variants install the chart with codec changes on, and query the
# relay after each re-INVITE.
drive m09-change
((rc == 0)) || fail "m09-change: exit $rc: $(cat "$T/out/steps.txt")"
grep -qx "g2_up 2 --set kamailio.codecChange=true relays 1" "$T/calls" || fail "m09-change: the chart: $(cat "$T/calls")"
grep -qx "sipcase $kind -a $T/out/scripts/ua-a.json" "$T/calls" || fail "m09-change: kind: $(cat "$T/calls")"
sleeps 5 13 15 27 30 || fail "m09-change: slept $(paste -s "$T/sleeps"), want ends at 5 13 15 27 30"
[[ $(grep -c '^sipcase query' "$T/calls") == 2 ]] || fail "m09-change: queries: $(cat "$T/calls")"
drive m09-refused
((rc == 0)) || fail "m09-refused: exit $rc: $(cat "$T/out/steps.txt")"
grep -qx "sipcase $kind -a $T/out/scripts/ua-a.json -b $T/out/scripts/ua-b.json" "$T/calls" || fail "m09-refused: kind: $(cat "$T/calls")"
sleeps 5 13 14 16 18 20 22 25 28 30 || fail "m09-refused: slept $(paste -s "$T/sleeps"), want ends at 5 13 14 16 18 20 22 25 28 30"
[[ $(awk 'NR == 4 { print $2 }' "$T/sleeps") == m09-refused-refuse,m09-refused-reinvite-1 ]] || fail "m09-refused: triggers before each sleep: $(paste -s "$T/sleeps"), want the one to refuse before the fourth"
[[ $(grep -c '^sipcase query' "$T/calls") == 4 ]] || fail "m09-refused: queries: $(cat "$T/calls")"
grep -q " -env g0a-podman m09-refused $T/out$" "$T/calls" || fail "m09-refused: judge: $(cat "$T/calls")"

# M09's codec changes keep Kamailio's incarnation and its container's restarts
# from before and after the call. A failed read leaves no file, and the run goes on.
boots() {
  [[ $(jq -s -c 'map(.items[0].status.containerStatuses[0].restartCount)' "$T/out/"kamailio-pods-{before,after}.json) == "[0,$3]" ]] &&
    grep -q "value: $1$" "$T/out/kamailio-boot-before.txt" && grep -q "value: $2$" "$T/out/kamailio-boot-after.txt" &&
    [[ $(grep -o -e 'htable.get tok boot' -e '^sipcase kind' -e '^tcpdump stopped' "$T/calls" | uniq | paste -sd'|') == \
      "htable.get tok boot|sipcase kind|htable.get tok boot|tcpdump stopped" ]]
}
boots 1-a 1-a 0 || fail "m09-refused: incarnations: $(cat "$T/calls" "$T/out/"kamailio-{boot,pods}-*)"
drive m09-change BOOT_EXIT=1 PODS_EXIT=1
if ((rc != 0)) || compgen -G "$T/out/kamailio-boot-*.txt" >/dev/null || compgen -G "$T/out/kamailio-pods-*.json" >/dev/null ||
  [[ $(grep -c -e '^no incarnation of Kamailio' -e '^no Pod of Kamailio' "$T/out/steps.txt") != 4 ]]; then
  fail "m09-change, no incarnation: exit $rc, $(ls "$T/out"), $(cat "$T/out/steps.txt")"
fi

# m09-restart stops Kamailio's container between the re-INVITEs, and goes on
# once every set is in the new incarnation. What a run without that has says so.
drive m09-restart
((rc == 0)) || fail "m09-restart: exit $rc: $(cat "$T/out/steps.txt")"
grep -qx "g2_up 2 --set kamailio.codecChange=true relays 1" "$T/calls" || fail "m09-restart: the chart: $(cat "$T/calls")"
grep -qx "sipcase $kind -a $T/out/scripts/ua-a.json -b $T/out/scripts/ua-b.json" "$T/calls" || fail "m09-restart: kind: $(cat "$T/calls")"
[[ $(cut -d' ' -f1 "$T/sleeps" | grep -cx 2) == 2 ]] || fail "m09-restart: slept $(paste -s "$T/sleeps"), want three looks"
sed -i '/^2 /d' "$T/sleeps"
sleeps 5 13 14 15 82 85 90 || fail "m09-restart: slept $(paste -s "$T/sleeps"), want ends at 5 13 14 15 82 85 90"
[[ $(awk 'NR == 4 { print $2 }' "$T/sleeps") == m09-restart-refuse,m09-restart-reinvite-1 ]] || fail "m09-restart: triggers before each sleep: $(paste -s "$T/sleeps"), want the one to refuse before the fourth"
order=$(grep -o -e 'htable.dump res[fu]' -e 'podman exec cp-node sh -c crictl stop --timeout 10' -e '^sipcase query' "$T/calls" | paste -sd'|')
[[ $order == "sipcase query|htable.dump resf|htable.dump resu|podman exec cp-node sh -c crictl stop --timeout 10|sipcase query|htable.dump resf|htable.dump resu" ]] ||
  fail "m09-restart: order: $order"
jq -e '.before == "1-a" and .after == "2-b" and .from < .to' "$T/out/restart.json" >/dev/null || fail "m09-restart: restart.json: $(cat "$T/out/restart.json")"
boots 1-a 2-b 1 || fail "m09-restart: incarnations: $(cat "$T/calls" "$T/out/"kamailio-{boot,pods}-*)"
for f in kamailio-res{f,u}{-before,}.txt; do [[ -s $T/out/$f ]] || fail "m09-restart: no $f"; done
grep -q " -env g0a-podman m09-restart $T/out$" "$T/calls" || fail "m09-restart: judge: $(cat "$T/calls")"
for e in NOT_OPEN=Closed SETS='.items[].status.revision = 2' SETS='.items[].status.readBack = "Mismatched"' SETS='.items += [.items[0] | .status.readBack = "Mismatched"]' SETS='.items = []'; do
  drive m09-restart "$e"
  if ((rc != 0)) || ! jq -e '.before == "1-a" and .from and (has("after") or has("to") | not)' "$T/out/restart.json" >/dev/null ||
    ! grep -qx "Kamailio was not seen open again with every set" "$T/out/steps.txt" || [[ ! -e $T/out/triggers/m09-restart-bye ]]; then
    fail "m09-restart, $e: exit $rc, $(cat "$T/out/restart.json" "$T/out/steps.txt")"
  fi
done
drive m09-restart STOP_EXIT=1
if ((rc != 0)) || ! grep -qx "Kamailio's container was not stopped" "$T/out/steps.txt" || jq -e 'has("after")' "$T/out/restart.json" >/dev/null || [[ ! -e $T/out/triggers/m09-restart-bye ]]; then
  fail "m09-restart, no stop: exit $rc, $(cat "$T/out/steps.txt")"
fi

# M06's held call has a second one beside it, in the same row as its own.
drive m06-hold JUDGED="resume: holds"
((rc == 0)) || fail "m06-hold: exit $rc: $(cat "$T/out/steps.txt")"
grep -qx "g2_up 4 --set kamailio.hashTableTout=300 relays 1" "$T/calls" || fail "m06-hold: the chart: $(cat "$T/calls")"
sleeps 10 305 340 600 || fail "m06-hold: slept $(paste -s "$T/sleeps"), want ends at 10 305 340 600"
triggers "" m06-hold m06-hold m06-hold,m06-resume || fail "m06-hold: triggers before each sleep: $(paste -s "$T/sleeps")"
for f in $(jq -r '.[].file // empty' "$T/out/scripts/ua-a.json"); do
  [[ -e $T/out$f ]] || fail "m06-hold: no $f"
done
grep -qx "sipcase $n/second -a-ua ua-c -b-ua ua-d -a $s/second.json" <(sed 's/^sipcase kind/sipcase/' "$T/calls") || fail "m06-hold: the second call: $(cat "$T/calls")"
# The rows are those of M06Row's test and of call-1, the held call.
eval "$(sed -n '/^row() {/,/^}/p' "$here/siplib.sh")"
[[ "$(row a) $(row m06-held) $(row dra-voip-01@10.77.0.21)" == "6 2 161" ]] || fail "row: $(row a) $(row m06-held) $(row dra-voip-01@10.77.0.21)"
second=$(jq -r '.[0].callID' "$s/second.json")
[[ $second == m06-second-* && $(row "$second") == "$(row call-1)" ]] || fail "m06-hold: the second Call-ID is $second"
[[ $(cat "$T/out/total-before.txt" "$T/out/total-after.txt" | paste -sd' ') == "1 0" ]] || fail "m06-hold: the counts: $(cat "$T/out/total-"*)"
[[ -s $T/out/kamailio-pods.json && $(cat "$T/out/verdict.txt") == "m06-resume: holds" ]] || fail "m06-hold: $(ls "$T/out")"
[[ $(cat "$T/beside") == m06-hold ]] || fail "m06-hold: triggers at the second call: $(cat "$T/beside")"
drive m06-hold CALL_FAILS=second
if ((rc != 1)) || ! grep -q "sipcase kind of second exited with 1" "$T/out/steps.txt"; then
  fail "m06-hold, a second call that failed: exit $rc, $(cat "$T/out/steps.txt")"
fi
stops m06-hold second || fail "m06-hold, a SIGTERM: $(cat "$T/calls")"

drive m06-long JUDGED="media: holds"
((rc == 0)) || fail "m06-long: exit $rc: $(cat "$T/out/steps.txt")"
sleeps 3700 || fail "m06-long: slept $(paste -s "$T/sleeps"), want an end at 3700"
grep -qx "sipcase $n -limit 65m -a $s/ua-a.json" <(sed 's/^sipcase kind/sipcase/' "$T/calls") || fail "m06-long: kind: $(cat "$T/calls")"
[[ -e $T/out/triggers/m06-bye ]] || fail "m06-long: no trigger of the BYE"

# A failing judgment fails the run, but not that of the slow refusal,
# which is only recorded.
drive m13-refuse JUDGE_EXIT=1
((rc == 1)) || fail "m13-refuse judged failing: exit $rc"
drive m13-slow-refusal JUDGE_EXIT=1
((rc == 0)) || fail "m13-slow-refusal judged failing: exit $rc"
drive m13-slow-refusal JUDGE_EXIT=1 JUDGED="sip: void"
if ((rc != 1)) || [[ -e $T/out/verdict.txt ]]; then fail "m13-slow-refusal not judged: exit $rc, $(ls "$T/out")"; fi
# A failure is a judgment, whatever is void beside it.
drive m13-slow-refusal JUDGE_EXIT=1 JUDGED="ng: fail"
if ((rc != 0)) || [[ ! -e $T/out/verdict.txt ]]; then fail "m13-slow-refusal, a failure: exit $rc, $(ls "$T/out")"; fi
# A copy that failed leaves no journal.
drive m13-refuse JOURNAL_EXIT=1
if ((rc != 0)) || [[ -e $T/out/journals/relay-1.journal ]] || ! grep -qx "no journal of relay-1" "$T/out/steps.txt"; then
  fail "no journal: exit $rc, $(ls "$T/out/journals")"
fi

# A log that cannot be read fails the run, which is judged all the same.
drive m13-refuse NO_LOG=1
if ((rc != 1)) || [[ $(cat "$T/out/verdict.txt") != "m13-sip: holds" ]] || [[ $(grep -c '^evidence' "$T/calls") != 1 ]] ||
  [[ $(jq -r .kind "$T/out/"{relayepochs,blockquarantines}.json | paste -s) != relayepochs$'\t'blockquarantines ]] ||
  ! grep -q "the cluster's objects and logs were not all kept" "$T/out/steps.txt"; then
  fail "a log not kept: exit $rc, $(cat "$T/out/steps.txt")"
fi

# A sampler that stood still for 0.7 s is in steps.txt.
rm -f "$T/stalled"
drive m13-refuse STALL=1
read -r most from < <(sed -n 's/^the longest time between two rows of capture\/cgroup.tsv: \([0-9]*\) ms, want 100, from \([0-9T:.-]*Z\)$/\1 \2/p' "$T/out/steps.txt") || true
if ((rc != 0)) || [[ ! $most =~ ^[0-9]+$ ]] || ((most < 700 || most > 2000)) ||
  ! cut -f1 "$T/out/capture/cgroup.tsv" | grep -q "^$(date -d "${from%.*}Z" +%s)\.${from: -4:3}"; then
  fail "a sampler that stood still: exit $rc, $(cat "$T/out/steps.txt")"
fi

drive m13-refuse QUERY_EXIT=1
if ((rc != 0)) || ! grep -qx "the relay did not answer the query of call call-1; see $T/out/queries" "$T/out/steps.txt"; then
  fail "a failed query: exit $rc, $(cat "$T/out/steps.txt")"
fi

# A UA that did not meet a step fails the run, but not that of the slow
# refusal, which is only recorded.
drive m13-refuse KIND_EXIT=1
if ((rc != 1)) || ! grep -qE "^(fail )?sipcase kind exited with 1$" "$T/out/steps.txt"; then
  fail "kind exited with 1: exit $rc, $(cat "$T/out/steps.txt")"
fi
drive m13-slow-refusal KIND_EXIT=1
if ((rc != 0)) || ! grep -qx "sipcase kind exited with 1; see $T/out/kind.log" "$T/out/steps.txt"; then
  fail "kind exited with 1 in the slow refusal: exit $rc, $(cat "$T/out/steps.txt")"
fi

# A used OUT_DIR is refused before anything runs.
rm "$T/calls"
run_in "$T/out" m13-refuse
if ((rc != 1)) || [[ -e $T/calls ]] || ! grep -qx "fail $T/out holds an earlier run" "$T/out/steps.txt"; then
  fail "a used OUT_DIR: exit $rc, $(cat "$T/out/steps.txt")"
fi

echo dravoip-g1-g2-sipcase-ua-a >"$T/ps"
drive m13-refuse
rm "$T/ps"
((rc == 1)) || fail "a pjsua container left: exit $rc"
if grep -q '^sipcase kind' "$T/calls"; then fail "a pjsua container left: kind ran"; fi

# A cgroup that goes during the call ends its sampler, which leaves no
# cgroup.tsv and no row that lacks a column.
drive m13-refuse CGROUP_GONE=1
mv "$T/cg/gone" "$T/cg/node/kubelet.slice"
if ((rc != 0)) || [[ -e $T/out/capture/cgroup.tsv ]] || grep -q 'cgroup.tsv:' "$T/out/steps.txt" || [[ $(awk -F'\t' '{print NF}' "$T/out/capture/cgroup.tsv.part" | sort -u) != 15 ]]; then
  fail "a cgroup gone: exit $rc, $(ls "$T/out/capture"), $(awk -F'\t' '{print NF}' "$T/out/capture/cgroup.tsv.part" | sort | uniq -c)"
fi

# A sampler that got no row before the run ended says so.
mv "$T/cg/node/cpu.pressure" "$T/cg/pressure"
mkfifo "$T/cg/node/cpu.pressure"
drive m13-refuse
: <>"$T/cg/node/cpu.pressure" # ends the sampler's read
mv "$T/cg/pressure" "$T/cg/node/cpu.pressure"
if ((rc != 0)) || [[ $(wc -l <"$T/out/capture/cgroup.tsv") != 1 ]] || [[ $(grep 'cgroup.tsv' "$T/out/steps.txt") != "capture/cgroup.tsv has no rows" ]]; then
  fail "a sampler without a row: exit $rc, $(cat "$T/out/steps.txt")"
fi

# Without the cgroup of the relay's container the run stops before the
# call.
drive m13-refuse NO_CONTAINER=1
if ((rc != 1)) || ! grep -qx "fail the relay's container () has no cgroup under $T/cg/node" "$T/out/steps.txt" || grep -q '^sipcase kind' "$T/calls"; then
  fail "no container: exit $rc, $(cat "$T/out/steps.txt")"
fi

# A capture that never listens stops the run, and the trap stops it.
drive m13-refuse TCPDUMP_DEAF=1
((rc == 1)) || fail "a deaf capture: exit $rc"
if [[ $(grep -c -e '^tcpdump stopped' "$T/calls") != 1 ]] || ! grep -qx 'finish 1' "$T/calls"; then
  fail "a deaf capture: $(cat "$T/calls")"
fi
if grep -q '^sipcase kind' "$T/calls"; then fail "a deaf capture: kind ran"; fi

# A capture that ends before its first counts stops the run.
drive m13-refuse TCPDUMP_GONE=1
if ((rc != 1)) || ! grep -qx "fail no first counts of the bridge capture" "$T/out/steps.txt" || grep -q '^sipcase kind' "$T/calls"; then
  fail "a capture that ended: exit $rc, $(cat "$T/out/steps.txt")"
fi

# Without Kamailio's delete of ua-a's call in the NG capture the captures
# run 10 s more, then the run goes on.
drive m13-refuse NO_DELETE=1
if ((rc != 0)) || [[ $(grep -c '^0.5 ' "$T/sleeps") != 20 ]]; then
  fail "no delete: exit $rc, slept $(paste -s "$T/sleeps")"
fi

# A tcpdump that fails, or that SIGINT does not end, leaves no capture
# and fails the run, also of the slow refusal.
drive m13-slow-refusal TCPDUMP_EXIT=3
if ((rc != 1)) || [[ -e $T/out/capture/bridge.pcap || ! -e $T/out/capture/ng.pcap ]] ||
  ! grep -q "the bridge capture's tcpdump exited with 3" "$T/out/steps.txt"; then
  fail "a failed tcpdump: exit $rc, $(ls "$T/out/capture"), $(cat "$T/out/steps.txt")"
fi
drive m13-slow-refusal TCPDUMP_STUCK=1
if ((rc != 1)) || [[ -e $T/out/capture/ng.pcap || ! -e $T/out/capture/bridge.pcap ]] || kill -0 "$(cat "$T/pid")" 2>/dev/null ||
  ! grep -q "the ng capture's tcpdump exited with 137" "$T/out/steps.txt"; then
  fail "a stuck tcpdump: exit $rc, $(ls "$T/out/capture"), $(cat "$T/out/steps.txt")"
fi

# So does one that exits with 0 before the captures stop.
drive m13-refuse TCPDUMP_SHORT=1
if ((rc != 1)) || [[ -e $T/out/capture/bridge.pcap || ! -e $T/out/capture/bridge.pcap.part || ! -e $T/out/capture/ng.pcap ]] ||
  ! grep -q "the bridge capture's tcpdump exited with 0 before it was stopped" "$T/out/steps.txt"; then
  fail "a short capture: exit $rc, $(ls "$T/out/capture"), $(cat "$T/out/steps.txt")"
fi

# tcpdump takes an empty filter as every packet.
: >"$T/relay.json"
if f=$(SIPCASE_VARIANT=m14-retransmit out=$T bash -c 'source "$1"; gate_filter' _ "$here/siplib.sh"); then
  fail "gate_filter without a block: exit 0, $f"
fi

drive m13-refuse RT=docker
((rc == 1)) || fail "docker: exit $rc, want 1"
if [[ -e $T/calls ]]; then fail "docker: $(cat "$T/calls")"; fi

drive m13
((rc == 2)) || fail "variant m13: exit $rc, want 2"
if [[ -e $T/calls ]]; then fail "variant m13: $(cat "$T/calls")"; fi

if ((fails)); then exit 1; fi
echo "sipcase_test.sh: ok"
