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

# Usage: hack/kind/cluster_test.sh
#
# Runs hack/kind/cluster.sh with fake kind, podman, timeout, docker and
# curl on PATH, so no cluster, container or registry is made; the fake
# docker is the fake podman, with docker's sha256: before IDs. The fake
# podman keeps a cluster's nodes, network and volumes in files, and the fake
# kind deletes them after failing FAKE_DELETE_FAILS times and while a node
# is Stopping; the fake podman's wait stops such a node unless FAKE_FAIL is
# stuck. In a node, the fake podman prints what the record reads, with
# FAKE_RANGE as the NodePort range flag if set, and etcd's data dir on
# tmpfs, or on a disk when FAKE_FAIL is etcd-disk. Set VERBOSE=1 to print
# passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/../lib/selftest.sh"
rc=0 err=
name=dravoip-g1-t
export FAKE_LOG=$tmp/log FAKE_STATE=$tmp/state FAKE_FAIL='' FAKE_DELETE_FAILS=0 FAKE_RANGE='' FAKE_NETWORK=$name
export FAKE_KIND=v0.33.0 FAKE_IMAGE_ID=id-1 FAKE_NODE_IMAGE_ID=id-1
export KIND_NODE_IMAGE_RECORD=$tmp/node-image.json XDG_RUNTIME_DIR=$tmp
# The docker checks below set it themselves.
unset CONTAINER_RUNTIME
# Built in /a, kept in $tmp.
echo archive >"$tmp/kind-node-v1.38.0.tar"
a256=$(sha256sum <"$tmp/kind-node-v1.38.0.tar") a256=${a256%% *}
jq -n --arg a256 "$a256" '{image: "localhost/dra-voip/kind-node:v1.38.0", imageID: "id-1", digest: "sha256:built",
  archive: "kind-node-v1.38.0.tar", archivePath: "/a/kind-node-v1.38.0.tar", archiveSHA256: $a256}' >"$KIND_NODE_IMAGE_RECORD"

mkdir "$tmp/bin"
cat >"$tmp/bin/kind" <<'EOF'
#!/usr/bin/env bash
echo "$* in $PWD with ${KIND_EXPERIMENTAL_PROVIDER:-} ${KIND_EXPERIMENTAL_PODMAN_NETWORK:-} ${KIND_EXPERIMENTAL_DOCKER_NETWORK:-}" >>"$FAKE_LOG/kind"
if [[ -e /proc/$$/fd/7 || -e /proc/$$/fd/8 ]]; then echo "held by kind $1" >>"$FAKE_LOG/lock"; fi
case $1 in
  version) echo "kind $FAKE_KIND go1.26.7 linux/amd64" ;;
  get) printf '%s\n' "$4-worker2" "$4-control-plane" "$4-worker" ;;
  create)
    [[ -e $FAKE_STATE/network ]] || : >"$FAKE_STATE/network"
    printf 'container %s Up\n' "$4-control-plane" "$4-worker" >"$FAKE_STATE/containers"
    # The control plane's extraMounts path is relative to the working dir.
    [[ -f hack/kind/pod-security.yaml && $FAKE_FAIL != create && $FAKE_FAIL != logs-hang ]] ||
      { echo 'create failed' >&2 && exit 1; }
    if [[ $FAKE_FAIL == hang ]]; then echo $$ >"$FAKE_LOG/kind.pid" && exec /bin/sleep 30; fi
    ;;
  delete)
    echo >>"$FAKE_LOG/deletes"
    if grep -qs ' Stopping$' "$FAKE_STATE/containers" || (($(wc -l <"$FAKE_LOG/deletes") <= FAKE_DELETE_FAILS)); then
      echo 'given PID did not die within timeout' >&2
      exit 1
    fi
    rm -f "$FAKE_STATE/containers"
    [[ $FAKE_FAIL == volumes ]] || rm -f "$FAKE_STATE/volumes"
    ;;
