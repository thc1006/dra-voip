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

# Usage: test/baselines/kubevoip_test.sh
#
# Runs test/baselines/kubevoip.sh in a copy of the repository whose hack
# scripts are fakes, with fake podman, docker, kubectl, curl, go and sleep
# on PATH, so no cluster or container is made. The copy's pinned sha256
# are those of the fakes' downloads. Each fake logs its arguments to
# $FAKE_LOG/<name> and to $FAKE_LOG/all. FAKE_FAIL=manifest and
# FAKE_FAIL=chart change a download, FAKE_FAIL=address has KubeVoIP
# advertise another address than its Service's, FAKE_FAIL=hostnetwork
# runs the replica on its node's network at the address KubeVoIP
# advertises, which its Service lacks, FAKE_FAIL=hostnetwork-address
# on another node's and FAKE_FAIL=hostnetwork-dual on a node whose
# first address is IPv6, FAKE_FAIL=pods gives the replica two Pods and FAKE_FAIL=gone a second one being deleted,
# FAKE_FAIL=tone has ua-b not hear ua-a and FAKE_FAIL=lost-X leaves out
# the line that begins with "ok X". Unless FAKE_FAIL is smoke-ok or pass,
# ua-a's two rtp legs fail, as on kind; FAKE_FAIL=direct also fails rtp no
# direct path and FAKE_FAIL=legs ua-b's legs. FAKE_FAIL=smoke and
# FAKE_FAIL=runjson leave out that file of g0run's and FAKE_FAIL=log fails
# the read of kube-proxy's log; with -empty the file is empty, with -cut
# its last line is cut, and with -tone a tone fails too.
# FAKE_FAIL=smoke-cut-direct cuts the line of a failed check,
# FAKE_FAIL=smoke-ok leaves out the failed checks, FAKE_FAIL=pass has g0run
# pass, FAKE_FAIL=log-kubelet and FAKE_FAIL=log-kubelet-open have
# kubelet's error for a log, and FAKE_FAIL=log-cut-pod cuts the first of two
# Pods' logs. FAKE_LINE is added to the end of smoke.txt. Set VERBOSE=1 to
# print passing checks too.

# The fakes' bodies are expanded when the fakes run.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
src=${here%/test/baselines}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
export FAKE_LOG=$tmp/log FAKE_FAIL='' FAKE_LINE=''
# The script reads these, and gate.sh sets DRAVOIP_DEMO_CLUSTER for kind jobs.
unset DRAVOIP_DEMO_CLUSTER CONTAINER_RUNTIME DEMO_KEEP

fake() { # DIR NAME BODY
  printf '#!/usr/bin/env bash\necho "$*" >>"$FAKE_LOG/%s"\necho "%s $*" >>"$FAKE_LOG/all"\n%s\n' \
    "${2##*/}" "${2##*/}" "$3" >"$1/$2"
  chmod +x "$1/$2"
}

manifest='  image: quay.io/metallb/controller:v0.16.2
  image: quay.io/metallb/speaker:v0.16.2'
sum() { local s; s=$(sha256sum <<<"$1"); echo "${s%% *}"; }

r=$tmp/root
mkdir -p "$r"/hack/{demo,kind,lab} "$r/test/baselines" "$r/bin/v4.3.3" "$tmp/bin" "$tmp/out"
cp "$src/hack/demo/demo.sh" "$r/hack/demo/"
cp "$src/hack/lab/previous-logs.sh" "$r/hack/lab/"
cp "$src/hack/keep.sh" "$r/hack/"
cp -r "$src/deployments" "$r/"
sed -e "s/^metallb_sha256=.*/metallb_sha256=$(sum "$manifest")/" -e "s/^kv_sha256=.*/kv_sha256=$(sum chart)/" \
  "$src/deployments/baselines/pins.sh" >"$r/deployments/baselines/pins.sh"
