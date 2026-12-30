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

# Usage: hack/kind/cluster.sh create|delete|logs|prepare|record|registry NAME DIR
#        hack/kind/cluster.sh load NAME IMAGE...
#        hack/kind/cluster.sh config NAME
#
# Creates or deletes the G1 kind cluster NAME, which must start with
# dravoip-g1-, on rootless podman or docker from hack/kind/cluster.yaml and
# the node image that KIND_NODE_IMAGE_RECORD, the node-image.json of
# hack/kind/build-node-image.sh, describes; create and record refuse an
# image or a node with another image ID, and a record whose archive is not
# next to it or has another SHA-256. The cluster has a network of its
# own name, and its kubeconfig is DIR/kubeconfig, not the user's.
# create then starts the registry NAME-registry, as registry does, makes
# /var/lib/dra-voip (0700, root) on every node, as prepare does, waits for
# the nodes to be Ready and records the cluster in DIR/cluster.json, as
# record does; a failed create saves what explains it in DIR/failed, as logs
# does, for at most 60 s, and deletes what it left.
# create needs kind v0.33.0 and refuses a cluster of that name that exists
# or that another create is making. It makes one cluster's nodes at a time
# for the user on the host and waits up to DRAVOIP_KIND_NODES_WAIT seconds
# (900) for another create's nodes. Stop create with TERM or INT, which
# stop the running step and delete the cluster. Each step runs in a session
# of its own, which a KILL to create or to its process group does not
# reach: after a KILL, or any other failed exit, run delete NAME DIR.
# podman cannot remove a node until its killed processes exit, so after a
# failed try delete waits up to 120 s for the nodes to stop and tries
# again: four tries, at most 6 minutes of waiting. Then any container,
# network or volume of the cluster left is listed. create and delete stop,
# and delete keeps the kubeconfig, when the runtime cannot list them.
# load pushes images to the registry and prints the digests the chart
# takes. CONTAINER_RUNTIME selects podman (default) or docker, which CI's
# kind uses. With DRAVOIP_KIND_STATE_ROOT set, an absolute path, each node's
# /var/lib/dra-voip is the directory ROOT/NAME/NODE, which create makes and
# delete removes; config prints the kind configuration create then uses.
# The variable needs podman. registry pulls the registry's image, unless the
# runtime has it, with hack/pull-image.sh, which tries twice more after a
# failure: Docker Hub once answered this pull with a 502 on a GitHub-hosted
# runner, and a g1-kind leg failed.

set -o errexit -o nounset -o pipefail