esac
EOF
cat >"$tmp/bin/podman" <<'EOF'
#!/usr/bin/env bash
rt=${0##*/}
echo "$*" >>"$FAKE_LOG/$rt"
if [[ -e /proc/$$/fd/7 || -e /proc/$$/fd/8 ]]; then echo "$rt $*" >>"$FAKE_LOG/lock"; fi
id=
[[ $rt != docker ]] || id=sha256:
case "$1 $2" in
  'ps -a')
    [[ $FAKE_FAIL != list-containers ]] || exit 125
    [[ $FAKE_FAIL != list-slow ]] || { : >"$FAKE_LOG/listing" && /bin/sleep 1; }
    if [[ $4 == volume=* ]]; then
      [[ $FAKE_FAIL != list-users ]] || exit 125
      cat "$FAKE_STATE/users-${4#volume=}" 2>/dev/null || true
      exit 0
    fi
    if [[ $4 == label=dra-voip.kind-registry=* ]]; then f=registry; else f=containers; fi
    cat "$FAKE_STATE/$f" 2>/dev/null || true
    ;;
  'run -d')
    [[ $FAKE_FAIL != registry ]] || exit 1
    echo "container $4 Up" >"$FAKE_STATE/registry"
    ;;
  'port '*) echo 127.0.0.1:41234 ;;
  'container inspect') [[ -e $FAKE_STATE/registry ]] ;;
  'rm -f') rm "$FAKE_STATE/registry" ;;
  'exec -i') cat >"$FAKE_STATE/hosts-$3" ;;
  'network inspect') [[ -e $FAKE_STATE/network ]] && cat "$FAKE_STATE/network" ;;
  # Picks an IPv4 subnet unless one is given. FAKE_FAIL=term sends create a TERM.
  'network create')
    [[ $FAKE_FAIL != network && ! -e $FAKE_STATE/network ]] || exit 1
    [[ $FAKE_FAIL != term ]] || kill -TERM "$PPID"
    s='{"Subnet": "fc00:f853:ccd:e793::/64"}, {"Subnet": "172.18.0.0/16"}'
    a=$*
    if [[ $a == *' --subnet '* ]]; then a=${a#* --subnet } && s="{\"Subnet\": \"${a%% *}\"}"; fi
    echo "[{\"IPAM\": {\"Config\": [$s]}}]" >"$FAKE_STATE/network"
    ;;
  'network ls')
    [[ $FAKE_FAIL != list-networks ]] || exit 125
    echo podman
    [[ ! -e $FAKE_STATE/network ]] || echo "$FAKE_NETWORK"
    ;;
  'network rm') [[ -e $FAKE_STATE/containers || -e $FAKE_STATE/registry ]] || rm "$FAKE_STATE/network" ;;
  'volume ls')
    [[ $FAKE_FAIL != list-volumes ]] || exit 125
    cat "$FAKE_STATE/volumes" 2>/dev/null || echo '[]'
    ;;
  'volume inspect') echo "2026-12-25 08:10:11 +0800 CST" ;;
  # Like podman, refuses a volume that a container uses.
  'volume rm')
    [[ ! -e $FAKE_STATE/containers ]] &&
      jq --arg v "$3" 'map(select(.Name != $v))' "$FAKE_STATE/volumes" >"$FAKE_STATE/v" &&
      mv "$FAKE_STATE/v" "$FAKE_STATE/volumes"
    ;;
  'wait '*) [[ $FAKE_FAIL != stuck ]] && sed -i 's/ Stopping$/ Exited (137)/' "$FAKE_STATE/containers" ;;
  # Inside the user's namespace the nodes' files are the user's.
  'unshare rm') [[ $FAKE_FAIL != unshare ]] && chmod -R u+rwX "${@: -1}" && "${@:2}" ;;
  'version --format') echo 5.4.2 ;;
  'inspect --format') echo "$id$FAKE_NODE_IMAGE_ID" ;;
  # FAKE_PULLS, a file: the registry's image is not here, and the pulls of
  # it fail with the file's lines in turn until one reads ok.
  'image inspect')
    if [[ $3 == *library/registry:* && -n ${FAKE_PULLS:-} && -s $FAKE_PULLS ]]; then exit 1; fi
    if [[ $4 == '{{.Id}}' ]]; then echo "$id$FAKE_IMAGE_ID"; else echo sha256:used; fi
    ;;
  'pull '*)
    e=$(head -n 1 "$FAKE_PULLS")
    sed -i 1d "$FAKE_PULLS"
    if [[ $e != ok ]]; then echo "$e" >&2 && exit 125; fi
    : >"$FAKE_PULLS"
    ;;
  'push --tls-verify=false') [[ $3 != *:bad ]] ;;
  'push '*) [[ $2 != *:bad ]] && echo "pushed $2" ;;
  'exec '*)
    [[ $FAKE_FAIL != record ]] || exit 1
    [[ $3 != install || $FAKE_FAIL != dirs ]] || exit 1
    case $3 in
      journalctl | sh)
        if [[ $3 == journalctl || $5 == tail* ]]; then
          echo "$2" >>"$FAKE_LOG/node-logs"
          # Of the journals that hang, containerd's ends 1 s after TERM.
          if [[ "$FAKE_FAIL ${*: -1}" == 'logs-hang containerd' ]]; then
            trap '/bin/sleep 1; echo ended >"$FAKE_LOG/slow-exec"; exit 1' TERM
            # No program: if the TERM killed it, bash would die of SIGPIPE.
            : >"$FAKE_LOG/slow-exec-runs"
            /bin/sleep 30 &
            wait
          fi
          [[ $FAKE_FAIL != logs-hang || $3 == sh ]] || { trap '' TERM && echo $$ >"$FAKE_LOG/exec.pid" && exec /bin/sleep 30; }
          cat "$FAKE_STATE/node-log" && exit
        fi
        ;;&
      # The probe itself, on this host's sysctls and the node's fake kubelet files.
      sh) sh -c "${5//\/var\/lib\/kubelet/$FAKE_STATE/kubelet-$2}" ;;
      cat)
        case $4 in
          */etcd.yaml) echo '    - --data-dir=/tmp/etcd' ;;
          *) echo "    - --service-node-port-range=$FAKE_RANGE" | grep '=.' || true ;;
        esac
        ;;
      stat) if [[ $FAKE_FAIL == etcd-disk ]]; then echo ext2/ext3; else echo tmpfs; fi ;;
      # A pull ends once the three nodes pull the image.
      crictl)
        n=0
        until (($(grep -c -- " crictl pull $5\$" "$FAKE_LOG/$rt") == 3)); do
          ((++n < 50)) || { echo 'the other nodes do not pull' >&2 && exit 1; }
          sleep 0.1
        done
        case "$FAKE_FAIL $2" in
          'pull '*control-plane | 'pull-slow '*worker2 | 'pull-all '*) printf '%s\n' 'pull failed' 'no route to the registry' >&2 && exit 1 ;;
          'pull-slow '*) sleep 1 ;;
        esac
        echo "$2" >>"$FAKE_LOG/pulled"
        ;;
      kubectl)
        case $6 in
          version) echo '{"serverVersion": {"gitVersion": "v1.38.0"}}' ;;
          wait)
            [[ $FAKE_FAIL != ready-hang ]] || { trap '' TERM && echo $$ >"$FAKE_LOG/exec.pid" && /bin/sleep 30 && touch "$FAKE_LOG/outlived"; }
            [[ $FAKE_FAIL != ready ]]
            ;;
          *) c="{\"type\": \"Ready\", \"status\": \"True\", \"lastTransitionTime\": \"t-$8\"}"
            if [[ $FAKE_FAIL == noready && $8 == *worker2 ]]; then c='{"type": "MemoryPressure"}'; fi
            echo "{\"status\": {\"nodeInfo\": {\"kubeletVersion\": \"v1.38.0 on $8\"}, \"conditions\": [$c]}}" ;;
        esac
        ;;
    esac
    ;;
