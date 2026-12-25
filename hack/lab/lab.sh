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
#   LAB_HOST=host hack/lab/lab.sh push
#   LAB_HOST=host hack/lab/lab.sh run SUBCOMMAND|g0run ARGS...
#   LAB_HOST=host hack/lab/lab.sh status|cancel JOB_ID
#
# push builds the lab tools with make lab-tools, among them those a G0b
# run puts on a VM and archive-suite.sh, which archives a G0b suite on
# the lab host, and copies each file to its final path in a new
# dra-voip-lab/bin/<commit>.XXXXXX on the lab host, checks the
# copies by sha256, and only then points dra-voip-lab/bin/current at
# them. A dirty work tree is refused unless LAB_ALLOW_DIRTY=1, which goes
# to a new <commit>-dirty.XXXXXX. Earlier directories stay: a job started
# before a push runs the tools of the directory current named then.
#
# run starts the command as a labctl job on the lab host, then waits for
# it and exits with its status. When ssh drops, the job goes on: lab.sh
# prints its ID and exits 6, and status tells later how it stands. The
# remote command is each argument in POSIX single quotes, which the lab
# host's sh gives back unchanged. LAB_SSH_CONFIG names an ssh config file;
# LAB_REMOTE_PREFIX, for tests only, goes before the remote command.

set -o errexit -o nounset -o pipefail

usage() {
  echo "usage: LAB_HOST=host lab.sh push | run COMMAND... | status JOB_ID | cancel JOB_ID" >&2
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

opts=()
if [[ -n ${LAB_SSH_CONFIG:-} ]]; then
  opts=(-F "$LAB_SSH_CONFIG")
fi

# rsh runs its arguments as one command on the lab host.
rsh() {
  ssh "${opts[@]}" "$LAB_HOST" -- "${LAB_REMOTE_PREFIX:-}$(quote "$@")"
}

# remote runs labctl with its arguments on the lab host.
remote() {
  rsh dra-voip-lab/bin/current/labctl "$@"
}

# push builds the lab tools and puts them on the lab host file by file.
push() {
  local root commit changes dest f
  root=${LAB_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}
  cd "$root"
  commit=$(git rev-parse --verify 'HEAD^{commit}')
  [[ $commit =~ ^[0-9a-f]{64}$ ]] || { echo "lab.sh: commit $commit is not a SHA-256 object ID" >&2; exit 1; }
  dest=$commit
  changes=$(git status --porcelain)
  if [[ -n $changes ]]; then
    [[ ${LAB_ALLOW_DIRTY:-} == 1 ]] || { echo "lab.sh: the work tree has changes; LAB_ALLOW_DIRTY=1 pushes them" >&2; exit 1; }
    dest=$commit-dirty
  fi
  "${MAKE:-make}" lab-tools >&2
  # The scripts below run on the lab host, with their own arguments.
  # A failed push, even of the same commit, must not change the files
  # current names, so each push copies into a new directory. A new lab
  # host has no dra-voip-lab yet, nor the images directory of its guide.
  # shellcheck disable=SC2016
  dest=$(rsh sh -c 'umask 077 && mkdir -p dra-voip-lab/bin dra-voip-lab/images && mktemp -d "$1.XXXXXX"' sh "dra-voip-lab/bin/$dest")
  dest=${dest##*/}
  local files=(labctl g0run probe resp nftclock pidwatch ngquery injector resetprobe archive-suite.sh)
  for f in "${files[@]}"; do
    scp -q "${opts[@]}" "_output/lab/bin/$f" "$LAB_HOST:dra-voip-lab/bin/$dest/$f"
  done
  local want got
  want=$(cd _output/lab/bin && sha256sum "${files[@]}")
  # shellcheck disable=SC2016
  got=$(rsh sh -c 'cd "$1" && shift && for f; do [ -x "$f" ] || exit 1; done && sha256sum "$@"' sh "dra-voip-lab/bin/$dest" "${files[@]}")
  [[ $got == "$want" ]] || { echo "lab.sh: the copies on $LAB_HOST differ from the build" >&2; exit 1; }
  # shellcheck disable=SC2016
  rsh sh -c 'ln -sfn "$1" dra-voip-lab/bin/current.new && mv -T dra-voip-lab/bin/current.new dra-voip-lab/bin/current' sh "$dest"
  echo "dra-voip-lab/bin/current is $dest" >&2
}

if (($# < 1)) || [[ -z ${LAB_HOST:-} ]]; then
  usage
fi
cmd=$1
shift
state=dra-voip-lab
case $cmd in
push)
  (($# == 0)) || usage
  push
  ;;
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
