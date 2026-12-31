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

# Usage: hack/demo/demo_test.sh
#
# Runs hack/demo/demo.sh in a copy of the repository whose hack scripts are
# fakes, with fake podman, docker, kubectl and go on PATH and a sleep that
# moves the clock on, so no cluster or container is made. Each fake logs its
# arguments to $FAKE_LOG/<name>. CONTAINER_RUNTIME=docker runs the demo with
# docker.
# FAKE_FAIL=ready keeps the relay from being Ready, FAKE_FAIL=unallocated
# leaves its claim without a device, FAKE_FAIL=silent has it carry no media,
# FAKE_FAIL=undrained keeps its RelayEpoch from Ended, FAKE_FAIL=gone keeps it
# from going away, FAKE_FAIL=verdict fails the judge of the run,
# FAKE_FAIL=call fails the call, FAKE_FAIL=relay2 puts relay-2 on the first
# worker, FAKE_FAIL=placed gives relay-3 a node while it waits,
# FAKE_FAIL=reason gives it another reason to wait, FAKE_FAIL=allocated
# allocates its claim while it waits, FAKE_FAIL=node3 and FAKE_FAIL=device3
# start it on another worker or device, FAKE_FAIL=early prepares relay-3's
# claim before its block is Available, FAKE_FAIL=nocool makes the block
# Available from another state than Cooling, FAKE_FAIL=recreated shows relay-1
# again after it is gone, FAKE_FAIL=kamailio and FAKE_FAIL=postgres remove
# that image, FAKE_FAIL=exists has cluster.sh refuse to create the cluster,
# FAKE_FAIL=modules loads a kernel module, FAKE_FAIL=rdma loads only an Azure
# VM's RDMA modules, FAKE_FAIL=snapshotter gives docker the containerd image
# store and FAKE_FAIL=info fails docker info. $FAKE_LOG/all logs every fake's
# calls in order. Set VERBOSE=1 to print passing checks too.

# The fakes' bodies are expanded when the fakes run.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/../lib/selftest.sh"
rc=0 err=
export FAKE_LOG=$tmp/log FAKE_FAIL=''

kamailio=ghcr.io/kamailio/kamailio-ci:6.1.6@sha256:aa postgres=docker.io/library/postgres:17@sha256:bb

# repo: a repository with every piece of the demo, as fakes.
repo() {
  rm -rf "$tmp/root" "$tmp/out"
  r=$tmp/root
  mkdir -p "$r"/hack/{demo,kind,lab} "$r/test/e2e/g2" "$r/deployments/helm/dra-voip" "$r/bin" "$tmp/out"
  cp "$hack/demo.sh" "$r/hack/demo/"
  cp "$hack/../lab/previous-logs.sh" "$r/hack/lab/"
  cp "$hack/../keep.sh" "$r/hack/"
  cp "$hack/../../test/e2e/g2/lib.sh" "$r/test/e2e/g2/"
  printf 'images:\n  kamailio: %s\n  postgres: %s\n' "$kamailio" "$postgres" >"$r/deployments/helm/dra-voip/values.yaml"
  fake "$r" hack/kind/cluster.sh 'case $1 in
  create) [[ $FAKE_FAIL != exists ]] && mkdir -p "$3" && : >"$3/kubeconfig" ;;
  load) for i in "${@:3}"; do echo "$i@sha256:d"; done ;;
esac'
  fake "$r" hack/kind/build-node-image.sh 'mkdir -p "$1" && echo "{}" >"$1/node-image.json"'
  fake "$r" hack/build-images.sh 'mkdir -p "${0%/hack/*}/_output/images"
for i; do
  echo "{\"image\": \"localhost/dra-voip/$i:t\", \"imageID\": \"id1\", \"upstream\": {\"commit\": \"c1\"}}" >"${0%/hack/*}/_output/images/$i.json"
done'
  fake "$r" hack/kind/nft.sh ''
  fake "$r" hack/fetch-helm.sh 'echo "${0%/hack/*}/bin"'
  mkdir -p "$r/bin/v4.3.3"
  fake "$r/bin/v4.3.3" helm ''
}

