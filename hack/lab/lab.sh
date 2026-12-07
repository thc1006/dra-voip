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


# lab.sh runs the lab tools on the lab host from the development host.
#
#   LAB_HOST=host hack/lab/lab.sh run SUBCOMMAND|g0run ARGS...
#   LAB_HOST=host hack/lab/lab.sh status|cancel JOB_ID
#
# run starts the command as a labctl job on the lab host, then waits for
# it and exits with its status. When ssh drops, the job goes on: lab.sh
# prints its ID and exits 6, and status tells later how it stands. The
# remote command is each argument in POSIX single quotes, which the lab
# host's sh gives back unchanged. LAB_SSH_CONFIG names an ssh config file;
# LAB_REMOTE_PREFIX, for tests only, goes before the remote command.

set -o errexit -o nounset -o pipefail

usage() {
  echo "usage: LAB_HOST=host lab.sh run COMMAND... | status JOB_ID | cancel JOB_ID" >&2
  exit 2
}

# quote prints its arguments for a POSIX shell, each in single quotes.
quote() {
  local a out=
  for a in "$@"; do
    a=${a//\'/\'\\\'\'}
    out+=" '$a'"
  done
  printf '%s' "${out# }"
}

# remote runs labctl with its arguments on the lab host.
remote() {
  local opts=()
  if [[ -n ${LAB_SSH_CONFIG:-} ]]; then
    opts=(-F "$LAB_SSH_CONFIG")
  fi
  ssh "${opts[@]}" "$LAB_HOST" -- "${LAB_REMOTE_PREFIX:-}$(quote dra-voip-lab/bin/current/labctl "$@")"
}

if (($# < 1)) || [[ -z ${LAB_HOST:-} ]]; then
  usage
fi
cmd=$1
shift
state=dra-voip-lab
case $cmd in
run)
  (($# >= 1)) || usage
  rc=0
  out=$(remote job start -state "$state" -- "$@") || rc=$?
  if ((rc == 255)); then
    echo "lab.sh: ssh dropped while starting the job; whether it started is unknown: labctl job status on the lab host" >&2
    exit 6
  elif ((rc)); then
    exit "$rc"
  fi
  id=${out#job }
  [[ $out == "job "* && -n $id ]] || { echo "lab.sh: job start printed: $out" >&2; exit 1; }
  echo "job $id" >&2
  remote job wait -state "$state" "$id" || rc=$?
  if ((rc == 255)); then
    echo "lab.sh: ssh dropped; job $id goes on, its state is unknown here: lab.sh status $id" >&2
    exit 6
  fi
  exit "$rc"
  ;;
status | cancel)
  (($# == 1)) || usage
  remote job "$cmd" -state "$state" "$1"
  ;;
*) usage ;;
esac