cp "$src/test/baselines/kubevoip.sh" "$r/test/baselines/"
fake "$r" hack/kind/cluster.sh '[[ $1 != create ]] || { mkdir -p "$3" && : >"$3/kubeconfig"; }'
fake "$r" hack/kind/build-node-image.sh 'mkdir -p "$1" && echo "{}" >"$1/node-image.json"'
fake "$r" hack/build-images.sh 'mkdir -p "${0%/hack/*}/_output/images"
for i; do echo "{\"imageID\": \"id1\"}" >"${0%/hack/*}/_output/images/$i.json"; done'
fake "$r" hack/fetch-helm.sh 'echo "${0%/hack/*}/bin"'
fake "$r/bin/v4.3.3" helm 'if [[ $1 == pull ]]; then
  c=chart
  [[ $FAKE_FAIL != chart ]] || c=other
  echo "$c" >"${*: -1}/kubevoip-0.6.8.tgz"
fi'

runtime='case "$1 $2" in
  "network inspect")
    if [[ ${0##*/} == docker ]]; then
      echo "[{\"IPAM\": {\"Config\": [{\"Subnet\": \"172.18.0.0/16\"}, {\"Subnet\": \"fc00:f853::/64\"}]}}]"
    else
      echo "[{\"subnets\": [{\"subnet\": \"fc00:f853::/64\"}, {\"subnet\": \"10.89.1.0/24\"}]}]"
    fi
    ;;
  "info --format") echo "[[Backing Filesystem extfs]]" ;;
  "image inspect") echo id1 ;;
  "exec n2") echo "{\"status\": {\"id\": \"sha256:i1\"}}" ;;
esac'
fake "$tmp/bin" podman "$runtime"
fake "$tmp/bin" docker "$runtime"
fake "$tmp/bin" curl 'm=$MANIFEST
[[ $FAKE_FAIL != manifest ]] || m=other
while (($#)); do [[ $1 != -o ]] || echo "$m" >"$2"; shift; done'
# Like g0run on KubeVoIP's relay, go fails the run whatever the tones.
fake "$tmp/bin" go 'while (($#)); do [[ $1 != -out ]] || out=$2; shift; done
mkdir -p "$out"
[[ $FAKE_FAIL != *-tone ]] || tone=$FAKE_FAIL
[[ $FAKE_FAIL != *-direct ]] || direct=$FAKE_FAIL
line() { if [[ $FAKE_FAIL == "$1" ]]; then echo "failed $2: x"; else echo "ok $2"; fi; }
{
  printf "%s\n" "ok run" "failed rtp ua-a to relay-1: x" "failed rtp relay-1 to ua-a: x"
  echo "ok ua-a tone"
  line "${tone:-tone}" "ua-b tone"
  line legs "rtp ua-b to relay-1"
  line legs "rtp relay-1 to ua-b"
  line "${direct:-direct}" "rtp no direct path"
  [[ -z $FAKE_LINE ]] || echo "$FAKE_LINE"
} >"$out/smoke.txt"
[[ $FAKE_FAIL == runjson* ]] || echo "{}" >"$out/run.json"
case $FAKE_FAIL in
  runjson-empty) : >"$out/run.json" ;;
  smoke) rm "$out/smoke.txt" ;;
  smoke-empty) : >"$out/smoke.txt" ;;
  lost-*) sed -i "/^ok ${FAKE_FAIL#lost-}/d" "$out/smoke.txt" ;;
  smoke-cut*) truncate -s -3 "$out/smoke.txt" ;;
  smoke-ok | pass) sed -i "/^failed /d" "$out/smoke.txt" ;;
esac
[[ $FAKE_FAIL != pass ]] || exit 0
exit 1'
fake "$tmp/bin" git 'echo c1'
fake "$tmp/bin" sleep ''
fake "$tmp/bin" lsmod 'printf "Module Size Used\nnf_tables 1 0\n"'
fake "$tmp/bin" kubectl 'ip=10.89.1.240 hn=false host=10.89.1.3
case $FAKE_FAIL in
  address) ip=10.89.1.241 ;;
  hostnetwork) ip=10.89.1.241 hn=true host=10.89.1.240 ;;
  hostnetwork-address) hn=true ;;
  hostnetwork-dual) ip=10.89.1.241 hn=true host=fc00:f853::3 ;;
