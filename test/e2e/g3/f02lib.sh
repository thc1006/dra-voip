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

# F02's steps that need only kubectl, sourced by test/e2e/g3/f02.sh on
# kind and by its lab driver, and f02_faults for the lab drivers. The
# driver gives kubectl, out, ns, worker (worker-a), worker2, stage for
# f02_faults, and the functions step, fail, wait_for, add_relay, claim,
# mark, and kubelet_signal SIGNAL for kubelet on worker-a.

# shellcheck disable=SC2154 # the driver sets them
watchers=()

# f02_timed FILE ARGS... writes the events of kubectl get ARGS --watch to
# FILE, each on one line after the UTC time it came, as the judges read
# them.
f02_timed() {
  local f=$1
  shift
  ("${kubectl[@]}" get "$@" --watch --output-watch-events -o json | jq -c --unbuffered . |
    while IFS= read -r l; do printf '%s %s\n' "$(date -u +%FT%T.%NZ)" "$l"; done) >"$f" &
  watchers+=("$!")
}

f02_watches() {
  f02_timed "$out/node-watch.json" nodes --field-selector "metadata.name=$worker"
  f02_timed "$out/pods-watch.json" pods -n "$ns"
  f02_timed "$out/claims-watch.json" resourceclaims -n "$ns"
  f02_timed "$out/slices-watch.json" resourceslices
  f02_timed "$out/relayepochs-watch.json" relayepochs
}

