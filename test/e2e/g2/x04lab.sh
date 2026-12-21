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

# Usage: X04_VARIANT=VARIANT [X04_CAP=SECONDS] test/e2e/g2/x04lab.sh OUT_DIR
#
# X04's and M12's lab driver, which the G3 runner starts after
# hack/lab/g3.sh installed the G2 path with two blocks of 4 media ports
# on worker-a. It runs the steps that x04 steps VARIANT prints, in order,
# each the function row_STEP of x04lib.sh. Each wait ends after X04_CAP
# seconds, 120 unless set.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"
# shellcheck source=test/e2e/g2/x04lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/x04lib.sh"

list=$("$STAGE/bin/x04" steps "${X04_VARIANT:?}")
mapfile -t steps <<<"$list"
drv_up
for s in "${steps[@]}"; do
  step "row $s"
  "row_$s"
done
step "done"