esac
hostips="[{\"ip\": \"$host\"}]"
[[ $FAKE_FAIL != hostnetwork-dual ]] || hostips="[{\"ip\": \"$host\"}, {\"ip\": \"10.89.1.240\"}]"
pod="{\"metadata\": {\"name\": \"relay-rtpengine-0-x\", \"uid\": \"u1\"}, \"spec\": {\"nodeName\": \"n2\", \"hostNetwork\": $hn,
  \"containers\": [{\"name\": \"rtpengine\", \"image\": \"k:v1@sha256:d\", \"command\": [\"sh\", \"-ec\"], \"args\": [\"exec rtpengine\"]}]},
  \"status\": {\"podIP\": \"10.244.1.5\", \"hostIP\": \"$host\", \"hostIPs\": $hostips}}"
case "$3 $6" in
  "get mediarelay") echo "{\"status\": {\"relays\": [{\"replica\": 1}, {\"replica\": 0, \"service\": \"relay-rtpengine-0\",
    \"externalAddress\": \"10.89.1.240\", \"media\": {\"start\": 20000, \"end\": 20255}}]}}" ;;
  "get service") echo "{\"metadata\": {\"name\": \"$7\"}, \"spec\": {\"type\": \"LoadBalancer\", \"externalTrafficPolicy\": \"Cluster\",
    \"ports\": [{\"name\": \"rtp-20000\", \"port\": 20000}, {\"name\": \"control\", \"port\": 2223}]},
    \"status\": {\"loadBalancer\": {\"ingress\": [{\"ip\": \"$ip\"}]}}}" ;;
  "get pods")
    gone="{\"metadata\": {\"name\": \"relay-rtpengine-0-y\", \"deletionTimestamp\": \"2026-12-14T00:00:00Z\"}, \"spec\": {\"nodeName\": \"n3\"}}"
    case $FAKE_FAIL in
      pods) echo "{\"items\": [$pod, $pod]}" ;;
      gone) echo "{\"items\": [$gone, $pod]}" ;;
      *) echo "{\"items\": [$pod]}" ;;
    esac ;;
  "logs -l")
    case $FAKE_FAIL in
      log-empty) ;;
      log-cut) printf "I1225 kube-pr" ;;
      log-kubelet) echo "unable to retrieve container logs for containerd://c1" ;;
      log-kubelet-open) echo "failed to open log file \"/var/log/pods/a/0.log\": no such file" ;;
      log-cut-pod) echo "[pod/a/kube-proxy] I1225 kube-pr[pod/b/kube-proxy] I1225 kube-proxy" ;;
      *) echo "I1225 kube-proxy" ;;
    esac
    [[ $FAKE_FAIL != log && $FAKE_FAIL != log-tone ]] || exit 1 ;;
esac'

run() {
  rm -rf "$tmp/log" "$r/_output"
  [[ ${again:-} == 1 ]] || rm -rf "$tmp/out"
  mkdir "$tmp/log"
  rc=0
  PATH=$tmp/bin:$PATH MANIFEST=$manifest KIND_NODE_IMAGE_RECORD=$tmp/none/node-image.json \
    "$r/test/baselines/kubevoip.sh" "$tmp/out" >/dev/null 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name (rc=$rc)"
    printf '%s\n' "$err" | sed 's/^/    /'
  fi
}
logged() { grep -qF -- "$2" "$tmp/log/$1" 2>/dev/null; }
# before A B: a fake logged A before B.
before() {
  local a b
  a=$(grep -nF -- "$1" "$tmp/log/all" | head -n 1 | cut -d: -f1)
  b=$(grep -nF -- "$2" "$tmp/log/all" | head -n 1 | cut -d: -f1)
  [[ -n $a && -n $b ]] && ((a < b))
}

run
check "kubevoip passes on both tones though g0run fails the run" test "$rc" -eq 0
check "kubevoip takes its steps in order" test "$(cat "$tmp/out/steps.txt")" == "$(printf 'demo: %s\n' 'the node image' \
  "the call's images" 'the cluster' MetalLB KubeVoIP 'the call' 'done')"
