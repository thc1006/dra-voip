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

# Usage: Q01_VARIANT=audit LAB_STATE=DIR STAGE=DIR test/e2e/g3/q01lab.sh OUT_DIR
#
# Q01, the lab checks of the quiet window before a block is Available.
# audit runs the stage's resetprobe as root on worker-a and worker-b and
# keeps what it prints in OUT_DIR/reset-WORKER.json: whether audit is on,
# and which records of the three nftables resets that keep a counter's
# handle reached the audit log. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge Q01 OUT_DIR reads.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"
variant=${Q01_VARIANT:-}
[[ $variant == audit ]] || { echo "q01lab.sh: Q01_VARIANT is $variant, not audit" >&2 && exit 2; }

# probe runs resetprobe on worker $1 at $2.
probe() {
  log "resetprobe on $1"
  put "$2" "$stage/bin/resetprobe" /tmp/resetprobe
  on "$2" 'sudo /tmp/resetprobe' >"$out/reset-$1.json"
}

probe worker-a "$a"
probe worker-b "$b"
log "done"