# create runs from the repository root, so the script and the record are
# named by absolute paths.
self=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/${BASH_SOURCE[0]##*/}
root=${self%/hack/kind/*}
if [[ -f ${KIND_NODE_IMAGE_RECORD:-} ]]; then
  KIND_NODE_IMAGE_RECORD=$(realpath -e "$KIND_NODE_IMAGE_RECORD")
fi
runtime=${CONTAINER_RUNTIME:-podman}
export KIND_EXPERIMENTAL_PROVIDER=$runtime
registry_image=docker.io/library/registry:3.1.5@sha256:4462e9291b968e7103f505f94c7613450e6939a5e74809470b3984353f116e8e
manifests=application/vnd.oci.image.index.v1+json,application/vnd.oci.image.manifest.v1+json
manifests+=,application/vnd.docker.distribution.manifest.list.v2+json,application/vnd.docker.distribution.manifest.v2+json

# node_image sets image, image_id and archive from KIND_NODE_IMAGE_RECORD
# and checks that the image of that name is still the one built and that
# the archive, when the record names one, is next to the record.
node_image() {
  local id
  if [[ ! -f ${KIND_NODE_IMAGE_RECORD:-} ]]; then
    echo "cluster.sh: needs KIND_NODE_IMAGE_RECORD, the node-image.json of the node image" >&2
    return 1
  fi
  image=$(jq -er .image "$KIND_NODE_IMAGE_RECORD") || return 1
  image_id=$(jq -er .imageID "$KIND_NODE_IMAGE_RECORD") || return 1
  archive=$(jq -r '.archive // empty' "$KIND_NODE_IMAGE_RECORD") || return 1
  if [[ -n $archive && ! -f ${KIND_NODE_IMAGE_RECORD%/*}/$archive ]]; then
    echo "cluster.sh: $archive is not next to $KIND_NODE_IMAGE_RECORD" >&2
    return 1
  fi
  id=$("$runtime" image inspect --format '{{.Id}}' "$image") || return 1
  if [[ ${id#sha256:} != "$image_id" ]]; then
    echo "cluster.sh: $image is ${id#sha256:}, not $image_id of $KIND_NODE_IMAGE_RECORD" >&2
    return 1
  fi
}

# in_session CMD... runs CMD in a session of its own and waits for it, so
# that stop_create can stop it with everything it started.
in_session() {
  setsid "$@" 7>&- 8>&- &
  child=$!
  wait "$child"
}

# nodes NAME DIR makes the nodes of cluster NAME with kind while it holds
# the nodes lock that create opened on fd 8. kind gives each node 30 s after it starts
# to print systemd's Multi-User line. While the nodes of other clusters are
# being made, rootless podman copies each node's /var into a new volume and
# its commands wait for each other on podman's database, and that line can
# come too late. The wait for the lock runs in the background, so a signal
# still stops create.
nodes() {
  local rc=0 cfg=hack/kind/cluster.yaml dirs
  if [[ -n ${DRAVOIP_KIND_STATE_ROOT:-} ]]; then
    cfg=$2/kind-config.yaml
    config "$1" >"$cfg" || return 1
    mapfile -t dirs < <(sed -n 's/^  - hostPath: //p' "$cfg" | grep -F "$DRAVOIP_KIND_STATE_ROOT/$1/")
    mkdir -p "$DRAVOIP_KIND_STATE_ROOT/$1" || return 1
    mkdir -m 0700 "${dirs[@]}" || return 1
  fi
  flock -w "$nodes_wait" 8 7>&- &
  child=$!
  if ! wait "$child"; then
    echo "cluster.sh: another create's nodes held the lock for $nodes_wait s" >&2
    exec 8>&-
    return 1
  fi
  in_session env KIND_EXPERIMENTAL_PODMAN_NETWORK="$1" KIND_EXPERIMENTAL_DOCKER_NETWORK="$1" \
    kind create cluster --name "$1" \
    --config "$cfg" --image "$image" --kubeconfig "$2/kubeconfig" --wait 300s --retain || rc=$?
  exec 8>&-
  return "$rc"
}

# config NAME prints cluster.yaml, and with DRAVOIP_KIND_STATE_ROOT also a
# mount of ROOT/NAME/NODE at /var/lib/dra-voip on each node: the node keeps
# its state there, on a disk, even when the rest of its /var is on tmpfs.
config() {
  if [[ -z ${DRAVOIP_KIND_STATE_ROOT:-} ]]; then
    cat "$root/hack/kind/cluster.yaml"
    return
  fi
  awk -v dir="$DRAVOIP_KIND_STATE_ROOT/$1" '
    function mount(node) { print "  - hostPath: " dir "/" node; print "    containerPath: /var/lib/dra-voip" }
    /^- role: / {
      node = $3
      if (node == "worker" && ++workers > 1) node = node workers
      print
      if ((getline l) > 0 && l == "  extraMounts:") { print l; mount(node); next }
      print "  extraMounts:"
      mount(node)
      print l
      next
    }
    { print }' "$root/hack/kind/cluster.yaml"
}

# stop_create STATUS stops the running step, if one has started, deletes the
# cluster create was making and exits with STATUS.
stop_create() {
  if [[ -n $child ]]; then
    kill -TERM -- "-$child" 2>/dev/null || kill -TERM "$child" 2>/dev/null || true
    # The step's programs get 5 s to end; a hung exec can ignore TERM.
    for _ in {1..50}; do
      kill -0 -- "-$child" 2>/dev/null || break
      sleep 0.1 7>&- 8>&-
    done
    kill -KILL -- "-$child" 2>/dev/null || true
    wait "$child" || true
  fi
  echo "cluster.sh: creating $cname stopped; deleting it" >&2
  delete "$cname" "$cdir" 7>&- 8>&- || true
  exit "$1"
}

# holders FILE prints the PID and command of each of the user's processes
# that has FILE open.
holders() {
  local p
  { find -L /proc/[0-9]*/fd -maxdepth 1 -samefile "$1" 2>/dev/null || true; } |
    sed 's|^/proc/\([0-9]*\)/.*|\1|' | sort -u | while read -r p; do ps -o pid=,args= -p "$p" || true; done
}