check "kubevoip builds the G0a images whose records g0run checks" test "$(cat "$tmp/log/build-images.sh")" == "rtpengine pjsua"
check "kubevoip deletes its cluster" logged cluster.sh "delete dravoip-g1-kubevoip $tmp/out/cluster"
check "kubevoip pins MetalLB's images by digest" test "$(cat "$tmp/out/upstream/metallb-pinned.yaml")" == \
  "$(printf '  image: %s\n' quay.io/metallb/controller:v0.16.2@sha256:34a6f107f29c4fc6e9d084a7f3bdb781aae7b5ee2b534195a2775ab68c09c503 \
    quay.io/metallb/speaker:v0.16.2@sha256:01666518b091a6651d68891c802db84b2219495d7e0e41c2e61c46f9976be231)"
check "kubevoip applies the pinned MetalLB manifest" logged kubectl "apply -f $tmp/out/upstream/metallb-pinned.yaml"
check "kubevoip never applies MetalLB's manifest as downloaded" test "$(grep -c metallb-native.yaml "$tmp/log/kubectl")" -eq 0
check "kubevoip gives MetalLB .240 to .247 of the network" grep -qx -- '  - 10.89.1.240-10.89.1.247' "$tmp/out/upstream/l2.yaml"
check "kubevoip adds the pool once MetalLB runs" before "rollout status daemonset/speaker" "apply -f $tmp/out/upstream/l2.yaml"
check "kubevoip installs the chart it checked" logged helm \
  "install kubevoip $tmp/out/upstream/kubevoip-0.6.8.tgz --kubeconfig $tmp/out/cluster/kubeconfig --namespace kubevoip"
check "kubevoip installs the operator image of its values" logged helm "-f $r/deployments/baselines/kubevoip/values.yaml"
check "kubevoip applies the relay after the chart" before "install kubevoip" "apply -n kubevoip -f $r/deployments/baselines/kubevoip/relay.yaml"
check "kubevoip waits for the relay before the call" before "wait -n kubevoip --for=condition=Ready mediarelay/relay" "run ./test/media/cmd/g0run"
check "kubevoip calls through replica 0 at its Service's address" logged go \
  "run ./test/media/cmd/g0run m01 -out $tmp/out/call -network dravoip-g1-kubevoip -subnet 10.89.1.0/24 -relay 10.89.1.240 -relay-ng-port 2223 -relay-media 20000-20255 -relay-image sha256:i1=k:v1@sha256:d"
check "kubevoip keeps kube-proxy's log after the call" before "run ./test/media/cmd/g0run" "logs -n kube-system -l k8s-app=kube-proxy"
check "kubevoip saves kube-proxy's log" grep -qx "I1225 kube-proxy" "$tmp/out/call-kube-proxy.log"
check "kubevoip records the replica's argv" logged go '-relay-argv ["sh","-ec","exec rtpengine"]'
check "kubevoip adds no offer flag for KubeVoIP 0.6.8" test "$(grep -c -- -offer-flag "$tmp/log/go")" -eq 0

# samehost.sh calls it after a call through relay-1, which leaves flags.
rm -rf "$tmp/log" "$tmp/out/call"
mkdir "$tmp/log"
PATH=$tmp/bin:$PATH bash -c '. "$1" "$2" && subnet=10.89.1.0/24 flags=(-relay 10.89.1.9) && kubevoip_call "$2/call"' \
  kubevoip "$r/test/baselines/kubevoip.sh" "$tmp/out" >/dev/null 2>"$tmp/err" && rc=0 || rc=$?
err=$(<"$tmp/err")
check "kubevoip_call takes replica 0's flags, not those a caller left" logged go "-relay 10.89.1.240 "
check "kubevoip records the replica" test "$(jq -c '[.relay.replica, .service.ports, .pod.node, .pod.hostNetwork, .imageID]' "$tmp/out/kubevoip.json")" \
  == '[0,2,"n2",false,"sha256:i1"]'

# A KubeVoIP after 0.6.8, as sort -V orders versions.
rm -rf "$tmp/log" "$tmp/out/call"
mkdir "$tmp/log"
PATH=$tmp/bin:$PATH bash -c '. "$1" "$2" && subnet=10.89.1.0/24 kv_version=0.6.10 && kubevoip_call "$2/call"' \
  kubevoip "$r/test/baselines/kubevoip.sh" "$tmp/out" >/dev/null 2>"$tmp/err" && rc=0 || rc=$?
