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

# The load generator of the kind jobs, after the functions of
# test/e2e/g2/lib.sh, which the caller sources first: SIPp's UAS and UAC
# in two containers of the SIPp image on the cluster's network, one CPU
# each, with their files in OUT_DIR/load.

# shellcheck disable=SC2154 # test/e2e/g2/lib.sh sets runtime, name, root, out and cp_ip
sipp=localhost/dra-voip/sipp:v3.8.1

# sipp_ua NAME IP ARG... runs SIPp with ARGs at IP, its output in
# OUT_DIR/load/NAME.out; last_look stops it if the run stops.
sipp_ua() {
  "$runtime" run --rm --name "dravoip-genload-$1-$$" --network "$name" --ip "$2" --cpus 1 \
    -v "$root/test/e2e/g2/load:/load:ro" -v "$out/load:/out" -w /out "$sipp" \
    sipp -i "$2" -p 5060 -nostdin -trace_err -error_file "$1.err" "${@:3}" >"$out/load/$1.out" 2>&1 &
  placing+=("$!")
  loading+=("$!")
}

# load_start UAC UAS PREFIX RATE starts the UAS at address UAS and the UAC
# at UAC, which calls it through Kamailio RATE times a second, each call
# held 2 s and without RTP, with Call-IDs PREFIX and a number.
load_start() {
  "$runtime" image inspect "$sipp" >/dev/null || fail "image $sipp is missing; run hack/build-images.sh sipp"
  mkdir -m 0777 "$out/load"
  echo "$3" >"$out/load/prefix.txt"
  loading=()
  sipp_ua uas "$2" -sf /load/uas.xml
  sipp_ua uac "$1" "$cp_ip:5060" -sf /load/uac.xml -key callee "$2:5060" -set media 0 \
    -cid_str "$3%u@%s" -r "$4" -rp 1000 -d 2000 -trace_stat -stf stat.csv -fd 1
}

# load_stop stops new calls, waits for the UAC to end its calls, then ends
# the UAS, which has none left to wait for. OUT_DIR/load/rc.txt gets their
# exit codes; uacrc is the UAC's.
load_stop() {
  local uasrc q keep=()
  "$runtime" kill --signal USR1 "dravoip-genload-uac-$$"
  wait "${loading[1]}" && uacrc=0 || uacrc=$?
  "$runtime" kill --signal TERM "dravoip-genload-uas-$$"
  wait "${loading[0]}" && uasrc=0 || uasrc=$?
  for q in "${placing[@]}"; do
    [[ " ${loading[*]} " == *" $q "* ]] || keep+=("$q")
  done
  placing=("${keep[@]}")
  echo "uac $uacrc uas $uasrc" >"$out/load/rc.txt"
}