# f02_unwatch stops the watches; watch-whole says that all ran until now.
# A second call, as from an exit trap, does nothing.
f02_unwatch() {
  ((${#watchers[@]})) || return 0
  local p whole=1
  for p in "${watchers[@]}"; do
    kill -0 "$p" 2>/dev/null || whole=
  done
  if [[ -n $whole ]]; then touch "$out/watch-whole"; fi
  for p in "${watchers[@]}"; do
    kill $(pgrep -P "$p") "$p" 2>/dev/null || true
  done
  watchers=()
}

# f02_expanded STEP... fails unless the watches ran until f02_unwatch and
# OUT_DIR/expansion.json has each STEP.
f02_expanded() {
  [[ -e $out/watch-whole ]] || fail "a watch stopped before f02_unwatch"
  jq -e '$ARGS.positional - keys == []' --args "$@" <"$out/expansion.json" >/dev/null ||
    fail "expansion.json lacks one of $*"
}

# f02_faults ARGS... starts the stage's g0run faults with ARGS in its own
# session, where a signal to the run's group cannot reach it: the exit
# trap stops it once, and a second signal would cut its teardown short.
# A signal that comes before cut holds its pid is sent again after.
f02_faults() {
  local held=
  trap 'held=INT' INT; trap 'held=TERM' TERM; trap 'held=HUP' HUP
  setsid "$stage/bin/g0run" faults "$@" >"$out/faults.txt" 2>&1 &
  # shellcheck disable=SC2034 # the drivers' exit traps read it
  cut=$!
  trap - INT TERM HUP
  if [[ -n $held ]]; then kill -s "$held" $$; fi
}

as_controller() {
  "${kubectl[@]}" --as=system:serviceaccount:dra-voip-system:voip-controller "$@"
}

# f02_pod NAME [NODE] prints Pod NAME with relay-b's spec, held to
# worker-a and tolerating its taints; with NODE it is bound there, past
# the scheduler.
f02_pod() {
  "${kubectl[@]}" get -n "$ns" pod relay-b -o json | jq --arg n "$1" --arg w "$worker" --arg node "${2:-}" '
    def api: map(select(.name | startswith("kube-api-access-") | not));
    {apiVersion: "v1", kind: "Pod", metadata: {name: $n, namespace: .metadata.namespace, annotations: .metadata.annotations},
     spec: (.spec | del(.nodeName) | .volumes = (.volumes // [] | api) |
       .containers |= map(.volumeMounts = (.volumeMounts // [] | api)) |
       (if .initContainers then .initContainers |= map(.volumeMounts = (.volumeMounts // [] | api)) else . end) |
       .affinity = {nodeAffinity: {requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [
         {matchFields: [{key: "metadata.name", operator: "In", values: [$w]}]}]}}} |
       .tolerations = [(.tolerations // [])[], ("unreachable", "not-ready", "out-of-service" |
         {key: ("node.kubernetes.io/" + .), operator: "Exists"})] |
       if $node == "" then . else .nodeName = $node end)}'
}

# allocated POD: the claim of POD has an allocation.
allocated() {
  claim "$ns" "$1" | jq -e '.status.allocation != null'
}

# f02_control makes f02-control while kubelet on worker-a is stopped,
# records its claim's allocation, deletes it and lets kubelet go on, all
# within 40 s so that the Node stays Ready.
f02_control() {
  step "the control"
  kubelet_signal STOP
  mark stop
  f02_pod f02-control | as_controller create -f -
  wait_for 30 "the control's allocation" allocated f02-control
  "${kubectl[@]}" get -n "$ns" pod f02-control -o json >"$out/control-pod.json"
  claim "$ns" f02-control >"$out/control-claim.json"
  "${kubectl[@]}" delete -n "$ns" pod f02-control --wait=false
  kubelet_signal CONT
  mark thaw
}

# f02_relays starts relay-b on worker2, the source of the Pods' spec, and
# relay-a on worker-a, and records relay-a and its claim.
f02_relays() {
  step "relay-b and relay-a"
  # voip-controller on worker-a would be cut off too, or reach the API
  # server through a path the cut misses. One held on cp stays there:
  # the cut never takes cp, and a merge patch would keep cp's selector.
  if ! "${kubectl[@]}" get -n dra-voip-system deployment voip-controller -o json |
    jq -e '.spec.template.spec.nodeSelector // {} | has("node-role.kubernetes.io/control-plane")' >/dev/null; then
    "${kubectl[@]}" patch -n dra-voip-system deployment voip-controller --type=merge \
      -p "{\"spec\": {\"template\": {\"spec\": {\"nodeSelector\": {\"kubernetes.io/hostname\": \"$worker2\"}}}}}"
    "${kubectl[@]}" rollout status -n dra-voip-system deployment voip-controller --timeout=180s
  fi
  add_relay "$ns" relay-b "$worker2"
  "${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-b --timeout=300s
  f02_control
  add_relay "$ns" relay-a "$worker"
  "${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-a --timeout=300s
  "${kubectl[@]}" get -n "$ns" pod relay-a -o json >"$out/relay-a-before.json"
  claim "$ns" relay-a >"$out/claim-before.json"
  # The cut must find the block published with its taint; it may come
  # some seconds after relay-a is Ready.
  wait_for 120 "relay-a's block published with a taint" tainted
}

# tainted: relay-a's block is published with a taint.
tainted() {
  "${kubectl[@]}" get resourceslices -o json | jq -e --arg d "$(jq -r '.status.allocation.devices.results[0].device' "$out/claim-before.json")" \
    'any(.items[].spec.devices[]?; .name == $d and (.taints // [] | length > 0))'
}

# f02_listed SINCE [PIDS]: the heartbeat, read with the driver's serial_log,
# listed a voip-relay after SINCE, a UTC time as the heartbeat has it, or
# what the regular expression PIDS matches.
f02_listed() {
  serial_log | awk -v since="$1" -v pids="${2:-=[0-9]}" '$1 == "g3-heartbeat" && $2 > since && $3 ~ pids { n++ } END { exit !n }'
}

# f02_probes lists relay-n for worker-a and the probe PROBE, a Pod with
# the control's spec, waits 60 s and records them.
f02_probes() {
  step "the scheduler layer"
  if ! "${kubectl[@]}" get -n "$ns" relay relay-n >/dev/null 2>&1; then add_relay "$ns" relay-n "$worker"; fi
  f02_pod "$1" | as_controller create -f -
  sleep 60
  "${kubectl[@]}" get -n "$ns" pod relay-n -o json >"$out/relay-n.json"
  "${kubectl[@]}" get -n "$ns" pod "$1" -o json >"$out/${1#f02-}-pod.json"
  claim "$ns" "$1" >"$out/${1#f02-}-claim.json" || true
}

# f02_unprobe deletes relay-n, its Pod and the probes, before the cut
# ends. A deleted Relay leaves its Pod, which would take relay-a's block
# once it is free, so this waits up to 60 s for that Pod to be gone.
f02_unprobe() {
  "${kubectl[@]}" delete -n "$ns" relay relay-n --ignore-not-found --wait=false
  "${kubectl[@]}" delete -n "$ns" pod relay-n f02-probe f02-probe2 --ignore-not-found --wait=false
  local end=$((SECONDS + 60))
  while ! pod_gone relay-n && ((SECONDS < end)); do sleep 2; done
}

# pod_gone POD: the API server answers that POD does not exist in ns; an
# error is no such answer.
pod_gone() {
  local o
  o=$("${kubectl[@]}" get -n "$ns" pod "$1" --ignore-not-found -o name --request-timeout=30s) && [[ -z $o ]]
}

# notready: cp sees worker-a not Ready.
notready() {
  "${kubectl[@]}" get node "$worker" -o json | jq -e '.status.conditions[] | select(.type == "Ready") | .status != "True"'
}

# evicted: relay-a's Pod has a deletionTimestamp.
evicted() {
  "${kubectl[@]}" get -n "$ns" pod relay-a -o json | jq -e '.metadata.deletionTimestamp != null'
}

# f02_step VARIANT makes the variant's API step inside the cut.
f02_step() {
  local c
  case $1 in
    force-delete | pod) "${kubectl[@]}" delete -n "$ns" pod relay-a --grace-period=0 --force ;;
    claim)
      c=$(jq -r .metadata.name "$out/claim-before.json")
      "${kubectl[@]}" delete -n "$ns" resourceclaim "$c" --wait=false
      "${kubectl[@]}" patch -n "$ns" resourceclaim "$c" --type=merge -p '{"metadata": {"finalizers": null}}'
      ;;
    node-deleted) "${kubectl[@]}" delete node "$worker" ;;
    out-of-service) "${kubectl[@]}" taint node "$worker" node.kubernetes.io/out-of-service=nodeshutdown:NoExecute ;;
  esac
  mark variant-step
}

# f02_target makes f02-target bound to worker-a and has f02-binder, of
# f02-binder.yaml, write relay-a's allocation into its claim.
f02_target() {
  step "the driver layer"
  f02_pod f02-target "$worker" | as_controller create -f -
  wait_for 60 "f02-target's claim" claim "$ns" f02-target
  "${kubectl[@]}" patch -n "$ns" resourceclaim "$(claim "$ns" f02-target | jq -r .metadata.name)" \
    --as=system:serviceaccount:f02-binder:f02-binder --subresource=status --type=merge \
    -p "$(jq -c '{status: {allocation: .status.allocation}}' "$out/claim-before.json")"
  claim "$ns" f02-target >"$out/target-claim.json"
}

# f02_ended: relay-a's Pod is gone and its RelayEpoch has an end reason.
f02_ended() {
  pod_gone relay-a &&
    "${kubectl[@]}" get relayepochs -o json | jq -e --arg c "$(jq -r .metadata.uid "$out/claim-before.json")" \
      'any(.items[]; .spec.claimUID == $c and (.status.node.endReason // "") != "")'
}

# f02_restore undoes the run's changes to the cluster, also after a
# failed step, and names in a step what it left.
f02_restore() {
  local err left=
  f02_unwatch
  kubelet_signal CONT || true
  # kubectl has no request timeout here, and an exit trap may ignore Ctrl-C.
  # Most variants set no taint, and a deleted Node has none.
  if ! err=$("${kubectl[@]}" taint node "$worker" node.kubernetes.io/out-of-service- --request-timeout=30s 2>&1) &&
    [[ $err != *"not found"* ]]; then
    echo "$err" >&2
    left+=", the out-of-service taint on $worker"
  fi
  "${kubectl[@]}" delete --ignore-not-found --request-timeout=30s --timeout=60s -f "$root/test/e2e/g3/f02-binder.yaml" ||
    left+=", f02-binder"
  if [[ -n $left ]]; then step "left on the cluster:${left#,}"; fi
}

# f02_collect keeps what the judges read at the end of the run.
f02_collect() {
  step "collect"
  "${kubectl[@]}" get -n "$ns" events -o json >"$out/events-after.json"
  "${kubectl[@]}" get relayepochs -o json >"$out/relayepochs-after.json"
  "${kubectl[@]}" get blockquarantines -o json >"$out/bq-after.json"
  "${kubectl[@]}" get endpointownerships -o json >"$out/eo-after.json"
  "${kubectl[@]}" get -n "$ns" pod f02-target -o json >"$out/target-pod.json" || true
}