mkdir -p "$tmp/bin"
# docker differs from podman only in its network's JSON.
runtime='c=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-demo}
case "$1 $2" in
  "network inspect")
    if [[ ${0##*/} == docker ]]; then
      echo "[{\"IPAM\": {\"Config\": [{\"Subnet\": \"172.18.0.0/16\"}, {\"Subnet\": \"fc00:f853::/64\"}]}}]"
    else
      echo "[{\"subnets\": [{\"subnet\": \"fc00:f853::/64\"}, {\"subnet\": \"10.89.1.0/24\"}]}]"
    fi
    ;;
  "info --format")
    [[ $FAKE_FAIL != info ]] || exit 1
    if [[ $FAKE_FAIL == snapshotter ]]; then echo "[[driver-type io.containerd.snapshotter.v1]]"; else echo "[[Backing Filesystem extfs]]"; fi
    ;;
  "image inspect") [[ -z $FAKE_FAIL || ${*: -1} != */"$FAKE_FAIL"[:-]* ]] && echo id1 ;;
  "exec $c-worker") echo "journal $4" ;;
  inspect*)
    case ${*: -1} in
      *-control-plane) echo 10.89.1.2 ;;
      *worker2) echo 10.89.1.4 ;;
      *) echo 10.89.1.3 ;;
    esac
    ;;
esac'
fake "$tmp/bin" podman "$runtime"
fake "$tmp/bin" docker "$runtime"
fake "$tmp/bin" go 'case "$2 $3" in
  "./test/e2e/g2/cmd/path call") [[ $FAKE_FAIL != call ]] || exit 1 ;;
  "./test/e2e/g2/cmd/path judge") if [[ $FAKE_FAIL == verdict ]]; then echo "demo: FAIL"; exit 1; else echo "demo: PASS"; fi ;;
  "./test/e2e/g2/cmd/path ualist") echo "1 10.89.1.221 32 5060" ;;
  *manifests*) printf -- "---\nkind: EndpointOwnership\n" ;;
esac'
# HEAD is c1; FAKE_DIRTY=1 gives the tree uncommitted changes.
fake "$tmp/bin" git '[[ $3 != diff ]] || exit "${FAKE_DIRTY:-0}"
echo c1'
# demo.sh's sleep moves its clock on, so a wait that times out does not spin
# until then.
echo 'sleep() { SECONDS=$((SECONDS + $1)); }' >"$tmp/clock"
# The second lsmod finds nf_conntrack and two names like RDMA modules' under
# FAKE_FAIL=modules. Under FAKE_FAIL=rdma one of an Azure VM's RDMA modules
# goes before it and two come.
fake "$tmp/bin" lsmod 'printf "Module Size Used\nnf_tables 1 0\n"
if (($(wc -l <"$FAKE_LOG/lsmod") < 2)); then
  [[ $FAKE_FAIL != rdma ]] || echo "ib_core 1 0"
  exit 0
fi
case $FAKE_FAIL in
  modules) printf "nf_conntrack 1 0\nib_core_x 1 0\nx_mana_ib 1 0\n" ;;
  rdma) printf "ib_uverbs 1 0\nmana_ib 1 0\n" ;;