err=$(<"$tmp/err")
check "kubevoip offers direction=external twice for a KubeVoIP after 0.6.8" logged go \
  '-relay-argv ["sh","-ec","exec rtpengine"] -offer-flag direction=external -offer-flag direction=external'

again=1 run
check "kubevoip refuses a call directory that a run left" test "$rc" -ne 0
check "kubevoip names the call directory that exists" grep -qF "demo: $tmp/out/call exists" "$tmp/err"

FAKE_FAIL=pass run
check "kubevoip passes when g0run passes" test "$rc" -eq 0
FAKE_FAIL=tone run
check "kubevoip fails when a UA did not hear its peer" test "$rc" -ne 0
check "kubevoip points to the call's checks" grep -qF "see $tmp/out/call/smoke.txt" "$tmp/err"
FAKE_FAIL=direct run
check "kubevoip fails on a failed check other than one UA's legs" test "$rc" -ne 0
FAKE_FAIL=legs run
check "kubevoip fails when the legs of both UAs failed" test "$rc" -ne 0
check "kubevoip does not call a failed check void" test "$(grep -c void "$tmp/err")" -eq 0
# Lost files are void, not a failed call; both exit with 1.
for f in smoke:smoke.txt smoke-empty:smoke.txt runjson:run.json runjson-empty:run.json; do
  FAKE_FAIL=${f%:*} run
  check "kubevoip exits with 1 for ${f%:*}" test "$rc" -eq 1
  check "kubevoip says that ${f%:*} is void" grep -qxF "demo: void: g0run exited 1 and left no $tmp/out/call/${f#*:}" "$tmp/err"
done
smoke=$tmp/out/call/smoke.txt
for row in "smoke-cut:$smoke ends inside a line" "smoke-cut-direct:$smoke ends inside a line" \
  "smoke-ok:g0run exited 1 and $smoke has no failed check" "lost-run:$smoke has no ok line for run" \
  "lost-ua-a:$smoke has no ok line for ua-a tone" "lost-ua-b:$smoke has no ok line for ua-b tone"; do
  f=${row%%:*}
  FAKE_FAIL=$f run
  check "kubevoip exits with 1 for $f" test "$rc" -eq 1
  check "kubevoip says that $f is void" grep -qxF "demo: void: ${row#*:}" "$tmp/err"
done
for f in log log-empty log-cut log-kubelet log-kubelet-open log-cut-pod; do
  FAKE_FAIL=$f run
  check "kubevoip exits with 1 for $f" test "$rc" -eq 1
  check "kubevoip says that $f is void" grep -qxF "demo: void: kube-proxy's log is empty or cut, or could not be read" "$tmp/err"
  check "kubevoip keeps no kube-proxy log for $f" test ! -e "$tmp/out/call-kube-proxy.log"
done
for f in runjson-tone log-tone smoke-cut-tone; do
  FAKE_FAIL=$f run
  check "kubevoip exits with 1 for $f" test "$rc" -eq 1
  check "kubevoip reports the failed call for $f" grep -qF "checks failed beyond one UA's rtp legs" "$tmp/err"
  check "kubevoip does not call $f void" test "$(grep -c 'demo: void' "$tmp/err")" -eq 0
done
check "kubevoip names the cut smoke.txt beside a failed check" grep -qxF "demo: $smoke ends inside a line" "$tmp/err"
for line in "run: x" "capture drops: tcpdump printed no kernel drop count" "capture read: x" "link-stats: x" "rtp link type: x" \
  "rtp no direct path: not judged (void: the capture dropped 16 packets)" "sip no stray message: not judged (void: x)" \
  "rtp ua-b to relay-1: capture not read: x"; do
  FAKE_LINE="failed $line" run
  check "kubevoip exits with 1 for $line" test "$rc" -eq 1
  check "kubevoip says that the call is void for $line" grep -qxF "demo: void: the call's evidence cannot be used: $line" "$tmp/err"
  FAKE_FAIL=tone FAKE_LINE="failed $line" run
  check "kubevoip reports a failed tone beside $line" grep -qF "checks failed beyond one UA's rtp legs" "$tmp/err"
  check "kubevoip names $line beside a failed tone" grep -qxF "demo: the call's evidence cannot be used: $line" "$tmp/err"
