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

# Usage: hack/lab/previous-logs.sh OUT_DIR KUBECTL [ARG...]
#
# Saves, with the command KUBECTL ARG..., the log of the container before
# the current one of each container that restarted outside the kube-*
# namespaces, as OUT_DIR/NAMESPACE-POD-CONTAINER-N.log for its restart N.
# Init containers are left out.
# OUT_DIR/restarts.txt has a line for each with the log's name, or why
# there is none; it is empty when no container restarted. The part of a
# log that was read before an error is kept as LOG.part. A second call
# with the same OUT_DIR keeps the logs of the first. A file gets its name
# once it is whole, so a call that is killed leaves no restarts.txt.

set -o errexit -o nounset -o pipefail

out=$1
shift
mkdir -p "$out"
rm -f "$out/restarts.txt"
restarted=$("$@" get pods -A -o json | jq -r '.items[] | select(.metadata.namespace | startswith("kube-") | not) |
  .metadata as $m | .status.containerStatuses[]? | select(.restartCount > 0) |
  "\($m.namespace) \($m.name) \(.name) \(.restartCount)"')
while read -r ns pod container n; do
  [[ -n $ns ]] || continue
  f=$ns-$pod-$container-$n.log
  got=$f tmp=$out/$f.tmp
  if [[ ! -e $out/$f ]]; then
    if err=$("$@" logs -n "$ns" "$pod" -c "$container" --previous 2>&1 >"$tmp" </dev/null); then
      # kubelet can end what it read with why it read no more, with exit
      # status 0. That has no newline, nor has a line that the container was
      # killed in.
      err=
      if [[ $(tail -c 1 "$tmp" | wc -l) == 0 ]]; then
        err=$(tail -n 1 "$tmp")
        err=${err:-it is empty}
      fi
    else
      err=${err:-kubectl gave no reason}
    fi
    if [[ -n $err ]]; then
      got="no log: ${err//$'\n'/ }"
      # An earlier call may have read more.
      had=0
      [[ ! -e $out/$f.part ]] || had=$(wc -l <"$out/$f.part")
      if (($(wc -l <"$tmp") > had)); then
        mv "$tmp" "$out/$f.part"
      else
        rm "$tmp"
      fi
      [[ ! -e $out/$f.part ]] || got+="; what came before is in $f.part"
    else
      mv "$tmp" "$out/$f"
    fi
  fi
  echo "$ns/$pod $container restarted $n times: $got"
done <<<"$restarted" >"$out/restarts.txt.tmp"
mv "$out/restarts.txt.tmp" "$out/restarts.txt"