esac'
fake "$tmp/bin" kubectl 'c=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-demo}
case "$3 $4" in
  "get node") if [[ $5 == *worker2 ]]; then echo uuid-2; else echo uuid-1; fi ;;
  "get resourceslices") echo "{\"items\": [{\"spec\": {\"driver\": \"dra.voip\", \"nodeName\": \"$c-worker\"}},
    {\"spec\": {\"driver\": \"dra.voip\", \"nodeName\": \"$c-worker2\"}}]}" ;;
  "get controlterm") echo "{\"spec\": {\"term\": 1}, \"status\": {\"fenceAck\": {\"term\": 1}, \"admission\": \"Open\"}}" ;;
  "get setauthorities") echo "{\"items\": [{\"metadata\": {\"name\": \"s1\", \"creationTimestamp\": \"2026-01-01T00:00:00Z\"},
    \"spec\": {\"claimUID\": \"u-relay-1-endpoint-x\", \"candidate\": true, \"revision\": 1},
    \"status\": {\"revision\": 1, \"readBack\": \"Matched\", \"time\": \"2026-01-01T00:00:01Z\"}}]}" ;;
  "get relayepochs")
    phase=Registrable
    if [[ -e $FAKE_LOG/drain.json && $FAKE_FAIL != undrained ]]; then phase=Ended; fi
    echo "{\"items\": [{\"spec\": {\"claimUID\": \"u-relay-1-endpoint-x\"}, \"status\": {\"node\": {\"phase\": \"$phase\"}}}]}" ;;
  "auth whoami") echo admin ;;
  # The RelayDrain comes on stdin.
  "create -f") [[ $5 != - ]] || cat >"$FAKE_LOG/drain.json" ;;
  "wait -n")
    case "$FAKE_FAIL $*" in
      "ready "*" --for=condition=Ready pod/relay-1 "* | "gone "*" --for=delete pod/relay-1 "*) exit 1 ;;
    esac
    ;;
  "get -n")
    if [[ $* == *"pod relay-1 -o jsonpath={.metadata.uid}" ]]; then
      echo p-1
    elif [[ $* == *"pod relay-2 -o jsonpath={.spec.nodeName}" ]]; then
      if [[ $FAKE_FAIL == relay2 ]]; then echo $c-worker; else echo $c-worker2; fi
    elif [[ $* == *"pod relay-3 -o jsonpath={.spec.nodeName}" ]]; then
      if [[ $FAKE_FAIL == node3 ]]; then echo $c-worker2; else echo $c-worker; fi
    elif [[ $* == *" -o jsonpath={.status.resourceClaimStatuses[0].resourceClaimName}" ]]; then
      echo "$7-endpoint-x"
    elif [[ $* == *"resourceclaim -o json relay-"* ]]; then
      # relay-3 gets relay-1 block once relay-1 is drained.
      if [[ $* == *relay-1* && $FAKE_FAIL == unallocated ]]; then echo "{\"status\": {}}"; exit; fi
      if [[ $* == *relay-3* && $FAKE_FAIL != allocated && ! -e $FAKE_LOG/drain.json ]]; then
        echo "{\"status\": {}}"
        exit
      fi
      d=d1
      if [[ $* == *relay-3* && $FAKE_FAIL == device3 ]]; then d=d2; fi
      echo "{\"metadata\": {\"uid\": \"u-${*: -1}\"}, \"status\": {\"allocation\": {\"devices\": {\"results\": [{\"device\": \"$d\"}]}}}}"
    elif [[ $* == *"pod relay-3 -o json" ]]; then
      if [[ $FAKE_FAIL == placed ]]; then echo "{\"spec\": {\"nodeName\": \"$c-worker\"}}"; exit; fi
      why="1 node(s) had untolerated taint(s), 2 cannot allocate all claims."
      if [[ $FAKE_FAIL == reason ]]; then why="3 Insufficient cpu."; fi
      echo "{\"spec\": {}, \"status\": {\"conditions\": [{\"type\": \"PodScheduled\", \"reason\": \"Unschedulable\",
        \"message\": \"0/3 nodes are available: $why\"}]}}"
    elif [[ $* == *"pod relay-1 --ignore-not-found -o name" ]]; then
      if [[ $FAKE_FAIL == recreated ]]; then echo pod/relay-1; fi
    elif [[ $* == *"configmap voip-relays-ledger -o json" ]]; then
      echo "{\"data\": {\"ledger_initialized\": \"l-$5\", \"relay-1\": \"p-1\"}}"
    fi
    ;;
  "logs -n")
    case "$5 $6" in
      "kamailio psql") echo "Connection refused"; exit ;;
      kamailio*) echo "$8 log"; exit ;;
      "dra-voip-system deploy/"*) echo "controller log"; exit ;;
      voip-ns*)
        echo "$6 log"
        [[ $6 != relay-1 || $FAKE_FAIL == silent ]] || echo "Confirmed peer address"
        exit
        ;;
    esac
    # FAKE_FAIL=early prepares relay-3 claim before its block is Available.
    free=2 prep=3 from=Cooling
    if [[ $FAKE_FAIL == early ]]; then free=3 prep=2; fi
    if [[ $FAKE_FAIL == nocool ]]; then from=Quarantined; fi
    printf "%s\n" started "dravoip-event {\"seq\": 1, \"kind\": \"prepare\"}" \
      "dravoip-event {\"seq\": $free, \"kind\": \"block-state\", \"data\": {\"block\": \"d1\", \"from\": \"$from\", \"to\": \"Available\"}}" \
      "dravoip-event {\"seq\": $prep, \"kind\": \"prepare-result\", \"data\": {\"claim\": \"u-relay-3-endpoint-x\", \"cdiID\": \"c\"}}" ;;
  "get pods")
    if [[ $5 == -n && $6 == kamailio ]]; then
      echo $c-control-plane
    elif [[ $* == *" -l app.kubernetes.io/name=dra-voip-node "* ]]; then
      printf "%s\n" "node-a $c-worker" "node-b $c-worker2"
    fi
    ;;
  "get pod") echo "{\"metadata\": {\"name\": \"$7\"}}" ;;
  "get endpointownerships") echo "{\"items\": [{\"spec\": {\"blocks\": [{\"name\": \"d2\"},
    {\"name\": \"d1\", \"mediaFirst\": 2722, \"mediaLast\": 3141, \"gateIngress\": {\"port\": 16997}}]}}]}" ;;
  # Each read is newer than the one before: the RelayEpoch is e<reads>.
  "get endpointownerships,relayepochs,resourceslices")
    n=$(grep -c "get endpointownerships,relayepochs" "$FAKE_LOG/kubectl")
    echo "{\"kind\": \"List\", \"items\": [{\"kind\": \"EndpointOwnership\", \"metadata\": {\"name\": \"demo.10.89.1.3\"},
      \"spec\": {\"blocks\": [{\"name\": \"d2\"}, {\"name\": \"d1\", \"mediaFirst\": 2722, \"mediaLast\": 3141, \"gateIngress\": {\"port\": 16997}}]}},
      {\"kind\": \"RelayEpoch\", \"metadata\": {\"name\": \"e$n\"}},
      {\"kind\": \"ResourceSlice\", \"spec\": {\"devices\": [{\"name\": \"d1\", \"taints\": [{}]}, {\"name\": \"d2\"}]}}]}" ;;
esac'

run() { # ARGS...
  rm -rf "$tmp/log"
  mkdir "$tmp/log"
  rc=0
  PATH=$tmp/bin:$PATH BASH_ENV=$tmp/clock "$r/hack/demo/demo.sh" "$@" >/dev/null 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
# detail: what check prints under a fail.
detail() { echo "rc=$rc"; printf '%s\n' "$err"; }
has() { grep -qF -- "$1" <<<"$err"; }
steps() { [[ $(cat "$tmp/out/steps.txt") == "$1" ]]; }
repo
KIND_NODE_IMAGE_RECORD=$tmp/none/node-image.json run "$tmp/out"
check "demo succeeds" test "$rc" -eq 0
check "demo with podman runs no docker" test ! -e "$tmp/log/docker"
check "demo takes its steps in order" steps "$(printf 'demo: %s\n' 'the node image' "the call's images" 'the cluster' 'the images' \
  "the demo's manifests" 'the nft rules' 'the Kamailio images' 'the chart' 'Kamailio and its executor' \
  'PostgreSQL refuses a psql from another hostNetwork Pod on its node' 'the sets, then the blocks' 'the last of 1 sets read back after 1 s' \
  'the relays' 'the call' 'the second relay' 'relay-3 waits' 'the drain of relay-1' 'relay-3 takes the freed block' 'the summary' 'the verdict' 'done')"
check "demo builds a missing node image" logged build-node-image.sh "$tmp/none"
check "demo builds the call's images without a record in one run before the cluster" before "build-images.sh rtpengine pjsua" "cluster.sh create"
check "demo builds the Go images in one run" logged build-images.sh "dra-voip-node voip-controller voip-relay"
check "demo creates and deletes its own cluster" logged cluster.sh "delete dravoip-g1-demo $tmp/out/cluster"
check "demo loads the three images and RTPengine" logged cluster.sh \
  "load dravoip-g1-demo localhost/dra-voip/dra-voip-node:t localhost/dra-voip/voip-controller:t localhost/dra-voip/voip-relay:t localhost/dra-voip/rtpengine:mr26.0.1.33"
check "demo makes the manifests for both workers" logged go \
  "run ./hack/demo/manifests -seed 0 -blocks 1 -node dravoip-g1-demo-worker,dravoip-g1-demo-worker2 -ip 10.89.1.3,10.89.1.4 -machine-uuid uuid-1,uuid-2"
for n in worker worker2; do
  check "demo installs the nft rules of $n from the manifests" logged nft.sh "dravoip-g1-demo-$n $tmp/out/manifests.yaml"
done
check "demo installs the chart in its namespace" logged helm "install dra-voip $r/deployments/helm/dra-voip --kubeconfig $tmp/out/cluster/kubeconfig --namespace dra-voip-system"
check "demo installs the chart by digest" logged helm \
  "--set images.node=localhost/dra-voip/dra-voip-node:t@sha256:d --set images.controller=localhost/dra-voip/voip-controller:t@sha256:d"
check "demo makes the second relay namespace" logged kubectl "create namespace voip-ns2"
check "demo manages the namespaces its Pod Security exempts" logged helm "--set managedNamespaces={voip-ns1,voip-ns2}"
check "demo has voip-controller create the relays" logged helm \
  "--set relay.image=localhost/dra-voip/voip-relay:t@sha256:d --set relay.rtpengineImage=localhost/dra-voip/rtpengine:mr26.0.1.33@sha256:d"
# The last value of a key counts.
check "demo's relays take protocol 2 and Kamailio's witness" test \
  "$(grep -oE '(relay\.(protocol|demoMedia)|witness\.source)=\S+' "$tmp/log/helm" | tail -n 2)" == "$(printf 'witness.source=kamailio\nrelay.protocol=2')"
check "demo's Kamailio listens on the control plane node" logged helm "--set kamailio.listen=10.89.1.2:5060"
check "demo asks for relay-1 on the first worker" test "$(jq -c .spec "$tmp/out/relays/relay-1.json")" == '{"nodeNames":["dravoip-g1-demo-worker"]}'
check "demo asks for relay-2 on any node" test "$(jq -c '[.metadata, .spec]' "$tmp/out/relays/relay-2.json")" == '[{"name":"relay-2","namespace":"voip-ns2"},{}]'
add() { echo "create -f $tmp/out/relays/$2.json"; }
check "demo lists relay-1 on the first worker after the records" before "apply -f $tmp/out/manifests.yaml" "$(add voip-ns1 relay-1 dravoip-g1-demo-worker)"
check "demo waits for voip-controller's relay-1" before "$(add voip-ns1 relay-1 dravoip-g1-demo-worker)" "get -n voip-ns1 pod relay-1"
check "demo calls through Kamailio on the cluster's network" logged go \
  "run ./test/e2e/g2/cmd/path call -network dravoip-g1-demo -subnet 10.89.1.0/24 -kamailio 10.89.1.2 -out $tmp/out/call"
check "demo calls before relay-2 could carry the call" before "cmd/path call" "$(add voip-ns2 relay-2 "")"
check "demo lists relay-2 after relay-1 is Ready" before "wait -n voip-ns1 --for=condition=Ready pod/relay-1" "$(add voip-ns2 relay-2 "")"
check "demo lists relay-3 after relay-2 is Ready" before "wait -n voip-ns2 --for=condition=Ready pod/relay-2" "$(add voip-ns1 relay-3 "")"
check "demo looks for relay-1 again after it is gone" before "wait -n voip-ns1 --for=delete pod/relay-1" "get -n voip-ns1 pod relay-1 --ignore-not-found"
check "demo drains relay-1 by its UID" test "$(jq -c '[.kind, .spec.target.relay, .spec.requester]' "$tmp/log/drain.json")" == \
  '["RelayDrain",{"namespace":"voip-ns1","name":"relay-1","uid":"p-1"},"admin"]'
check "demo drains relay-1 after relay-3 waits" before "$(add voip-ns1 relay-3 "")" "create -f -"
check "demo deletes no relay itself" test "$(grep -c ' delete .*relay-' "$tmp/log/kubectl")" -eq 0
check "demo keeps the Ended RelayEpoch of relay-1" test "$(jq -r .status.node.phase "$tmp/out/relayepoch.json")" == Ended
check "demo keeps the gate's journal of relay-1" grep -q "/journal/u-relay-1-endpoint-x/ng.journal" "$tmp/out/ng.journal"
check "demo judges the run after its logs are read" before "logs -n dra-voip-system node-b" "cmd/path judge -demo $tmp/out"
check "demo keeps the verdict" grep -qx "demo: PASS" "$tmp/out/verdict.txt"
check "demo waits for relay-3 after relay-1 is gone" before "wait -n voip-ns1 --for=delete pod/relay-1" "wait -n voip-ns1 --for=condition=Ready pod/relay-3"
check "demo waits for relay-3 less than the scheduler's 5 minutes" logged kubectl "wait -n voip-ns1 --for=condition=Ready pod/relay-3 --timeout=120s"
for f in relay-relay-1:relay-1 relay-relay-2:relay-2 relay-relay-3:relay-3 kamailio-kamailio:kamailio kamailio-executor:executor; do
  check "demo keeps the log ${f%:*}" grep -qx "${f#*:} log" "$tmp/out/summary/${f%:*}.log"
done
for f in 1-chart:e1 2-relay:e2 3-pending:e3 4-relay-3:e4; do
  check "demo keeps a snapshot ${f%:*} read once" test "$(jq -r '.items[1].metadata.name' "$tmp/out/summary/${f%:*}.json")" == "${f#*:}"
done
check "demo says what each snapshot shows" test "$(head -n 4 "$tmp/out/summary/summary.txt")" == \
  "$(printf '%s: %s: EndpointOwnership [demo.10.89.1.3], RelayEpoch [%s], 2 devices, 1 tainted\n' \
    1-chart.json "the chart installed" e1 2-relay.json "relay-1 Ready with a RelayEpoch" e2 \
    3-pending.json "relay-1 and relay-2 Ready, relay-3 Pending" e3 4-relay-3.json "relay-1 gone, relay-3 Ready on its block" e4)"
for pod in a:worker b:worker2; do
  node=${pod#*:}
  check "demo keeps dra-voip-node's log on $node" logged kubectl "logs -n dra-voip-system node-${pod%:*} --all-containers"
  check "demo keeps the Pod of dra-voip-node on $node" test "$(jq -r .metadata.name "$tmp/out/summary/node-dravoip-g1-demo-$node-pod.json")" = "node-${pod%:*}"
  check "demo keeps dra-voip-node's events on $node" test "$(jq -s -c 'map(.seq)' "$tmp/out/summary/node-dravoip-g1-demo-$node-events.jsonl")" == "[1,2,3]"
done
check "demo says what each node's log shows" test "$(tail -n 6 "$tmp/out/summary/summary.txt" | head -n 4)" == "$(printf '%s\n' \
  "node-dravoip-g1-demo-worker.log: dra-voip-node's log on dravoip-g1-demo-worker, 4 lines" \
  "node-dravoip-g1-demo-worker-events.jsonl: its 3 events: block-state 1, prepare 1, prepare-result 1" \
  "node-dravoip-g1-demo-worker2.log: dra-voip-node's log on dravoip-g1-demo-worker2, 4 lines" \
  "node-dravoip-g1-demo-worker2-events.jsonl: its 3 events: block-state 1, prepare 1, prepare-result 1")"
check "demo keeps both relay ledgers" test "$(tail -n 2 "$tmp/out/summary/summary.txt")" == "$(printf '%s\n' \
  "ledger-voip-ns1.json: the relay ledger of voip-controller: ledger_initialized=l-voip-ns1 relay-1=p-1" \
  "ledger-voip-ns2.json: the relay ledger of voip-controller: ledger_initialized=l-voip-ns2 relay-1=p-1")"
check "demo removes the tags of the loaded images" logged podman "rmi localhost/dra-voip/kamailio-ci:6.1.6 localhost/dra-voip/postgres:17"
check "demo reads the slices of both workers" test "$(grep -c 'get resourceslices' "$tmp/log/kubectl")" -eq 2

repo
DRAVOIP_DEMO_CLUSTER=dravoip-g1-demo-1 KIND_NODE_IMAGE_RECORD=$tmp/none/node-image.json run "$tmp/out"
check "demo succeeds on another cluster" test "$rc" -eq 0
check "demo creates and deletes another cluster" logged cluster.sh "delete dravoip-g1-demo-1 $tmp/out/cluster"
check "demo makes the manifests for the workers of another cluster" logged go "-node dravoip-g1-demo-1-worker,dravoip-g1-demo-1-worker2 "
check "demo calls on another cluster's network" logged go "-network dravoip-g1-demo-1 "
check "demo keeps the events of another cluster's nodes" test -s "$tmp/out/summary/node-dravoip-g1-demo-1-worker2-events.jsonl"

repo
DEMO_SEED=7 KIND_NODE_IMAGE_RECORD=$tmp/none/node-image.json run "$tmp/out"
check "demo draws the blocks from DEMO_SEED" logged go "run ./hack/demo/manifests -seed 7 -blocks 1 -node "

repo
DRAVOIP_DEMO_CLUSTER=other run "$tmp/out"
check "a cluster name cluster.sh refuses is a usage error" test "$rc" -eq 2
check "a cluster name cluster.sh refuses stops demo before the images" test ! -e "$tmp/log/build-images.sh"

repo
touch "$tmp/record.json"
DEMO_KEEP=1 KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "demo uses the node image recorded" test ! -e "$tmp/log/build-node-image.sh"
check "DEMO_KEEP keeps the cluster" test "$(grep -c delete "$tmp/log/cluster.sh")" -eq 0

# Only the image recorded for another commit is built again.
repo
mkdir -p "$r/_output/images"
for img in dra-voip-node:c1 voip-controller:c1 voip-relay:c0 rtpengine:c1 pjsua:c1; do
  echo "{\"image\": \"localhost/dra-voip/${img%:*}:old\", \"imageID\": \"id1\", \"upstream\": {\"commit\": \"${img#*:}\"}}" >"$r/_output/images/${img%:*}.json"
done
KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "demo builds again only the image of another commit" test "$(cat "$tmp/log/build-images.sh")" == "$(printf 'voip-relay\nvoip-kamailio-executor')"
check "demo loads the image built for HEAD" logged cluster.sh \
  "load dravoip-g1-demo localhost/dra-voip/dra-voip-node:old localhost/dra-voip/voip-controller:old localhost/dra-voip/voip-relay:t"

# g0run refuses an image whose record has another ID.
repo
mkdir -p "$r/_output/images"
for img in rtpengine:id0 pjsua:id1; do
  echo "{\"image\": \"localhost/dra-voip/${img%:*}:t\", \"imageID\": \"${img#*:}\"}" >"$r/_output/images/${img%:*}.json"
done
KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "demo builds again only the call's image of another ID" test "$(grep -E 'rtpengine|pjsua' "$tmp/log/build-images.sh")" == rtpengine

repo
FAKE_FAIL=kamailio KIND_NODE_IMAGE_RECORD=$tmp/no-record/node-image.json run "$tmp/out"
check "a missing Kamailio image fails demo" test "$rc" -eq 1
check "a missing Kamailio image is pulled by hand" has "podman pull ghcr.io/kamailio/kamailio-ci:6.1.6@sha256:"
check "a missing Kamailio image stops demo before the node image" test ! -e "$tmp/log/build-node-image.sh"
check "a missing Kamailio image stops demo before the call's images" test ! -e "$tmp/log/build-images.sh"
check "a missing Kamailio image stops demo before the cluster" test ! -e "$tmp/log/cluster.sh"

repo
FAKE_FAIL=kamailio KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a missing Kamailio image fails demo with a node image recorded" test "$rc" -eq 1

repo
FAKE_FAIL=postgres KIND_NODE_IMAGE_RECORD=$tmp/no-record/node-image.json run "$tmp/out"
check "a missing PostgreSQL image fails demo" test "$rc" -eq 1
check "a missing PostgreSQL image is pulled by hand" has "podman pull $postgres"
check "a missing PostgreSQL image stops demo before anything is built" test ! -e "$tmp/log/build-node-image.sh" -a ! -e "$tmp/log/build-images.sh"

repo
FAKE_FAIL=exists KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a cluster create refused fails demo" test "$rc" -eq 1
check "a cluster create refused deletes no cluster" test "$(grep -c delete "$tmp/log/cluster.sh")" -eq 0

# The images build from HEAD, so uncommitted changes would not be in them.
repo
FAKE_DIRTY=1 KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "uncommitted changes fail demo" test "$rc" -eq 1
check "uncommitted changes are named" has "commit or stash the changes first"
check "uncommitted changes stop demo before the cluster" test ! -e "$tmp/log/cluster.sh"
check "a demo without a cluster asks it for no logs" test ! -e "$tmp/log/kubectl"

repo
FAKE_FAIL=ready KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay not Ready fails demo" has "relay-1 is not Ready"
check "a relay not Ready leaves its log" grep -qx "relay-1 log" "$tmp/out/summary/relay-relay-1.log"
check "a relay not Ready deletes the cluster" logged cluster.sh "delete dravoip-g1-demo"

repo
FAKE_FAIL=unallocated KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay-1 claim without a device stops demo" grep -qxF "demo: stopped at: the relays" "$tmp/out/steps.txt"

repo
FAKE_FAIL=silent KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a call past relay-1 fails demo" has "relay-1 carried no media of the call"

repo
FAKE_FAIL=undrained KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay that does not end its drain fails demo" has "no Ended RelayEpoch of relay-1 within 180 s"

repo
FAKE_FAIL=gone KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay that stays fails demo" has "voip-controller did not delete relay-1"

repo
FAKE_FAIL=call KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a call that fails fails demo" grep -qxF "demo: stopped at: the call" "$tmp/out/steps.txt"

repo
FAKE_FAIL=verdict KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a run that the judge fails fails demo" grep -qxF "demo: stopped at: the verdict" "$tmp/out/steps.txt"

repo
FAKE_FAIL=placed KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay-3 with a node fails demo" grep -qxF "demo: stopped at: relay-3 waits" "$tmp/out/steps.txt"

repo
FAKE_FAIL=reason KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay-3 Pending for another reason fails demo" has "no PodScheduled condition of relay-3 that no node can allocate its claim"

repo
FAKE_FAIL=allocated KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "an allocated claim of a waiting relay-3 fails demo" has "relay-3's claim is allocated"

repo
FAKE_FAIL=relay2 KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay-2 on the first worker fails demo" has "relay-2 runs on dravoip-g1-demo-worker, not on dravoip-g1-demo-worker2"

repo
FAKE_FAIL=node3 KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay-3 on the second worker fails demo" has "relay-3 runs on dravoip-g1-demo-worker2 with d1, not on dravoip-g1-demo-worker with d1"

repo
FAKE_FAIL=device3 KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay-3 on another block fails demo" has "relay-3 runs on dravoip-g1-demo-worker with d2, not on dravoip-g1-demo-worker with d1"

repo
FAKE_FAIL=recreated KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a relay-1 created again fails demo" has "voip-controller created relay-1 again"

repo
FAKE_FAIL=early KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a Prepare of relay-3 before its block is Available fails demo" has "relay-3's claim was not prepared after d1 moved from Cooling"

repo
FAKE_FAIL=nocool KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a block Available but not from Cooling fails demo" has "relay-3's claim was not prepared after d1 moved from Cooling"

repo
FAKE_FAIL=modules KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a new kernel module fails demo" test "$rc" -eq 1
check "a new kernel module is named" has "> nf_conntrack"
check "a name that only starts as an RDMA module's is named" has "> ib_core_x"
check "a name that only ends as an RDMA module's is named" has "> x_mana_ib"

repo
FAKE_FAIL=rdma KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "an Azure VM's RDMA modules do not fail demo" test "$rc" -eq 0
check "they are in the list of modules" grep -qx mana_ib "$tmp/out/modules-after.txt"

repo
CONTAINER_RUNTIME=docker KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "demo succeeds with docker" test "$rc" -eq 0
check "demo with docker runs no podman" test ! -e "$tmp/log/podman"
check "demo with docker calls on the IPv4 subnet of docker's network" logged go "-subnet 172.18.0.0/16 -kamailio 10.89.1.2 -out"
check "demo with docker reads the relay's journal on its node" logged docker "exec dravoip-g1-demo-worker cat /var/lib/dra-voip/journal/"

repo
CONTAINER_RUNTIME=docker FAKE_FAIL=snapshotter KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "docker's containerd image store fails demo" has "the demo needs the classic store"
check "docker's containerd image store stops demo before the cluster" test ! -e "$tmp/log/cluster.sh"

repo
CONTAINER_RUNTIME=docker FAKE_FAIL=info KIND_NODE_IMAGE_RECORD=$tmp/record.json run "$tmp/out"
check "a failing docker info fails demo" test "$rc" -eq 1
check "a failing docker info stops demo before the cluster" test ! -e "$tmp/log/cluster.sh"

repo
rm -rf "$tmp/log" && mkdir "$tmp/log"
fns=$(PATH=$tmp/bin:$PATH bash -c '. "$1" "$2" && declare -F up blocks' sourcing "$r/hack/demo/demo.sh" "$tmp/out")
check "a script that sources demo gets its functions" test "$fns" == "$(printf 'up\nblocks')"
check "a script that sources demo runs no demo" test -z "$(ls "$tmp/log")"

repo
rm -rf "$tmp/log" && mkdir "$tmp/log"
rc=0
PATH=$tmp/bin:$PATH BASH_ENV=$tmp/clock KIND_NODE_IMAGE_RECORD=$tmp/none/node-image.json \
  bash -c '. "$1" "$2" && up 2' sourcing "$r/hack/demo/demo.sh" "$tmp/out" >/dev/null 2>&1 || rc=$?
check "up 2 succeeds" test "$rc" -eq 0
check "up 2 makes two blocks on each worker" logged go "run ./hack/demo/manifests -seed 0 -blocks 2 -node "

run
check "demo without OUT_DIR is a usage error" test "$rc" -eq 2

if ((fails)); then
  echo "demo_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "demo_test: $passes checks passed"