create() { # NAME DIR
  local kind left lock
  # cluster.yaml relies on how kind v0.33.0 resolves hostPath and merges
  # node patches.
  kind=$(kind version)
  if [[ $kind != "kind v0.33.0 "* ]]; then
    echo "cluster.sh: needs kind v0.33.0, not $kind" >&2
    return 1
  fi
  nodes_wait=${DRAVOIP_KIND_NODES_WAIT:-900}
  if [[ ! $nodes_wait =~ ^[0-9]+$ ]]; then
    echo "cluster.sh: DRAVOIP_KIND_NODES_WAIT must be a number of seconds, not $nodes_wait" >&2
    return 1
  fi
  # A failed create deletes the cluster, so never start over one that is
  # there or that another create of the name is making: it may be another
  # run's. Nothing create runs gets a copy of the lock's descriptor.
  # A signal before the network ends create once the running step has ended:
  # a step it left behind could hold the lock.
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  lock=${XDG_RUNTIME_DIR:-/tmp}/dravoip-kind-$1.lock
  exec 7>"$lock"
  if ! flock -n 7; then
    exec 7>&-
    echo "cluster.sh: another create of $1 runs" >&2
    holders "$lock" >&2
    return 1
  fi
  if ! left=$(residue "$1" 7>&-); then
    echo "cluster.sh: cannot list what is left of $1; not creating it" >&2
    return 1
  fi
  if [[ -n $left ]]; then
    echo "cluster.sh: $1 exists; not creating it:" >&2
    explain "$left" 7>&- >&2
    return 1
  fi
  node_image 7>&- || return 1
  # One lock per user: each user's rootless podman has its own database.
  # In a sticky /tmp, another user's file of the same name cannot be opened.
  nodes_lock=${XDG_RUNTIME_DIR:-/tmp}/dravoip-kind-nodes-$(id -u).lock
  if ! { exec 8>"$nodes_lock"; } 2>/dev/null; then
    echo "cluster.sh: cannot open the nodes lock $nodes_lock" >&2
    return 1
  fi
  # kind waits only for the control plane and returns 0 when the wait runs
  # out, so every node's Ready condition is waited for here; 300 s is what
  # K01 on kind used. record runs in a process of its own, so that errexit
  # holds in it. A signal stops the step that runs and deletes the cluster.
  cd "$root"
  cname=$1 cdir=$2 child=
  trap 'stop_create 129' HUP
  trap 'stop_create 130' INT
  trap 'stop_create 143' TERM
  if ! network "$1" 7>&- 8>&- ||
    ! nodes "$1" "$2" ||
    ! in_session "$self" registry "$1" "$2" ||
    ! in_session "$self" prepare "$1" "$2" ||
    ! in_session "$runtime" exec "$1-control-plane" kubectl --kubeconfig /etc/kubernetes/admin.conf \
      wait --for=condition=Ready node --all --timeout=300s ||
    ! in_session "$self" record "$1" "$2"; then
    if ! in_session timeout -s KILL 60 "$self" logs "$1" "$2"; then
      # The timeout of uutils 0.10.0 kills only logs, not what logs started.
      kill -KILL -- "-$child" 2>/dev/null || true
      echo "cluster.sh: $2/failed is not complete" >&2
    fi
    echo "cluster.sh: creating $1 failed; deleting it" >&2
    delete "$1" "$2" 7>&- 8>&- || true
    return 1
  fi
}