esac
EOF
# hack/pull-image.sh waits between tries; here it does not.
cat >"$tmp/bin/sleep" <<EOF
#!/usr/bin/env bash
if [[ -n \${FAKE_PULLS:-} ]]; then echo "\$*" >>"\$FAKE_LOG/sleep" && exit 0; fi
exec $(command -v sleep) "\$@"
EOF
# With --foreground, timeout kills only the program it started, as that of
# uutils 0.10.0 always does with -s KILL.
cat >"$tmp/bin/timeout" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG/timeout"
if [[ $1 == -s ]]; then exec REAL --foreground -s "$2" "${FAKE_LOGS_WAIT:-$3}" "${@:4}"; fi
"${@:2}"
EOF
sed -i "s|REAL|$(command -v timeout)|" "$tmp/bin/timeout"
# The registry answers a HEAD for a manifest with a digest named after its tag.
cat >"$tmp/bin/curl" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG/curl"
[[ $FAKE_FAIL != nodigest ]] || exit 22
[[ $FAKE_FAIL != noheader ]] || exit 0
u=${*: -1}
printf 'HTTP/1.1 200 OK\r\nDocker-Content-Digest: sha256:d-%s\r\n\r\n' "${u##*/}"
EOF
cp "$tmp/bin/podman" "$tmp/bin/docker"
chmod +x "$tmp"/bin/*

# fresh: a host without the cluster, with a volume of another cluster whose
# name starts the same. cluster: the state of a cluster left on the host.
fresh() {
  rm -rf "$tmp/state"
  mkdir "$tmp/state"
  echo "[{\"Name\": \"v3\", \"Labels\": {\"$name-x-worker\": \"true\"}}]" >"$tmp/state/volumes"
  for node in "$name-control-plane" "$name-worker" "$name-worker2"; do
    mkdir "$tmp/state/kubelet-$node"
    printf '%s\n' 'cgroupDriver: systemd' 'cgroupRoot: /kubelet' >"$tmp/state/kubelet-$node/config.yaml"
    echo "KUBELET_KUBEADM_ARGS=\"--node-ip=x$([[ $node != *worker* ]] || echo ' --v=4')\"" \
      >"$tmp/state/kubelet-$node/kubeadm-flags.env"
  done
}
cluster() {
  fresh
  printf 'container %s Exited (137)\n' "$name-control-plane" "$name-worker" >"$tmp/state/containers"
  echo "container $name-registry Up" >"$tmp/state/registry"
  : >"$tmp/state/network"
  cat >"$tmp/state/volumes" <<EOF
[{"Name": "v1", "Labels": {"$name-worker": "true"}}, {"Name": "v2", "Labels": {}},
 {"Name": "v3", "Labels": {"$name-x-worker": "true"}}, {"Name": "v4", "Labels": null}]
EOF
}
run() { # ARGS...
  rm -rf "$tmp/log" "$tmp/out"
  mkdir "$tmp/log" "$tmp/out"
  : >"$tmp/out/kubeconfig"
  rc=0
  (cd / && PATH=$tmp/bin:$PATH "$hack/cluster.sh" "$@") >"$tmp/stdout" 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
# detail: what check prints under a fail.
detail() { echo "rc=$rc"; printf '%s\n' "$err"; }
has() { grep -qF -- "$1" <<<"$err"; }
lacks() { ! grep -qF -- "$1" <<<"$err"; }
calls() { [[ $(grep -c -- "$2" "$tmp/log/$1" 2>/dev/null) -eq $3 ]]; }
json() { [[ $(jq -r "$1" "$tmp/out/cluster.json") == "$2" ]]; }
root=$(cd "$hack/../.." && pwd)

fresh
run create "$name" "$tmp/out"
check "create succeeds" test "$rc" -eq 0
check "create saves no logs" test ! -e "$tmp/out/failed"
check "create with podman leaves the network to kind" calls podman '^network create' 0
check "create uses the G1 config, image and own kubeconfig" grep -qxF \
  "create cluster --name $name --config hack/kind/cluster.yaml --image localhost/dra-voip/kind-node:v1.38.0 --kubeconfig $tmp/out/kubeconfig --wait 300s --retain in $root with podman $name $name" \
  "$tmp/log/kind"

check "create records the versions" json '[.kind, .podman, .image, .server.gitVersion] | join(" ")' \
  "kind v0.33.0 go1.26.7 linux/amd64 5.4.2 localhost/dra-voip/kind-node:v1.38.0 v1.38.0"
check "create records the default NodePort range" json \
  '.serviceNodePortRange + " " + .serviceNodePortRangeSource' "30000-32767 default"
check "create records each node" json '[.nodes[] | .name + " " + .imageID + " " + .nodeInfo.kubeletVersion] | join(", ")' \
  "$name-control-plane id-1 v1.38.0 on $name-control-plane, $name-worker id-1 v1.38.0 on $name-worker, $name-worker2 id-1 v1.38.0 on $name-worker2"
check "create records etcd's data dir on tmpfs" json '.etcdDataDir + " " + .etcdDataFS' "/tmp/etcd tmpfs"
check "create records the node image it used" json \
  '.nodeImage | [.record, .imageID, .digest, .archivePath, .archiveSHA256, .usedDigest] | join(" ")' \
  "node-image.json id-1 sha256:built kind-node-v1.38.0.tar $a256 sha256:used"
configs=$(cd "$root" && sha256sum hack/kind/cluster.yaml hack/kind/pod-security.yaml | awk '{print $1}' | tr '\n' ' ')
check "create records no state root without one" json .stateRoot null
check "create records its config files" json \
  '[.configs["hack/kind/cluster.yaml"], .configs["hack/kind/pod-security.yaml"]] | join(" ") + " "' "$configs"
ports="$(tr '\t' - </proc/sys/net/ipv4/ip_local_port_range) $(</proc/sys/net/ipv4/ip_local_reserved_ports)"
ports+=" $(</proc/sys/net/ipv4/ip_unprivileged_port_start)"
check "create records the nodes' kubelets and ports" json \
  '[.nodes[] | [.cgroupDriver, .cgroupRoot, .ipLocalPortRange, .ipLocalReservedPorts,
    .ipUnprivilegedPortStart, .kubeletFlags] | join(" ")] | unique | join(", ")' \
  "systemd /kubelet $ports --node-ip=x, systemd /kubelet $ports --node-ip=x --v=4"
for node in "$name-control-plane" "$name-worker" "$name-worker2"; do
  check "create makes /var/lib/dra-voip on $node" calls podman \
    "^exec $node install -d -m 0700 -o root -g root /var/lib/dra-voip\$" 1
done
check "create starts the pinned registry on the cluster's network" calls podman \
  "^run -d --name $name-registry --label dra-voip.kind-registry=$name --network $name -p 127.0.0.1::5000 docker.io/library/registry:3.1.5@sha256:[0-9a-f]\{64\}\$" 1
for node in "$name-control-plane" "$name-worker" "$name-worker2"; do
  check "create points $node at the registry" calls podman \
    "^exec $node mkdir -p /etc/containerd/certs.d/localhost:41234\$" 1
  check "create has $node pull from the registry" test \
    "$(cat "$tmp/state/hosts-$node" 2>/dev/null)" == "[host.\"http://$name-registry:5000\"]"
done
check "create waits for every node to be Ready" calls podman \
  "kubectl --kubeconfig /etc/kubernetes/admin.conf wait --for=condition=Ready node --all --timeout=300s" 1
check "create records each node's Ready condition" json \
  '[.nodes[] | .ready.status + " " + .ready.lastTransitionTime] | join(", ")' \
  "True t-$name-control-plane, True t-$name-worker, True t-$name-worker2"
fresh
DRAVOIP_KIND_STATE_ROOT=$tmp/sr run create "$name" "$tmp/out"
check "with a state root: create succeeds" test "$rc" -eq 0
check "with a state root: create uses the config it wrote" grep -qF -- "--config $tmp/out/kind-config.yaml " "$tmp/log/kind"
check "with a state root: create makes a directory a node" \
  test "$(cd "$tmp/sr/$name" && echo *)" == "control-plane worker worker2"
check "with a state root: the directories are 0700" test "$(stat -c %a "$tmp/sr/$name/worker2")" == 700
check "with a state root: create records it" json .stateRoot sr
check "with a state root: create records no path of the host" test "$(grep -cF "$tmp" "$tmp/out/cluster.json")" -eq 0
# The node plugin's journal, which the host user cannot remove by itself.
mkdir -p "$tmp/sr/$name/worker/journal/10001" && chmod 0500 "$tmp/sr/$name/worker/journal"
DRAVOIP_KIND_STATE_ROOT=$tmp/sr run delete "$name" "$tmp/out"
check "with a state root: delete succeeds" test "$rc" -eq 0
check "with a state root: delete removes in podman's namespace" calls podman "^unshare rm -rf -- $tmp/sr/$name\$" 1
check "with a state root: delete removes the cluster's directory" test ! -e "$tmp/sr/$name"
fresh
DRAVOIP_KIND_STATE_ROOT=$tmp/sr run create "$name" "$tmp/out"
mkdir -p "$tmp/sr/$name/worker/journal/10001" && chmod 0500 "$tmp/sr/$name/worker/journal"
FAKE_FAIL=unshare DRAVOIP_KIND_STATE_ROOT=$tmp/sr run delete "$name" "$tmp/out"
check "with a state root: a directory delete cannot remove fails it" test "$rc" -ne 0
check "with a state root: that directory is listed" has "state $tmp/sr/$name"
chmod -R u+rwX "$tmp/sr" && rm -rf "$tmp/sr"
for r in sr "$tmp/s r"; do
  DRAVOIP_KIND_STATE_ROOT=$r run create "$name" "$tmp/out"
  check "state root '$r' is refused" test "$rc" -eq 2
done
CONTAINER_RUNTIME=docker DRAVOIP_KIND_STATE_ROOT=$tmp/sr run create "$name" "$tmp/out"
check "a state root on docker is refused" test "$rc" -eq 2
fresh
mkdir -p "$tmp/sr/$name"
DRAVOIP_KIND_STATE_ROOT=$tmp/sr run create "$name" "$tmp/out"
check "with a state root: create refuses a directory left over" has "state $tmp/sr/$name"
check "with a state root: create makes no nodes over it" calls kind '^create' 0
rm -rf "$tmp/sr"
fresh
FAKE_FAIL=noready run create "$name" "$tmp/out"
check "a node without a Ready condition is recorded" json \
  '[.nodes[] | .name + " " + (.ready | tostring)] | join(", ")' \
  "$name-control-plane {\"status\":\"True\",\"lastTransitionTime\":\"t-$name-control-plane\"}, $name-worker {\"status\":\"True\",\"lastTransitionTime\":\"t-$name-worker\"}, $name-worker2 null"
fresh
FAKE_FAIL=dirs run create "$name" "$tmp/out"
check "a node without /var/lib/dra-voip fails create" test "$rc" -ne 0
check "a node without /var/lib/dra-voip deletes the cluster" calls kind "^delete cluster --name $name " 1
fresh
# The registry's image comes from Docker Hub, which answered a pull with a
# 502 once: hack/pull-image.sh tries twice more after a failure.
fresh
printf '%s\n' 'docker: received unexpected HTTP status: 502 Bad Gateway' ok >"$tmp/pulls"
FAKE_PULLS=$tmp/pulls run create "$name" "$tmp/out"
check "create pulls the registry's image again after a 502" test "$rc" -eq 0
check "create pulled the registry's image twice" calls podman '^pull docker.io/library/registry:3.1.5@' 2
check "create waited between the pulls" calls sleep '^10$' 1
fresh
printf '%s\n' 'received unexpected HTTP status: 503 Service Unavailable' >"$tmp/pulls"
for _ in 2 3; do echo 'received unexpected HTTP status: 503 Service Unavailable' >>"$tmp/pulls"; done
FAKE_PULLS=$tmp/pulls run create "$name" "$tmp/out"
check "three failed pulls fail create" test "$rc" -ne 0
check "create stops after three pulls" calls podman '^pull ' 3
check "create says the pulls failed" has "pull-image.sh: three tries failed"
fresh
run create "$name" "$tmp/out"
check "create pulls nothing when the registry's image is here" calls podman '^pull ' 0

fresh
FAKE_FAIL=registry run create "$name" "$tmp/out"
check "a registry that does not start fails create" test "$rc" -ne 0
check "a registry that does not start deletes the cluster" calls kind "^delete cluster --name $name " 1
fresh
FAKE_FAIL=ready run create "$name" "$tmp/out"
check "nodes not Ready fail create" test "$rc" -ne 0
check "nodes not Ready delete the cluster" calls kind "^delete cluster --name $name " 1
check "nodes not Ready write no record" test ! -e "$tmp/out/cluster.json"
# Relative paths to the script and the record work from another directory.
fresh
rm -rf "$tmp/log" "$tmp/out"
mkdir "$tmp/log" "$tmp/out"
rc=0
(cd "$tmp" && KIND_NODE_IMAGE_RECORD=node-image.json PATH=$tmp/bin:$PATH \
  "$(realpath --relative-to="$tmp" "$hack")/cluster.sh" create "$name" out) >/dev/null 2>"$tmp/err" || rc=$?
err=$(<"$tmp/err")
check "create by relative paths succeeds" test "$rc" -eq 0
check "create by relative paths records the record's name" json .nodeImage.record node-image.json
fresh
FAKE_RANGE=31000-31999 run create "$name" "$tmp/out"
check "create records the NodePort range flag" json \
  '.serviceNodePortRange + " " + .serviceNodePortRangeSource' "31000-31999 flag"
fresh
FAKE_FAIL=etcd-disk run create "$name" "$tmp/out"
check "etcd's data on a disk fails create" test "$rc" -ne 0
check "etcd's data on a disk is named" has "etcd keeps its data in /tmp/etcd on ext2/ext3, not on tmpfs"
check "etcd's data on a disk deletes the cluster" calls kind "^delete cluster --name $name " 1
fresh
FAKE_FAIL=record run create "$name" "$tmp/out"
check "failed record fails" test "$rc" -ne 0
check "failed record deletes the cluster" calls kind "^delete cluster --name $name " 1
check "failed record writes no record" test ! -e "$tmp/out/cluster.json"
fresh
mv "$tmp/kind-node-v1.38.0.tar" "$tmp/away.tar"
run create "$name" "$tmp/out"
mv "$tmp/away.tar" "$tmp/kind-node-v1.38.0.tar"
check "a record without its archive next to it fails create" test "$rc" -ne 0
check "the missing archive is named" has "kind-node-v1.38.0.tar is not next to $KIND_NODE_IMAGE_RECORD"
check "a record without its archive writes no record" test ! -e "$tmp/out/cluster.json"
check "a record without its archive makes no nodes" calls kind "^create cluster" 0
fresh
cp "$tmp/kind-node-v1.38.0.tar" "$tmp/kept.tar"
echo changed >>"$tmp/kind-node-v1.38.0.tar"
run create "$name" "$tmp/out"
mv "$tmp/kept.tar" "$tmp/kind-node-v1.38.0.tar"
check "an archive with another SHA-256 fails create" test "$rc" -ne 0
check "the changed archive is named" has "$tmp/kind-node-v1.38.0.tar has SHA-256 "
check "an archive with another SHA-256 writes no record" test ! -e "$tmp/out/cluster.json"

fresh
FAKE_FAIL=create run create "$name" "$tmp/out"
check "failed create fails" test "$rc" -ne 0
check "failed create deletes the cluster" calls kind "^delete cluster --name $name " 1
check "failed create removes the network" test ! -e "$tmp/state/network"
check "failed create runs nothing that holds the lock" test ! -e "$tmp/log/lock"

# A failed create saves the logs before it deletes the nodes, without the
# credentials in them, which are made up. leaks is what must not come out,
# and keeps the lines that must stay as they are.
fresh
b=-----BEGIN e=-----END k=PRIVATE\ KEY-----
key=() leaks=() hex=$(printf 'ab12%.0s' {1..16}) token=q1w2e3.0a1b2c3d4e5f6a7b
for i in 1 2 3; do key+=("MIIEFAKEKEYBODY0$i$(printf 'xY%.0s' {1..23})"); done
pem=$(printf '%s\n' "$b RSA $k" "${key[@]}" LASTLINE== "$e RSA $k")
mapfile -t lines <<<"$pem"
mapfile -t data < <(base64 -w 76 <<<"$pem")
jwt=eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJzeXN0ZW06ZmFrZSJ9.c2lnbmF0dXJlLWZha2U
config=$(printf 'apiVersion: v1\nusers:\n- user:\n    client-key-data: %s\n' "${data[*]}" | base64 -w 0)
cri='2026-12-25T10:00:00.000000000Z stderr'
leaks=("${key[@]}" LASTLINE "${data[@]}" "${config: -60}" "$token" 0a1b2c3d4e5f6a7b "$hex" "${jwt#*.}" "${jwt: -20}" "$(base64 -w 0 <<<"$jwt")" aHVudGVyMjI6aHVudGVy opaquetoken123456 urlpass12)
keeps=('I1225 10:00:00.123456 1 kubelet.go:1] "Failed" err="dial tcp 172.18.0.2:6443: connect: connection refused" code=503'
  "containerID=\"containerd://${hex//1/c}\" image=\"registry.k8s.io/etcd@sha256:${hex//2/d}\""
  'verb="GET" URI="/containerLogs/dra-voip-system/dra-voip-node-774kl/node" configMapAndSecretChangeDetectionStrategy: Watch --authorization-mode=Node,RBAC'
  'Get "https://172.18.0.2:6443/api/v1/nodes?limit=500": EOF user=a@b'
  '/var/lib/kubelet/pods/0b1c2d3e-0000-4000-8000-000000000001/volumes/kubernetes.io~projected/kube-api-access-x2x4x'
  "Event(v1.ObjectReference{Name:\"$name-worker.1884a3f9c0d2e1b4\"})"
  '{"level":"warn","ts":"2026-12-25T10:00:00.000000Z","msg":"apply request took too long","took":"1.2s"}')
{
  printf '%s\n' "${keeps[0]}" "$pem" "one line ${pem//$'\n'/\\n} end" "${pem//$'\n'/ } $pem" "${keeps[1]}"
  printf '%s\n' "${lines[@]/#/$cri F }"
  printf '%s\n' "${lines[@]/#/Dec 25 10:00:00 NODE kubelet[1]: }" "${lines[@]/#/Dec  5 10:00:00 NODE containerd[12]: }"
  printf '%s\n' "${key[@]}" LASTLINE== "${keeps[2]}" 'client-key-data: |' "${data[@]/#/  }"
  printf '%s\n' "$cri P ${data[*]:0:2}" "$cri F ${data[2]}" "kubeconfig: $config" "$cri P ${jwt:0:30}" "$cri F ${jwt:30}"
  printf '%s\n' "Authorization: Bearer $jwt" "token: $(base64 -w 0 <<<"$jwt")" 'Authorization: Basic aHVudGVyMjI6aHVudGVy'
  printf '%s\n' 'Authorization: Bearer opaquetoken123456' '"Authorization":["Basic aHVudGVyMjI6aHVudGVy"] "token-secret":"0a1b2c3d4e5f6a7b"' \
    '{\"Authorization\":[\"Bearer opaquetoken123456\"],\"token-secret\":\"0a1b2c3d4e5f6a7b\"}' \
    'Get "https://admin:urlpass12@172.18.0.2:6443/api": EOF'
  printf '%s\n' "join --token $token --x" "a_${token}_b \"x\\n$token\\n\"" 'token-secret: 0a1b2c3d4e5f6a7b'
  printf '%s\n' "--certificate-key $hex" "certificateKey: \"$hex\"" 'Using certificate key:' "$hex" "${keeps[3]}" "${keeps[@]:4}"
  printf '%s\n' "at $(hostname -s) in $HOME/dra-voip by $(id -un)."
} >"$tmp/state/node-log"
FAKE_FAIL=create run create "$name" "$tmp/out"
check "failed create saves the load and the IO pressure" grep -qE '^[0-9.]+ [0-9.]+ [0-9.]+ ' "$tmp/out/failed/host.txt"
for f in kubelet containerd etcd kube-apiserver; do
  printf '%s\n' "${leaks[@]}" >"$tmp/leaks"
  check "failed create keeps credentials out of $f's log" test "$(grep -cF -f "$tmp/leaks" "$tmp/out/failed/$f.log")" == 0
  check "failed create names neither the host nor the user in $f's log" test \
    "$(grep -ciwF -e "$(hostname -s)" -e "/home/$(id -un)" "$tmp/out/failed/$f.log")" == 0
  check "failed create leaves the rest of $f's log as it is" test \
    "$(printf '%s\n' "${keeps[@]}" | grep -cxF -f - "$tmp/out/failed/$f.log")" == "${#keeps[@]}"
done
check "failed create reads the control plane's logs" test "$(sort "$tmp/log/node-logs" | uniq -c | xargs)" == \
  "4 $name-control-plane"
check "failed create saves only these files" test "$(cd "$tmp/out/failed" && echo *)" == \
  "containerd.log etcd.log host.txt kube-apiserver.log kubelet.log"
fresh
echo ok >"$tmp/state/node-log"
FAKE_FAIL=logs-hang FAKE_LOGS_WAIT=1 run create "$name" "$tmp/out"
check "logs that hang say so" has "$tmp/out/failed is not complete"
check "a journal that hangs does not keep the other logs" test \
  "$(cat "$tmp/out/failed/etcd.log" "$tmp/out/failed/kube-apiserver.log")" == $'ok\nok'
check "logs that hang do not stop the delete" calls kind "^delete cluster --name $name " 1
check "logs that hang leave no node" test ! -e "$tmp/state/containers"
check "logs that hang leave no exec that ignores TERM" not_alive "$(cat "$tmp/log/exec.pid")"
# With DIR/failed a file, logs fails at once and leaves nothing to kill.
fresh
rm -rf "$tmp/log" "$tmp/out"
mkdir "$tmp/log" "$tmp/out"
: >"$tmp/out/failed"
rc=0
(cd / && FAKE_FAIL=create PATH=$tmp/bin:$PATH "$hack/cluster.sh" create "$name" "$tmp/out") >/dev/null 2>"$tmp/err" || rc=$?
err=$(<"$tmp/err")
check "logs that fail say so" has "$tmp/out/failed is not complete"
check "logs that fail do not stop the delete" calls kind "^delete cluster --name $name " 1
fresh
printf '#!/bin/sh\nexit 1\n' >"$tmp/bin/perl"
chmod +x "$tmp/bin/perl"
FAKE_FAIL=create run create "$name" "$tmp/out"
rm "$tmp/bin/perl"
check "a log that cannot be redacted says so" test "$(cat "$tmp/out/failed/"*.log | sort -u)" == \
  "cluster.sh: redact failed, so lines are missing"

# TERM while kind creates stops kind and deletes the cluster.
fresh
rm -rf "$tmp/log" "$tmp/out"
mkdir "$tmp/log" "$tmp/out"
(cd / && FAKE_FAIL=hang PATH=$tmp/bin:$PATH exec "$hack/cluster.sh" create "$name" "$tmp/out") \
  >/dev/null 2>"$tmp/err" &
pid=$!
for _ in {1..100}; do [[ -s $tmp/log/kind.pid ]] && break; sleep 0.1; done
kill -TERM "$pid"
rc=0
wait "$pid" || rc=$?
err=$(<"$tmp/err")
check "TERM during create exits 143" test "$rc" -eq 143
check "TERM during create stops kind" not_alive "$(cat "$tmp/log/kind.pid")"
check "TERM during create deletes the cluster" calls kind "^delete cluster --name $name " 1
check "TERM during create deletes without the locks" test ! -e "$tmp/log/lock"
# stopped FAIL FILE...: create gets a TERM once its fakes wrote each FILE.
stopped() {
  fresh
  echo ok >"$tmp/state/node-log"
  rm -rf "$tmp/log" "$tmp/out"
  mkdir "$tmp/log" "$tmp/out"
  (cd / && FAKE_FAIL=$1 PATH=$tmp/bin:$PATH exec "$hack/cluster.sh" create "$name" "$tmp/out") >/dev/null 2>"$tmp/err" &
  pid=$!
  for _ in {1..100}; do ls "${@:2}" >/dev/null 2>&1 && break; sleep 0.1; done
  kill -TERM "$pid"
  rc=0
  wait "$pid" || rc=$?
  err=$(<"$tmp/err")
}
# TERM while the logs of a failed create hang ends what ignores TERM too,
# but not before others had time to end.
stopped logs-hang "$tmp/log/exec.pid" "$tmp/log/slow-exec-runs"
check "TERM during the logs exits 143" test "$rc" -eq 143
check "TERM during the logs leaves no exec that ignores TERM" not_alive "$(cat "$tmp/log/exec.pid")"
check "TERM during the logs lets a slow exec end" test -e "$tmp/log/slow-exec"
check "TERM during the logs deletes the cluster" calls kind "^delete cluster --name $name " 1
# The step itself is an exec that ignores TERM.
stopped ready-hang "$tmp/log/exec.pid"
check "TERM during a hung wait exits 143" test "$rc" -eq 143
check "TERM during a hung wait does not wait for it" test ! -e "$tmp/log/outlived"
check "TERM during a hung wait deletes the cluster" calls kind "^delete cluster --name $name " 1
# Before create makes anything, it ends with the step that a TERM meets.
stopped list-slow "$tmp/log/listing"
check "TERM before the network exits 143" test "$rc" -eq 143
check "TERM before the network leaves no process that holds the lock" \
  flock -n "$tmp/dravoip-kind-$name.lock" true
check "TERM before the network deletes nothing" calls kind '^delete' 0

# A second create of the name while one runs stops at the lock.
fresh
exec 9>"$tmp/dravoip-kind-$name.lock"
flock 9
run create "$name" "$tmp/out"
exec 9>&-
check "a second create fails" test "$rc" -ne 0
check "a second create says so" has "another create of $name runs"
check "a second create names the process that holds the lock" grep -qE "^ *$$ .*cluster_test.sh" "$tmp/err"
check "a second create creates and deletes nothing" calls kind '^\(create\|delete\)' 0
fresh
run create "$name" "$tmp/out"
check "kind and podman do not hold the lock" test ! -e "$tmp/log/lock"

# Another create's nodes: create waits for the nodes lock before kind
# makes its nodes, gives up after DRAVOIP_KIND_NODES_WAIT seconds, and a
# TERM still stops it while it waits.
nodes_lock=$tmp/dravoip-kind-nodes-$(id -u).lock
start() { # starts create in the background without fd 9 and sets pid
  rm -rf "$tmp/log" "$tmp/out"
  mkdir "$tmp/log" "$tmp/out"
  (cd / && PATH=$tmp/bin:$PATH exec "$hack/cluster.sh" create "$name" "$tmp/out" 9>&-) >/dev/null 2>"$tmp/err" &
  pid=$!
}
fresh
exec 9>"$nodes_lock"
flock 9
start
sleep 2
check "create waits while another create's nodes are made" calls kind '^create' 0
exec 9>&-
rc=0
wait "$pid" || rc=$?
err=$(<"$tmp/err")
check "create goes on once the nodes lock is free" test "$rc" -eq 0
check "create then makes the nodes" calls kind '^create' 1
fresh
exec 9>"$nodes_lock"
flock 9
DRAVOIP_KIND_NODES_WAIT=1 run create "$name" "$tmp/out"
exec 9>&-
check "a nodes lock held too long fails create" test "$rc" -ne 0
check "a nodes lock held too long is named" has "another create's nodes held the lock for 1 s"
check "a nodes lock held too long makes no nodes" calls kind '^create' 0
fresh
exec 9>"$nodes_lock"
flock 9
start
sleep 1
kill -TERM "$pid" 2>/dev/null || true
rc=0
wait "$pid" || rc=$?
err=$(<"$tmp/err")
exec 9>&-
check "TERM while waiting for the nodes lock exits 143" test "$rc" -eq 143
check "TERM while waiting for the nodes lock makes no nodes" calls kind '^create' 0
# A lock file that cannot be opened, as another user's file in a sticky
# /tmp, and a wait that is not a number stop create before it makes
# anything.
fresh
rm -f "$nodes_lock"
mkdir "$nodes_lock"
run create "$name" "$tmp/out"
rmdir "$nodes_lock"
check "a nodes lock that cannot be opened fails create" test "$rc" -ne 0
check "a nodes lock that cannot be opened is named" has "cannot open the nodes lock $nodes_lock"
check "a nodes lock that cannot be opened makes and deletes nothing" calls kind '^\(create\|delete\)' 0
fresh
DRAVOIP_KIND_NODES_WAIT=5m run create "$name" "$tmp/out"
check "a wait that is not a number fails create" test "$rc" -ne 0
check "a wait that is not a number is named" has "DRAVOIP_KIND_NODES_WAIT must be a number of seconds, not 5m"
check "a wait that is not a number makes and deletes nothing" calls kind '^\(create\|delete\)' 0

cluster
run create "$name" "$tmp/out"
check "create over an existing cluster fails" test "$rc" -ne 0
check "create over an existing cluster says so" has "$name exists; not creating it"
check "create over an existing cluster deletes nothing" calls kind '^delete' 0
check "create over an existing cluster leaves it" test -e "$tmp/state/containers"
fresh
echo "container $name-registry Exited (0)" >"$tmp/state/registry"
run create "$name" "$tmp/out"
check "create over a registry left fails" has "container $name-registry Exited (0)"
check "create over a registry left creates nothing" calls kind '^create' 0
# An interrupted run can leave the volumes of nodes that are gone.
cluster
rm "$tmp/state/containers" "$tmp/state/registry" "$tmp/state/network"
sed -i 's/"v2", "Labels": {}/"v2", "Labels": {"'"$name"'-control-plane": "true"}/' "$tmp/state/volumes"
run create "$name" "$tmp/out"
check "create over volumes left fails" test "$rc" -ne 0
check "create over volumes left says when they were made and that none uses them" \
  has "volume v1, made 2026-12-25 08:10:11 +0800 CST, used by no container"
check "create over volumes left prints how to remove them" has "podman volume rm v1 v2"
check "create over volumes left removes none" calls podman '^volume rm' 0
printf '%s\n' c1 c2 >"$tmp/state/users-v1"
run create "$name" "$tmp/out"
check "a volume in use names its containers" has "used by c1, c2"
check "a volume in use is not in the command" has "podman volume rm v2"
FAKE_FAIL=list-users run create "$name" "$tmp/out"
check "a volume whose users cannot be listed is not in a command" lacks "podman volume rm"
for f in containers networks volumes; do
  fresh
  FAKE_FAIL=list-$f run create "$name" "$tmp/out"
  check "a failed list of $f fails create" has "cannot list what is left of $name"
  check "a failed list of $f creates nothing" calls kind '^create' 0
done
fresh
KIND_NODE_IMAGE_RECORD='' run create "$name" "$tmp/out"
check "create without a node image record fails" has "needs KIND_NODE_IMAGE_RECORD"
check "create without a node image record creates nothing" calls kind '^create' 0
fresh
FAKE_IMAGE_ID=id-2 run create "$name" "$tmp/out"
check "another image under the tag fails" has "is id-2, not id-1 of $KIND_NODE_IMAGE_RECORD"
check "another image under the tag creates nothing" calls kind '^create' 0
fresh
FAKE_NODE_IMAGE_ID=id-2 run create "$name" "$tmp/out"
check "a node on another image fails create" test "$rc" -ne 0
check "a node on another image is reported" has "runs image id-2, not id-1"
check "a node on another image deletes the cluster" calls kind "^delete cluster --name $name " 1
fresh
FAKE_KIND=v0.32.0 run create "$name" "$tmp/out"
check "other kind fails" test "$rc" -ne 0
check "other kind is reported" has "needs kind v0.33.0"
check "other kind creates nothing" calls kind '^create' 0

# Delete retries and reports residue.
cluster
FAKE_DELETE_FAILS=1 run delete "$name" "$tmp/out"
check "delete retries after a failure" test "$rc" -eq 0
check "delete uses the cluster's kubeconfig" calls kind \
  "^delete cluster --name $name --kubeconfig $tmp/out/kubeconfig " 2
check "delete waits for the nodes before retrying" calls timeout \
  "^120 podman wait $name-worker2 $name-control-plane $name-worker\$" 1
check "delete removes the network" calls podman "^network rm $name\$" 1
check "delete removes the registry and its volume" calls podman "^rm -f -v $name-registry\$" 1
check "delete removes the kubeconfig" test ! -e "$tmp/out/kubeconfig"
check "nothing left is reported" lacks "left after deleting"

cluster
FAKE_FAIL=volumes run delete "$name" "$tmp/out"
check "delete removes the volumes kind left" calls podman '^volume rm ' 1
check "delete removes the cluster's volume" calls podman '^volume rm v1$' 1
check "volumes kind left are not reported" test "$rc" -eq 0

cluster
FAKE_DELETE_FAILS=9 run delete "$name" "$tmp/out"
check "failed delete fails" test "$rc" -ne 0
check "failed delete tries four times" calls kind '^delete cluster' 4
check "failed delete reports the nodes" has "container $name-worker Exited (137)"
check "failed delete reports the network" has "network $name"
check "failed delete still removes the registry" test ! -e "$tmp/state/registry"
check "failed delete reports the cluster's volume" has "volume v1"
check "failed delete reports no other volume" lacks "volume v3"
check "failed delete keeps the kubeconfig" test -e "$tmp/out/kubeconfig"

for f in containers networks volumes; do
  cluster
  FAKE_FAIL=list-$f run delete "$name" "$tmp/out"
  check "a failed list of $f fails delete" has "cannot list what is left of $name"
  check "a failed list of $f keeps the kubeconfig" test -e "$tmp/out/kubeconfig"
done

# podman cannot remove a node whose killed processes have not exited yet.
cluster
printf 'container %s Stopping\n' "$name-control-plane" "$name-worker" >"$tmp/state/containers"
run delete "$name" "$tmp/out"
check "delete of stopping nodes succeeds" test "$rc" -eq 0
check "delete of stopping nodes tries again once they stopped" calls kind '^delete cluster' 2
cluster
printf 'container %s Stopping\n' "$name-control-plane" "$name-worker" >"$tmp/state/containers"
FAKE_FAIL=stuck run delete "$name" "$tmp/out"
check "nodes that never stop fail delete" test "$rc" -ne 0
check "nodes that never stop are waited for 3 times 120 s" calls timeout '^120 podman wait ' 3
check "nodes that never stop are reported" has "container $name-worker Stopping"

one=localhost/dra-voip/one:1.0-2-gabc two=localhost/dra-voip/two:v2
run load "$name" "$one" "$two"
check "load succeeds" test "$rc" -eq 0
check "load pushes each image to the registry" calls podman \
  "^push --tls-verify=false $one localhost:41234/dra-voip/one:1.0-2-gabc\$" 1
check "load asks the registry for each manifest by its tag" calls curl \
  " http://127.0.0.1:41234/v2/dra-voip/two/manifests/v2\$" 1
check "load accepts OCI and docker manifests" calls curl \
  "Accept: application/vnd.oci.image.index.v1+json,.*,application/vnd.docker.distribution.manifest.v2+json " 2
check "load prints each image by the registry's digest" \
  test "$(<"$tmp/stdout")" == $'localhost:41234/dra-voip/one@sha256:d-1.0-2-gabc\nlocalhost:41234/dra-voip/two@sha256:d-v2'
check "load has every node pull each image" calls podman \
  "^exec .* crictl pull localhost:41234/dra-voip/one@sha256:d-1.0-2-gabc\$" 3
check "load runs no kind load" calls kind '^load' 0
check "load runs no docker" test ! -e "$tmp/log/docker"
FAKE_FAIL=pull run load "$name" "$one"
check "a node that cannot pull fails load" test "$rc" -ne 0
check "a node that cannot pull is reported" has "$name-control-plane cannot pull localhost:41234/dra-voip/one@sha256:d-1.0-2-gabc"
check "a node that cannot pull has its lines under its name" has "$name-control-plane: no route to the registry"
check "the nodes that pulled are not reported" test "$(grep -c ' cannot pull ' "$tmp/err")" -eq 1
FAKE_FAIL=pull run load "$name" "$one" "$two"
check "a failed pull pushes no later image" calls podman '^push' 1
# worker2, the first node, fails at once; the others pull for 1 s.
FAKE_FAIL=pull-slow run load "$name" "$one"
check "slow nodes do not hide another's failed pull" has "$name-worker2 cannot pull localhost:41234/dra-voip/one@sha256:d-1.0-2-gabc"
check "the slow nodes are not reported" test "$(grep -c ' cannot pull ' "$tmp/err")" -eq 1
check "the slow nodes' pulls are waited for" test "$(sort "$tmp/log/pulled" | xargs)" == "$name-control-plane $name-worker"
FAKE_FAIL=pull-all run load "$name" "$one"
check "every node that cannot pull is reported" test "$(grep -c ' cannot pull ' "$tmp/err")" -eq 3
check "every line of a failed pull names its node" test "$(grep -c '^dravoip-g1-t-[a-z0-9-]*: ' "$tmp/err")" -eq 6
for FAKE_FAIL in nodigest noheader; do
  run load "$name" "$one"
  check "a registry with $FAKE_FAIL fails load" has "the registry has no digest for $one"
done
FAKE_FAIL=''
for img in localhost/dra-voip/one docker.io/library/one:1 localhost/one@sha256:d; do
  run load "$name" "$img"
  check "$img fails load" has "$img is not named localhost/REPO:TAG"
  check "$img is not pushed" calls podman '^push' 0
done
run load "$name" localhost/x:bad "$two"
check "failed push fails" test "$rc" -ne 0
check "failed push pushes no later image" calls podman '^push' 1

export CONTAINER_RUNTIME=docker
fresh
run create "$name" "$tmp/out"
check "create with docker succeeds" test "$rc" -eq 0
check "create with docker uses kind's docker provider" grep -qF "with docker $name $name" "$tmp/log/kind"
check "create with docker makes the network with the IPv4 subnet docker picked" calls docker \
  "^network create -d=bridge -o com.docker.network.bridge.enable_ip_masquerade=true --subnet 172.18.0.0/16 $name\$" 1
check "create with docker makes the network before kind" \
  test "$(jq -c '.[0].IPAM.Config' "$tmp/state/network")" == '[{"Subnet":"172.18.0.0/16"}]'
check "create with docker records docker's version" json '[.docker, .podman] | join(" ")' "5.4.2 "
check "create with docker records no digest" json .nodeImage.usedDigest null
check "create with docker runs no podman" test ! -e "$tmp/log/podman"
fresh
FAKE_FAIL=network run create "$name" "$tmp/out"
check "a failed network fails create with docker" test "$rc" -ne 0
check "a failed network runs no kind create" calls kind '^create' 0
fresh
FAKE_FAIL=term run create "$name" "$tmp/out"
check "TERM before the nodes exits 143" test "$rc" -eq 143
check "TERM before the nodes stops create without a shell error" lacks ": line "
check "TERM before the nodes deletes the network" test ! -e "$tmp/state/network"
FAKE_FAIL=''
fresh
run create "$name" "$tmp/out"
run load "$name" "$one"
check "load with docker tags, pushes and untags the image" calls docker \
  "^\\(tag $one \\|push \\|image rm \\)localhost:41234/dra-voip/one:1.0-2-gabc\$" 3
check "load with docker prints the digest" test "$(<"$tmp/stdout")" == localhost:41234/dra-voip/one@sha256:d-1.0-2-gabc
cluster
run delete "$name" "$tmp/out"
check "delete with docker succeeds" test "$rc" -eq 0
check "delete with docker removes the network" test ! -e "$tmp/state/network"
check "delete with docker removes the registry" test ! -e "$tmp/state/registry"
check "delete with docker runs no podman" test ! -e "$tmp/log/podman"
CONTAINER_RUNTIME=crio run delete "$name" "$tmp/out"
check "other runtimes are refused" has "CONTAINER_RUNTIME must be podman or docker, not crio"
unset CONTAINER_RUNTIME

run delete kind "$tmp/out"
check "other cluster name refused" test "$rc" -eq 2
check "other cluster name is reported" has "does not start with dravoip-g1-"
check "other cluster name runs nothing" test ! -e "$tmp/log/kind"

if ((fails)); then
  echo "cluster_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "cluster_test: $passes checks passed"