done
FAKE_LINE=$'failed link-stats: x\nfailed run: x' run
check "kubevoip names the first of two checks that void the call" grep -qxF "demo: void: the call's evidence cannot be used: link-stats: x" "$tmp/err"
FAKE_FAIL=lost-run FAKE_LINE="failed run: x" run
check "kubevoip names a failed run, not its missing ok line" grep -qxF "demo: void: the call's evidence cannot be used: run: x" "$tmp/err"
FAKE_FAIL=smoke-cut FAKE_LINE="failed run: cut" run
check "kubevoip does not read a check whose line is cut" grep -qxF "demo: void: $smoke ends inside a line" "$tmp/err"
FAKE_FAIL=runjson-tone run
check "kubevoip names the lost run.json beside a failed check" grep -qxF "demo: g0run exited 1 and left no $tmp/out/call/run.json" "$tmp/err"

CONTAINER_RUNTIME=docker run
check "kubevoip on docker takes its pool from docker's network" grep -qx -- '  - 172.18.0.240-172.18.0.247' "$tmp/out/upstream/l2.yaml"

for f in manifest chart; do
  FAKE_FAIL=$f run
  check "kubevoip stops on a $f of another sha256" test "$rc" -ne 0
  check "kubevoip makes no call after a $f of another sha256" test ! -e "$tmp/log/go"
done
check "kubevoip installs no chart of another sha256" test "$(grep -c install "$tmp/log/helm")" -eq 0
FAKE_FAIL=manifest run
check "kubevoip applies no manifest of another sha256" test ! -e "$tmp/log/kubectl"

FAKE_FAIL=address run
check "kubevoip stops when KubeVoIP advertises another address" test "$rc" -ne 0
check "kubevoip says which address KubeVoIP advertises" grep -qF "advertises 10.89.1.240, not its Service's address" "$tmp/err"
check "kubevoip makes no call to an address its Service lacks" test ! -e "$tmp/log/go"
check "kubevoip deletes its cluster after a failure" logged cluster.sh "delete dravoip-g1-kubevoip"

FAKE_FAIL=hostnetwork run
check "kubevoip calls a replica on its node's network at its node's address" logged go "-relay 10.89.1.240 "
check "kubevoip records the replica's node address" test "$(jq -c '[.pod.hostNetwork, .pod.hostIP]' "$tmp/out/kubevoip.json")" == '[true,"10.89.1.240"]'
FAKE_FAIL=hostnetwork-address run
check "kubevoip stops when a replica on its node's network advertises another address" grep -qF \
  "advertises 10.89.1.240, not its node's address" "$tmp/err"
check "kubevoip makes no call to an address the replica's node lacks" test ! -e "$tmp/log/go"
FAKE_FAIL=hostnetwork-dual run
check "kubevoip calls a replica at its node's second address" logged go "-relay 10.89.1.240 "

FAKE_FAIL=pods run
check "kubevoip stops when the replica has two Pods" test "$rc" -ne 0
check "kubevoip makes no call through one of two Pods" test ! -e "$tmp/log/go"
FAKE_FAIL=gone run
check "kubevoip calls through the live Pod beside one being deleted" logged go "-relay-image sha256:i1"

# samehost.sh's HostNetwork mode installs KubeVoIP without MetalLB.
rm -rf "$tmp/log" "$tmp/out"
mkdir "$tmp/log"
PATH=$tmp/bin:$PATH bash -c '. "$1" "$2" && helm=$3 && kubevoip' kubevoip "$r/test/baselines/kubevoip.sh" "$tmp/out" \
  "$r/bin/v4.3.3/helm" >/dev/null 2>"$tmp/err" && rc=0 || rc=$?
err=$(<"$tmp/err")
check "kubevoip installs KubeVoIP without MetalLB" logged helm "install kubevoip $tmp/out/upstream/kubevoip-0.6.8.tgz"

if ((fails)); then
  echo "kubevoip_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "kubevoip_test: $passes checks passed"
