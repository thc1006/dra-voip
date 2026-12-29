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

# shellcheck shell=bash

# kubevoip.sh installs KubeVoIP on the lab beside dra-voip, for B02 and
# B03, and records it. A script sources it after lib.sh. It takes the
# images, the chart and MetalLB's manifest from the stage, where
# g2stage.sh -kubevoip put them, and its objects from
# deployments/baselines.

# lib.sh and its caller set the variables; wait_for expands its command.
# shellcheck disable=SC2016,SC2154
kv_deploy=$(dirname "${BASH_SOURCE[0]}")/../../deployments/baselines
# shellcheck source=deployments/baselines/pins.sh
. "$kv_deploy/pins.sh"
kv_ns=kubevoip
# Addresses of lab-media that no VM has, for the Services.
kv_pool=10.77.0.240-10.77.0.247
# Keeps KubeVoIP's Pods off a worker while others are placed.
kv_taint=dravoip.test/kubevoip:NoSchedule

# kv_image prints the name on the lab of the image of pins.sh $1, as
# g2stage.sh gives it.
kv_image() {
  local n=${1%@*}
  n=${n#*/}
  echo "localhost/dra-voip/${n//\//-}"
}

# kv_metallb installs MetalLB with the pool kv_pool.
kv_metallb() {
  local img pin=()
  log "MetalLB"
  for img in "${metallb_images[@]}"; do pin+=(-e "s|image: ${img%@*}\$|image: $(kv_image "$img")|"); done
  sed "${pin[@]}" "$stage/kubevoip/metallb-native.yaml" >"$out/kubevoip/metallb.yaml"
  k apply -f "$out/kubevoip/metallb.yaml" >/dev/null
  k -n metallb-system rollout status deployment/controller --timeout=300s
  k -n metallb-system rollout status daemonset/speaker --timeout=300s
  sed "s|POOL|$kv_pool|" "$kv_deploy/metallb/l2.yaml" >"$out/kubevoip/l2.yaml"
  # The pool goes through MetalLB's webhook, which may not serve yet.
  wait_for 120 'k apply -f "$out/kubevoip/l2.yaml"'
}

# kv_install MODE installs MetalLB and KubeVoIP with its gateway, the UAs
# as its SIP users and its relays of 256 media ports, and waits until each
# is Ready. In MODE service that is two relays in KubeVoIP's Service mode,
# and in hostnetwork one on worker-a's network: worker-b is tainted while
# it is placed. There RTPengine binds to its node's address, the one on
# lab-mgmt, so that is the address it advertises.
kv_install() {
  local op kam rtp
  mkdir -p "$out/kubevoip"
  kv_metallb
  log "KubeVoIP, $1"
  op=$(kv_image "${kv_images[0]}") kam=$(kv_image "${kv_images[1]}") rtp=$(kv_image "${kv_images[2]}")
  helm install kubevoip "$stage/kubevoip/kubevoip-$kv_version.tgz" --kubeconfig "$kc" --namespace "$kv_ns" --create-namespace --wait --timeout 5m \
    --set "image.repository=${op%:*},image.tag=${op##*:}" --set "kamailioImage.repository=${kam%:*},kamailioImage.tag=${kam##*:}" \
    --set "rtpengineImage.repository=${rtp%:*},rtpengineImage.tag=${rtp##*:}" >"$out/kubevoip/helm.txt"
  if [[ $1 == hostnetwork ]]; then
    k taint node worker-b "$kv_taint"
    sed -e "s|image: .*|image: $rtp|" -e 's/end: 22007/end: 22255/' -e "s|WORKER|$a|" \
      "$kv_deploy/kubevoip/relay-hostnetwork.yaml" >"$out/kubevoip/relay.yaml"
  else
    sed -e "s|image: .*|image: $rtp|" -e 's/end: 22015/end: 22511/' "$kv_deploy/kubevoip/relay.yaml" >"$out/kubevoip/relay.yaml"
  fi
  k apply -n "$kv_ns" -f "$out/kubevoip/relay.yaml"
  k wait -n "$kv_ns" --for=condition=Ready mediarelay/relay --timeout=300s
  [[ $1 != hostnetwork ]] || k taint node worker-b "$kv_taint-"
  k apply -n "$kv_ns" -f "$kv_deploy/kubevoip/gateway.yaml"
  k wait -n "$kv_ns" --for=condition=Ready sipgateways,callscopes,dialpolicies,sipusers,callroutes --all --timeout=300s
}

# kv_login puts into login the options with which sipcase lab registers
# its UAs at KubeVoIP's gateway.
# shellcheck disable=SC2034 # the driver reads login
kv_login() {
  local ip pw
  ip=$(k get -n "$kv_ns" sipgateway home -o jsonpath='{.status.resolvedAddress}')
  pw=$(k get -n "$kv_ns" secret sip -o jsonpath='{.data.password}' | base64 -d)
  [[ -n $ip && -n $pw ]] || { log "KubeVoIP's gateway has no address or its users no password"; return 1; }
  login=(-registrar "$ip" -realm home -password "$pw")
}

# kv_gateway N holds when the gateway's configuration has N relays.
kv_gateway() {
  k get -n "$kv_ns" configmap home-sip-gateway-config -o json |
    jq -e --argjson n "$1" '[.data["kamailio.cfg"] | scan("relay-rtpengine-([0-9]+)\\.")[0]] | unique | length == $n'
}

# kv_replicas N holds when kv_gateway N does, and each Deployment of
# KubeVoIP runs only Pods of its last version, all available.
kv_replicas() {
  kv_gateway "$1" &&
    k get -n "$kv_ns" deployments -o json | jq -e --argjson n "$1" '
      ([.items[] | select(.metadata.name | startswith("relay-rtpengine-"))] | length) == $n and
      all(.items[]; .spec.replicas as $r | .metadata.generation as $g | .status |
        .observedGeneration == $g and .replicas == $r and .updatedReplicas == $r and .availableReplicas == $r)'
}

# kv_proxy prints the mode of kube-proxy on the worker at $1 and its
# metrics, which count and time its syncs of the Services.
kv_proxy() {
  on "$1" 'm=http://127.0.0.1:10249 && curl -fsS -m 10 $m/proxyMode && echo && curl -fsS -m 10 $m/metrics' </dev/null
}

# kv_record writes KubeVoIP's objects and the logs of its Pods and of
# kube-proxy into $1. A Pod whose container has not started has no log.
kv_record() {
  local p pods rc=0
  mkdir -p "$1"
  k get -n "$kv_ns" mediarelays,sipgateways,sipusers,callroutes,deployments,services,endpointslices,pods,events -o json >"$1/objects.json" || rc=1
  k logs -n kube-system -l k8s-app=kube-proxy --prefix --tail=-1 >"$1/kube-proxy.log" || rc=1
  pods=$(k get pods -n "$kv_ns" -o json) || rc=1
  for p in $(jq -r '.items[] | select(any(.status.containerStatuses[]?; .containerID)) | .metadata.name' <<<"$pods"); do
    k logs -n "$kv_ns" "$p" >"$1/$p.log" || rc=1
  done
  return "$rc"
}
