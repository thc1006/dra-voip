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

# relay_ident, run in bash on a node, prints for relay container $1 the
# PID and start ticks of voip-relay and of its child RTPengine, and the
# inode of voip-relay's UDP socket, the gate. It prints "relay exited"
# when the container has no process. A failed read returns non-zero.
relay_ident() {
  local pid st f kids c comm socks fd udp lines inode
  pid=$(crictl inspect -o go-template --template "{{.info.pid}}" "$1") || return
  # An exited container's PID is 0.
  if [[ ! -e /proc/$pid ]]; then
    echo "relay exited"
    return
  fi
  read -r st <"/proc/$pid/stat" || return
  read -ra f <<<"${st##*) }"
  echo "relay $pid ${f[19]}"
  kids=$(cat /proc/"$pid"/task/*/children) || return
  for c in $kids; do
    read -r comm <"/proc/$c/comm" || return
    [[ $comm == rtpengine ]] || continue
    read -r st <"/proc/$c/stat" || return
    read -ra f <<<"${st##*) }"
    echo "rtpengine $c ${f[19]}"
  done
  socks=" "
  for fd in /proc/"$pid"/fd/*; do
    if [[ $(readlink "$fd") =~ ^socket:\[([0-9]+)\]$ && $socks != *" ${BASH_REMATCH[1]} "* ]]; then socks+="${BASH_REMATCH[1]} "; fi
  done
  # The kernel lists the table a page at a time, so a socket opened or
  # closed between two reads can hide or repeat a line: take three reads.
  udp=" "
  for _ in 1 2 3; do
    lines=$(<"/proc/$pid/net/udp") || return
    while read -r _ _ _ _ _ _ _ _ _ inode _; do udp+="$inode "; done <<<"$lines"
  done
  for inode in $socks; do
    if [[ $udp == *" $inode "* ]]; then echo "gate $inode"; fi
  done
}
