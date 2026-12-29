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

# Usage: X04_VARIANT=VARIANT [X04_CAP=SECONDS] [X04_LIMIT=TIME] [X04_EXIT=TIME]
#   test/e2e/g2/x04lab.sh OUT_DIR
#
# X04's and M12's lab driver, which the G3 runner starts after
# hack/lab/g3.sh installed the G2 path with two blocks of 4 media ports
# on worker-a. It runs the steps that x04 steps VARIANT prints, in order,
# each the function row_STEP of x04lib.sh. Each wait ends after X04_CAP
# seconds, 120 unless set. The driver gets TERM after X04_LIMIT, 30m, and
# it and all it started KILL X04_EXIT, 7m, after a TERM, before the
# runner's 8 min to stop are over. In a formal run, or a check with
# X04_NETEM=1, labcap puts the formal runs' netem on the RTP ports that
# x04 uas prints, those of the variant's calls.

set -o errexit -o nounset -o pipefail

if [[ -z ${X04_TIMED:-} ]]; then
  X04_TIMED=1 exec timeout -v -k "${X04_EXIT:-7m}" "${X04_LIMIT:-30m}" "$0" "$@"
fi

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
# shellcheck source=test/e2e/g2/x04lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/x04lib.sh"

list=$("$STAGE/bin/x04" steps "${X04_VARIANT:?}")
mapfile -t steps <<<"$list"
if [[ ${G3_PURPOSE:-} == formal || -n ${X04_NETEM:-} ]]; then
  uas=$("$STAGE/bin/x04" uas "$X04_VARIANT")
  # shellcheck disable=SC2034 # drv_up reads it
  drv_labcap=(-netem "${uas//$'\n'/,}")
fi
drv_up
for s in "${steps[@]}"; do
  step "row $s"
  "row_$s"
done
step "done"