# probe prints the port sysctls and the kubelet's cgroup settings and
# flags of the node it runs in. Not read: dash reads one byte at a time, and
# a sysctl file reads empty after its first byte.
# shellcheck disable=SC2016 # expanded in the node
probe='echo "ipLocalPortRange=$(tr "\t" - </proc/sys/net/ipv4/ip_local_port_range)"
echo "ipLocalReservedPorts=$(cat /proc/sys/net/ipv4/ip_local_reserved_ports)"
echo "ipUnprivilegedPortStart=$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start)"
sed -n "s/^\(cgroupDriver\|cgroupRoot\): /\1=/p" /var/lib/kubelet/config.yaml
sed -n "s/^KUBELET_KUBEADM_ARGS=\"\(.*\)\"$/kubeletFlags=\1/p" /var/lib/kubelet/kubeadm-flags.env'

# record NAME DIR writes DIR/cluster.json: the versions, the NodePort range,
# etcd's data dir and its file system, which must be tmpfs, the node image
# (its build record and the digest of the image the nodes run), the SHA-256
# of the config files and, for each node, its image, nodeInfo, Ready
# condition and what probe prints. The node image's archive is the one next
# to its record, where the two are kept, which need not be where they were
# built; its SHA-256 must be the record's. Of the paths on this host only
# the last part is written.
record() {
  local node range etcd fs other used count id archive kept sum kubectl=("$runtime" exec "$1-control-plane" kubectl --kubeconfig /etc/kubernetes/admin.conf)
  range=$("$runtime" exec "$1-control-plane" cat /etc/kubernetes/manifests/kube-apiserver.yaml |
    sed -n 's/^ *- --service-node-port-range=//p')
  etcd=$("$runtime" exec "$1-control-plane" cat /etc/kubernetes/manifests/etcd.yaml | sed -n 's/^ *- --data-dir=//p')
  fs=$("$runtime" exec "$1-control-plane" stat -f -c %T "$etcd")
  if [[ $fs != tmpfs ]]; then
    echo "cluster.sh: etcd keeps its data in $etcd on $fs, not on tmpfs" >&2
    exit 1
  fi
  for node in $(kind get nodes --name "$1"); do
    id=$("$runtime" inspect --format '{{.Image}}' "$node")
    "$runtime" exec "$node" sh -c "$probe" | jq -nR --arg name "$node" --arg imageID "${id#sha256:}" \
      --argjson node "$("${kubectl[@]}" get node "$node" -o json)" \
      '[inputs | capture("^(?<k>[^=]+)=(?<v>.*)") | {(.k): .v}] | add +
        {name: $name, imageID: $imageID, nodeInfo: $node.status.nodeInfo,
         ready: (first($node.status.conditions[]? | select(.type == "Ready")
           | {status, lastTransitionTime}) // null)}'
  done | jq -s 'sort_by(.name)' >"$2/nodes.json"
  count=$(kind get nodes --name "$1" | wc -l)
  if [[ $(jq length "$2/nodes.json") != "$count" ]]; then
    echo "cluster.sh: recorded $(jq length "$2/nodes.json") of $count nodes" >&2
    exit 1
  fi
  node_image
  other=$(jq -r --arg id "$image_id" '.[] | select(.imageID != $id) | "\(.name) runs image \(.imageID), not \($id)"' "$2/nodes.json")
  if [[ -n $other ]]; then
    echo "cluster.sh: $other" >&2
    exit 1
  fi
  kept=${archive:+${KIND_NODE_IMAGE_RECORD%/*}/$archive}
  if [[ -n $kept ]]; then
    sum=$(sha256sum <"$kept")
    if [[ ${sum%% *} != "$(jq -r .archiveSHA256 "$KIND_NODE_IMAGE_RECORD")" ]]; then
      echo "cluster.sh: $kept has SHA-256 ${sum%% *}, not the archiveSHA256 of $KIND_NODE_IMAGE_RECORD" >&2
      exit 1
    fi
  fi
  # docker keeps no digest for an image it built.
  used=
  if [[ $runtime == podman ]]; then used=$(podman image inspect --format '{{.Digest}}' "$image_id"); fi
  # Without the flag, the API server's default range applies.
  jq -n --arg kind "$(kind version)" --arg "$runtime" "$("$runtime" version --format '{{.Client.Version}}')" \
    --arg image "$image" --argjson server "$("${kubectl[@]}" version -o json)" \
    --arg serviceNodePortRange "${range:-30000-32767}" \
    --arg serviceNodePortRangeSource "$([[ -n $range ]] && echo flag || echo default)" \
    --arg etcdDataDir "$etcd" --arg etcdDataFS "$fs" \
    --slurpfile nodes "$2/nodes.json" --slurpfile build "$KIND_NODE_IMAGE_RECORD" \
    --arg record "${KIND_NODE_IMAGE_RECORD##*/}" --arg used "$used" \
    --arg archive "$archive" --arg stateRoot "$(basename "${DRAVOIP_KIND_STATE_ROOT:-}")" \
    --arg cluster "$(sha256sum <"$root/hack/kind/cluster.yaml")" \
    --arg podSecurity "$(sha256sum <"$root/hack/kind/pod-security.yaml")" \
    '$ARGS.named | .server = .server.serverVersion | .nodes = .nodes[0]
      | .nodeImage = ($build[0] | {imageID, digest, archiveSHA256})
        + {archivePath: (if $archive == "" then null else $archive end), record: $record,
           usedDigest: (if $used == "" then null else $used end)}
      | .configs = {"hack/kind/cluster.yaml": ($cluster | split(" ")[0]),
          "hack/kind/pod-security.yaml": ($podSecurity | split(" ")[0])}
      | if $stateRoot == "" then del(.stateRoot) else . end
      | del(.build, .record, .used, .archive, .cluster, .podSecurity)' >"$2/cluster.json"
  rm "$2/nodes.json"
}

# redact takes credentials out of a log: what follows BEGIN PRIVATE KEY on
# its line, JWTs, kubeadm's tokens and certificate keys, Authorization
# headers, a URL's user and password, and each run of 40 or more base64
# characters with upper case, lower case and digits, which hex IDs and
# digests do not have, unless it is a path. A line of base64 alone goes too
# when the line before ended in a redaction. The names of the host and the
# user and paths in /home go as well, as the logs of a CI job are public.
redact() {
  HOST=$(hostname -s) WHO=$(id -un) perl -pe '
    BEGIN {
      @names = map { [qr/(?<![A-Za-z0-9])\Q$_->[0]\E(?![A-Za-z0-9])/i, $_->[1]] } grep { $_->[0] !~ /^(|localhost|root|runner)$/ }
        [$ENV{HOST}, "[host]"], [$ENV{WHO}, "[user]"];
    }
    s/\r?\n\z//;
    my ($head, $rest) = /^(\s*(?:\S+ (?:stdout|stderr) [PF] |\w{3} [ \d]\d [\d:]{8} \S+ \S+: )?\s*)(.*)$/s;
    if ($cut && $rest =~ m{^[A-Za-z0-9+/_=.-]+$}) { $_ = "${head}[redacted]" }
    if ($key) { s/\b[0-9a-f]{64}\b/[redacted]/ }
    $key = /certificate key:\s*$/i;
    s/-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)/[redacted]/g;
    s/eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_.-]+/[redacted]/g;
    s{((?:[A-Za-z0-9+/_-]|\\/){40,}=*)}{
      my $r = $1;
      $r =~ /[a-z]/ && $r =~ /[A-Z]/ && $r =~ /[0-9]/ && $r !~ m{^(?:/[\w-]{1,39}){2,}/?$} ? "[redacted]" : $r
    }gex;
    s/(?:(?<=\\[nrt])|(?<![A-Za-z0-9-]))[a-z0-9]{6}\.[a-z0-9]{16}(?![A-Za-z0-9])/[redacted]/g;
    s/(certificate[- ]?key[^0-9a-f]{1,8})[0-9a-f]{64}/$1\[redacted]/gi;
    s{(token-secret(?:\\?")?:\s*(?:\\?")?)[\w+/=-]+}{$1\[redacted]}gi;
    s{(Authorization(?:\\?")?:\s*(?:\[?\\?")?)[^"\\]+}{$1\[redacted]}gi;
    s{(://)[^\s/"@]*:[^\s/"@]+@}{$1\[redacted]@}g;
    $cut = /\[redacted\]$/;
    s{/home/[^/\s"]+}{[home]}g;
    for my $n (@names) { s/$n->[0]/$n->[1]/g }
    $_ .= "\n"' || echo "cluster.sh: redact failed, so lines are missing"
}

# logs NAME DIR writes to DIR/failed the host's load and IO pressure and,
# from the control plane, the logs of kubelet, containerd, etcd and the API
# server, read side by side. What cannot be read leaves its error there.
logs() {
  local out=$2/failed exec=("$runtime" exec "$1-control-plane") u c
  mkdir -p "$out"
  cat /proc/loadavg /proc/pressure/io >"$out/host.txt" 2>&1 || true
  for u in kubelet containerd; do
    "${exec[@]}" journalctl --no-pager -u "$u" 2>&1 | redact >"$out/$u.log" &
  done
  for c in etcd kube-apiserver; do
    "${exec[@]}" sh -c "tail -n +1 /var/log/pods/kube-system_$c-*/*/*.log" 2>&1 | redact >"$out/$c.log" &
  done
  wait
}

# prepare NAME DIR makes on every node the directory dra-voip-node keeps its
# state in: the chart mounts it as a Directory that must exist.
prepare() {
  local node
  for node in $(kind get nodes --name "$1"); do
    "$runtime" exec "$node" install -d -m 0700 -o root -g root /var/lib/dra-voip
  done
}

# network NAME makes the docker network of cluster NAME, for kind to use,
# with kind's bridge options and with the IPv4 subnet that docker picks as
# a subnet of its own: docker 28 takes --ip, as the demo's call uses it,
# only on such a network. kind's own network on podman is left as it is.
network() {
  local opts=(-d=bridge -o com.docker.network.bridge.enable_ip_masquerade=true) subnet
  [[ $runtime == docker ]] || return 0
  docker network create "${opts[@]}" "$1" >/dev/null &&
    subnet=$(docker network inspect "$1" | jq -er 'first(.[0].IPAM.Config[].Subnet | select(contains(":") | not))') &&
    docker network rm "$1" >/dev/null &&
    docker network create "${opts[@]}" --subnet "$subnet" "$1" >/dev/null
}

# registry NAME DIR starts NAME-registry on the cluster's network, on a free
# port of 127.0.0.1, and has every node's containerd pull localhost:PORT
# from it, as kind's Local Registry guide does.
registry() {
  local node dir
  if ! "$runtime" image inspect "$registry_image" >/dev/null 2>&1; then
    "$root/hack/pull-image.sh" "$runtime" "$registry_image" >/dev/null || return 1
  fi
  "$runtime" run -d --name "$1-registry" --label "dra-voip.kind-registry=$1" --network "$1" \
    -p 127.0.0.1::5000 "$registry_image" >/dev/null
  dir=/etc/containerd/certs.d/localhost:$(port "$1")
  for node in $(kind get nodes --name "$1"); do
    "$runtime" exec "$node" mkdir -p "$dir"
    printf '[host."http://%s:5000"]\n' "$1-registry" | "$runtime" exec -i "$node" cp /dev/stdin "$dir/hosts.toml"
  done
}

# port NAME prints the host port of NAME's registry.
port() {
  local addr
  addr=$("$runtime" port "$1-registry" 5000/tcp)
  echo "${addr##*:}"
}

# residue NAME prints the containers, network, volumes and state directory
# of cluster NAME, and fails if one of the lists fails. kind labels a node's
# volume with the node's name.
residue() {
  local rc=0 nets
  "$runtime" ps -a --filter "label=io.x-k8s.kind.cluster=$1" --format 'container {{.Names}} {{.Status}}' || rc=1
  "$runtime" ps -a --filter "label=dra-voip.kind-registry=$1" --format 'container {{.Names}} {{.Status}}' || rc=1
  # network inspect fails the same for a network that is not there.
  nets=$("$runtime" network ls --format '{{.Name}}') || rc=1
  if grep -qxF -e "$1" <<<"$nets"; then echo "network $1"; fi
  # kind names its nodes' volumes on podman only; docker's go with the node.
  if [[ -n ${DRAVOIP_KIND_STATE_ROOT:-} && -e $DRAVOIP_KIND_STATE_ROOT/$1 ]]; then
    echo "state $DRAVOIP_KIND_STATE_ROOT/$1"
  fi
  if [[ $runtime == podman ]]; then
    podman volume ls --format json | jq -r --arg re "^$1-(control-plane|worker)[0-9]*\$" \
      '.[] | select(.Labels // {} | keys | any(test($re))) | "volume \(.Name)"' || rc=1
  fi
  return "$rc"
}

# explain RESIDUE prints what residue printed, with when each volume was made
# and which containers use it, and how to remove the volumes none uses.
explain() {
  local kind name made users unused=()
  while read -r kind name; do
    if [[ $kind != volume ]]; then
      echo "$kind $name"
      continue
    fi
    made=$(podman volume inspect --format '{{.CreatedAt}}' "$name") || made='at an unknown time'
    if ! users=$(podman ps -a --filter "volume=$name" --format '{{.Names}}'); then
      users='unknown containers'
    elif [[ -z $users ]]; then
      users='no container'
      unused+=("$name")
    fi
    echo "volume $name, made $made, used by ${users//$'\n'/, }"
  done <<<"$1"
  if ((${#unused[@]})); then
    echo "A volume holds a node's /var, with its journal and Pod logs. If no kind still makes this cluster, remove those that no container uses with:"
    echo "podman volume rm ${unused[*]}"
  fi
}

delete() { # NAME DIR
  local try left vol nodes
  for try in 1 2 3 4; do
    if kind delete cluster --name "$1" --kubeconfig "$2/kubeconfig"; then break; fi
    echo "cluster.sh: deleting $1 failed, attempt $try of 4" >&2
    # Under IO load, killed nodes took minutes to exit.
    if ((try < 4)); then
      mapfile -t nodes < <(kind get nodes --name "$1")
      timeout 120 "$runtime" wait "${nodes[@]}" >/dev/null || true
    fi
  done
  # kind removes a node's volume after the node, so a create that failed
  # after removing some nodes leaves their volumes.
  if "$runtime" container inspect "$1-registry" >/dev/null 2>&1; then
    "$runtime" rm -f -v "$1-registry" >/dev/null || true
  fi
  for vol in $(residue "$1" | sed -n 's/^volume //p'); do
    podman volume rm "$vol" >/dev/null || true
  done
  if "$runtime" network inspect "$1" >/dev/null 2>&1; then "$runtime" network rm "$1" >/dev/null || true; fi
  # The node plugin's files belong to ids of the user's namespace, which
  # only podman unshare may remove; what is left shows below as residue.
  if [[ -n ${DRAVOIP_KIND_STATE_ROOT:-} ]]; then podman unshare rm -rf -- "$DRAVOIP_KIND_STATE_ROOT/$1" || true; fi
  if ! left=$(residue "$1"); then
    echo "cluster.sh: cannot list what is left of $1; keeping $2/kubeconfig" >&2
    return 1
  fi
  if [[ -n $left ]]; then
    printf 'cluster.sh: left after deleting %s:\n%s\n' "$1" "$left" >&2
    return 1
  fi
  rm -f "$2/kubeconfig"
}

# pull NODE REF pulls the image REF on NODE and prints what the pull says
# on stderr with the node's name before each line.
pull() {
  "$runtime" exec "$1" crictl pull "$2" 2>&1 >/dev/null | sed "s/^/$1: /" >&2
}

# load NAME IMAGE... pushes each image, named localhost/REPO:TAG, to the
# cluster's registry and prints localhost:PORT/REPO@DIGEST with the digest
# of the manifest the registry holds, which the chart takes. Every node
# pulls it, the nodes side by side, so a node that cannot reach the
# registry fails here, after the other nodes' pulls ended.
load() {
  local img ref name digest node port pulls p failed=0
  port=$(port "$1")
  for img in "${@:2}"; do
    if [[ ! $img =~ ^localhost/([^:@]+):([^:@/]+)$ ]]; then
      echo "cluster.sh: $img is not named localhost/REPO:TAG" >&2
      exit 1
    fi
    ref=${img#localhost/} name=${BASH_REMATCH[1]}
    if [[ $runtime == docker ]]; then
      docker tag "$img" "localhost:$port/$ref"
      docker push "localhost:$port/$ref" >&2
      docker image rm "localhost:$port/$ref" >/dev/null
    else
      podman push --tls-verify=false "$img" "localhost:$port/$ref" >&2
    fi
    if ! digest=$(curl -fsS --head -H "Accept: $manifests" "http://127.0.0.1:$port/v2/$name/manifests/${BASH_REMATCH[2]}" |
      tr -d '\r' | sed -n 's/^docker-content-digest: //Ip') || [[ -z $digest ]]; then
      echo "cluster.sh: the registry has no digest for $img" >&2
      exit 1
    fi
    pulls=()
    for node in $(kind get nodes --name "$1"); do
      pull "$node" "localhost:$port/$name@$digest" &
      pulls+=("$node $!")
    done
    for p in "${pulls[@]}"; do
      if ! wait "${p#* }"; then
        echo "cluster.sh: ${p% *} cannot pull localhost:$port/$name@$digest" >&2
        failed=1
      fi
    done
    if ((failed)); then exit 1; fi
    echo "localhost:$port/$name@$digest"
  done
}

case ${1:-} in
  create | delete | logs | prepare | record | registry) (($# == 3)) ;;
  load) (($# > 2)) ;;
  config) (($# == 2)) ;;
  *) false ;;
esac || {
  echo "usage: $0 create|delete|logs|prepare|record|registry NAME DIR, $0 load NAME IMAGE..., or $0 config NAME" >&2
  exit 2
}
if [[ $runtime != podman && $runtime != docker ]]; then
  echo "cluster.sh: CONTAINER_RUNTIME must be podman or docker, not $runtime" >&2
  exit 2
fi
if [[ -n ${DRAVOIP_KIND_STATE_ROOT:-} && ($runtime != podman || ! $DRAVOIP_KIND_STATE_ROOT =~ ^/[A-Za-z0-9._/-]+$) ]]; then
  echo "cluster.sh: DRAVOIP_KIND_STATE_ROOT needs podman and an absolute path of letters, digits and ._/-, not $DRAVOIP_KIND_STATE_ROOT on $runtime" >&2
  exit 2
fi
if [[ ! $2 =~ ^dravoip-g1-[a-z0-9-]+$ ]]; then
  echo "cluster.sh: cluster name $2 does not start with dravoip-g1-" >&2
  exit 2
fi
if [[ $1 == load ]]; then
  load "${@:2}"
elif [[ $1 == config ]]; then
  config "$2"
else
  mkdir -p "$3"
  "$1" "$2" "$(cd "$3" && pwd)"
fi
