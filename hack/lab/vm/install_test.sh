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

# Usage: hack/lab/vm/install_test.sh
#
# Runs install.sh against a fake root with DRAVOIP_ROOT. PATH holds only
# fakes, which append their argv to one log, and links to plain file tools,
# so a command without a fake fails instead of changing this machine. Each
# run starts in an empty directory of its own. Set VERBOSE=1 to print
# passing checks too.

# shellcheck disable=SC2016 # fake bodies expand when the fakes run

set -o errexit -o nounset -o pipefail

vm=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$vm/install.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 n=0 err=
cwd_before=$(ls -A)

check() { # NAME COMMAND...
  local name=$1
  shift
  err=
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name"
    if [[ -n $err ]]; then printf '%s\n' "$err" | sed 's/^/    /'; fi
    sed 's/^/    | /' "$T/out" | head -5
  fi
}

# fake NAME BODY: a command that logs its argv, then runs BODY.
fake() {
  printf '#!%s\nprintf "%%s\\n" "%s $*" >>"$FAKE/log"\n%s\n' "$sys/bash" "$1" "$2" >"$T/bin/$1"
  chmod +x "$T/bin/$1"
}

# setup: a fresh case in $T with the image's files in $R and fakes in $T/bin.
setup() {
  T=$tmp/$((n += 1)) R=$tmp/$n/root sys=$tmp/$n/sys
  mkdir -p "$T/bin" "$sys" "$R/etc/dravoip"
  local t
  for t in bash awk cat chmod cp cut grep head mkdir mktemp mv printf rm sed sha256sum sort tr wc; do
    ln -s "$(command -v "$t")" "$sys/$t"
  done
  mkdir -p "$R/etc/apt/sources.list.d" "$R/usr/share/keyrings"
  : >"$R/usr/share/keyrings/debian-archive-keyring.gpg"
  cat >"$R/etc/apt/sources.list.d/debian.sources" <<'EOF'
Types: deb
URIs: http://deb.debian.org/debian
Suites: trixie trixie-updates
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg

Types: deb
URIs: http://deb.debian.org/debian-security
Suites: trixie-security
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
EOF
  cat >"$R/etc/dravoip/versions.env" <<'EOF'
DRAVOIP_CONTAINERD_SHA256=CONTAINERD_SHA
DRAVOIP_CONTAINERD_VERSION=2.3.9
DRAVOIP_CRI_TOOLS_DEB=1.38.0-1.1
DRAVOIP_DEBIAN_SNAPSHOT=20261201T000000Z
DRAVOIP_K8S_KEY_FINGERPRINT=DE15B14486CD377B9E876E1A234654DA9A296436
DRAVOIP_K8S_REPO=https://pkgs.k8s.io/core:/stable:/v1.38/deb/
DRAVOIP_KUBERNETES_CNI_DEB=1.9.1-1.1
DRAVOIP_KUBE_DEB=1.38.0-1.1
DRAVOIP_RUNC_SHA256=RUNC_SHA
DRAVOIP_RUNC_VERSION=1.5.4
EOF
  : >"$T/log"
  # systemctl fails for the argv in $FAKE/systemctl-fail.
  fake systemctl '[[ ! -f $FAKE/systemctl-fail || "$*" != "$(cat "$FAKE/systemctl-fail")" ]]'
  fake timeout 'if [[ $1 == -k ]]; then shift 2; fi; shift; exec "$@"'
  # dpkg-query prints an installed package and one removed with its
  # config kept, as dpkg-query -W lists both.
  fake dpkg-query 'printf "ii \tchrony\t4.6.1-3\tamd64\nrc \tsystemd-timesyncd\t257.13-1~deb13u1\tamd64\n"'
  # apt-get update fails while $FAKE/update-fail-at counts down to 1.
  fake apt-get '
case " $* " in
" indextargets --no-release-info --format \$(REPO_URI) ")
  # The URIs of the deb822 sources and of the one-line ones.
  for f in "$DRAVOIP_ROOT"/etc/apt/sources.list.d/*.sources; do
    [[ ! -f $f ]] || sed -n "s/^URIs:[[:space:]]*//p" "$f" | tr " " "\n"
  done
  for f in "$DRAVOIP_ROOT"/etc/apt/sources.list "$DRAVOIP_ROOT"/etc/apt/sources.list.d/*.list; do
    [[ ! -f $f ]] || awk "\$1 == \"deb\" { print \$2 }" "$f"
  done ;;
*" indextargets "*) exit 100 ;;
*" update "*)
  if [[ -f $FAKE/update-fail-at ]]; then
    k=$(cat "$FAKE/update-fail-at")
    echo $((k - 1)) >"$FAKE/update-fail-at"
    [[ $k == 1 ]] && exit 100
  fi
  mkdir -p "$DRAVOIP_ROOT/var/lib/apt/lists"
  echo new >"$DRAVOIP_ROOT/var/lib/apt/lists/index" ;;
*" install "*" chrony "*)
  # Installing chrony brings chrony.conf unless $FAKE/no-chrony-conf exists.
  if [[ ! -f $FAKE/no-chrony-conf ]]; then
    mkdir -p "$DRAVOIP_ROOT/etc/chrony"
    cp "$FAKE/chrony.conf" "$DRAVOIP_ROOT/etc/chrony/chrony.conf"
  fi ;;
esac'
  echo 1000 >"$T/dates"
  # date +%s pops the next of $FAKE/dates and repeats the last; a line
  # "fail" makes it fail.
  fake date 'd=$(head -1 "$FAKE/dates"); [[ $(wc -l <"$FAKE/dates") -gt 1 ]] && sed -i 1d "$FAKE/dates"; [[ $d != fail ]] || exit 1; echo "$d"'
  fake apt-mark ''
  fake uname 'echo 6.12.118+deb13-cloud-amd64'
  # install [-d] [-o U] [-g G] [-m M] ARGS...: with -d, makes the ARGS
  # directories; without, copies the first ARG to the second.
  fake install 'd=0; while [[ $1 == -* ]]; do case $1 in -d) d=1; shift ;; -o | -g | -m) shift 2 ;; *) exit 99 ;; esac; done
if ((d)); then mkdir -p "$@"; else cp "$1" "$2"; fi'
  printf 'pool 2.debian.pool.ntp.org iburst\nsourcedir /run/chrony-dhcp\nsourcedir /etc/chrony/sources.d\n' >"$T/chrony.conf"
}

# run ROLE [VMUSER]: runs install.sh for ROLE as VMUSER, dravoip by default,
# in the empty directory $T/cwd; sets rc.
run() {
  rc=0
  mkdir -p "$T/tmp" "$T/cwd"
  (cd "$T/cwd" && env -i PATH="$T/bin:$sys" HOME="$T/home" TMPDIR="$T/tmp" FAKE="$T" DRAVOIP_ROOT="$R" \
    "$sys/bash" "$script" "$1" "${2-dravoip}") >"$T/out" 2>&1 || rc=$?
}

# line PATTERN: the first log line number matching the extended regexp.
line() {
  grep -nE -m1 -- "$1" "$T/log" | cut -d: -f1
}

# before A B: the first A comes before the first B in the log.
before() {
  local a b
  a=$(line "$1") b=$(line "$2")
  [[ -n $a && -n $b && $a -lt $b ]] || {
    err="'$1' at ${a:-none}, '$2' at ${b:-none}"
    return 1
  }
}

logged() { # PATTERN
  grep -qE -- "$1" "$T/log" || {
    err="no log line matches $1"
    return 1
  }
}

not_logged() { # PATTERN
  ! grep -qE -- "$1" "$T/log" || {
    err="log line matches $1: $(grep -E -m1 -- "$1" "$T/log")"
    return 1
  }
}

# timed COMMAND: every COMMAND in the log comes right after the timeout
# that ran it, and there is one.
timed() {
  local bad
  bad=$(awk -v c="$1" 'index($0, c " ") == 1 && (prev !~ /^timeout -k [0-9]+ [0-9]+ / || substr(prev, index(prev, c " ")) != $0) { print NR }
    { prev = $0 }' "$T/log")
  [[ -z $bad && -n $(line "^$1 ") ]] || {
    err="$1 without timeout at log lines: ${bad:-none, and no $1 at all}"
    return 1
  }
}

# dates_until PATTERN: how many date calls the log has before the first
# line matching PATTERN, or all of them without such a line.
dates_until() {
  local l
  l=$(line "$1")
  if [[ -z $l ]]; then l=$(($(wc -l <"$T/log") + 1)); fi
  head -n "$((l - 1))" "$T/log" | grep -c '^date +%s$' || true
}

ok() {
  [[ $rc == 0 && -f $R/var/lib/dravoip/install-done && ! -e $R/var/lib/dravoip/install-failed ]] || {
    err="rc $rc"
    return 1
  }
}

failed() { # STAGE-PREFIX
  local first
  first=$(head -1 "$R/var/lib/dravoip/install-failed" 2>/dev/null || true)
  [[ $rc != 0 && $first == "$1"* && ! -e $R/var/lib/dravoip/install-done ]] || {
    err="rc $rc, install-failed '$first', want '$1...'"
    return 1
  }
}

same() { # FILE WANT
  [[ $(cat "$1" 2>/dev/null) == "$2" ]] || {
    err="$1 is: $(cat "$1" 2>/dev/null || echo missing)"
    return 1
  }
}

# setup_node: setup plus the release files and the node fakes.
setup_node() {
  setup
  mkdir -p "$R/usr/local/sbin" "$R/usr/local/bin" "$T/files"
  echo 'containerd release' >"$T/files/containerd-2.3.9-linux-amd64.tar.gz"
  echo 'runc release' >"$T/files/runc.amd64"
  sed -i -e "s/=CONTAINERD_SHA$/=$(sha256sum <"$T/files/containerd-2.3.9-linux-amd64.tar.gz" | cut -d' ' -f1)/" \
    -e "s/=RUNC_SHA$/=$(sha256sum <"$T/files/runc.amd64" | cut -d' ' -f1)/" "$R/etc/dravoip/versions.env"
  # The output of containerd config default, from the pinned release.
  cp "$vm/testdata/containerd-2.3.9-default.toml" "$T/containerd-default.toml"
  # curl ... -o FILE URL copies the file named like the URL.
  fake curl 'u=${@: -1}; cp "$FAKE/files/${u##*/}" "${@: -2:1}"'
  fake tar ''
  fake containerd 'if [[ $2 == default ]]; then cat "$FAKE/containerd-default.toml"; else cat "$DRAVOIP_ROOT/etc/containerd/config.toml"; fi'
  echo 'kubernetes key' >"$T/files/Release.key"
  printf '%s\n' 'pub:-:2048:1:234654DA9A296436:1661472824:1798511624::-:::scESC::::::23::0:' \
    'fpr:::::::::DE15B14486CD377B9E876E1A234654DA9A296436:' >"$T/gpg-out"
  fake gpg 'cat "$FAKE/gpg-out"'
  echo 0 >"$T/crictl-fails"
  fake modprobe ''
  fake sysctl ''
  # sleep N moves the fake clock on by N once its sequence is used up.
  fake sleep '[[ $(wc -l <"$FAKE/dates") == 1 ]] && echo $(($(cat "$FAKE/dates") + $1)) >"$FAKE/dates"; true'
  # crictl fails while $FAKE/crictl-fails counts down.
  fake crictl 'k=$(cat "$FAKE/crictl-fails"); echo $((k - 1)) >"$FAKE/crictl-fails"; ((k <= 0))'
}

apt='apt-get -o Acquire::Retries=8 -o DPkg::Lock::Timeout=600'
sources="Types: deb
URIs: https://snapshot.debian.org/archive/debian/20261201T000000Z/
Suites: trixie trixie-updates
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
Check-Valid-Until: no

Types: deb
URIs: https://snapshot.debian.org/archive/debian-security/20261201T000000Z/
Suites: trixie-security
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
Check-Valid-Until: no"

# A ua VM with a cold APT cache.
setup
orig=$(cat "$R/etc/apt/sources.list.d/debian.sources")
run ua
check "ua: succeeds" ok
check "ua: stops what may run" logged '^timeout -k 10 [0-9]+ systemctl stop apt-daily.service apt-daily-upgrade.service unattended-upgrades.service$'
check "ua: stops before disabling" before '^systemctl stop ' '^systemctl disable '
check "ua: disables automatic upgrades" logged '^systemctl disable --now unattended-upgrades.service apt-daily.timer apt-daily-upgrade.timer$'
check "ua: disables the image's other timers" logged '^systemctl disable --now apt-listchanges.timer dpkg-db-backup.timer e2scrub_all.timer fstrim.timer man-db.timer$'
check "ua: masks the static timer" logged '^systemctl mask --now systemd-tmpfiles-clean.timer$'
check "ua: every systemctl runs under timeout" timed systemctl
check "ua: install-done has the versions" grep -qx 'DRAVOIP_DEBIAN_SNAPSHOT=20261201T000000Z' "$R/var/lib/dravoip/install-done"
check "ua: install-done is readable by the VM user" test "$(stat -c %a "$R/var/lib/dravoip/install-done")" = 644
check "ua: install-done asks dpkg for each package's status" grep -qxF 'dpkg-query -W -f ${db:Status-Abbrev}\t${Package}\t${Version}\t${Architecture}\n' "$T/log"
check "ua: install-done keeps an installed package's status" grep -qxP 'ii \tchrony\t4\.6\.1-3\tamd64' "$R/var/lib/dravoip/install-done"
check "ua: install-done keeps a removed package's status" grep -qxP 'rc \tsystemd-timesyncd\t257\.13-1~deb13u1\tamd64' "$R/var/lib/dravoip/install-done"
check "ua: snapshot sources" same "$R/etc/apt/sources.list.d/debian.sources" "$sources"
check "ua: keeps the original sources" same "$R/etc/apt/sources.list.d/debian.sources.orig" "$orig"
check "ua: updates with errors on" logged "^$apt update --error-on=any$"
check "ua: stops upgrades before updating" before '^systemctl disable' ' update '
check "ua: lists the sources after updating" before ' update ' '^apt-get indextargets --no-release-info --format \$\(REPO_URI\)$'
check "ua: lists them under timeout" logged '^timeout -k 10 60 apt-get indextargets '
check "ua: updates before installing" before ' update ' ' install '
check "ua: lists the sources before installing" before '^apt-get indextargets ' ' install '
check "ua: holds the kernel" logged '^apt-mark hold linux-image-cloud-amd64 linux-image-6.12.118\+deb13-cloud-amd64$'
check "ua: installs its packages" logged "^$apt install -y chrony tcpdump curl ca-certificates podman nftables$"
for c in apt-get apt-mark dpkg-query; do
  check "ua: every $c runs under timeout" timed $c
done
check "ua: twenty minute timeout" logged '^timeout -k 30 1200 apt-get '
check "ua: run and kamailio dirs" logged "^install -d -o dravoip -g dravoip -m 0755 $R/var/lib/dravoip/runs $R/var/lib/dravoip/kamailio$"
check "ua: kubeadm dir" logged "^install -d -o dravoip -g dravoip -m 0700 $R/var/lib/dravoip/kubeadm$"
check "ua: no node state dir" not_logged "/var/lib/dra-voip$"

# A bad role, user, version line or missing version, or a failing command
# stops the run, and an install-done of an earlier run does not stay next to
# install-failed.
setup
mkdir -p "$R/var/lib/dravoip"
: >"$R/var/lib/dravoip/install-done"
run nfs
check "usage: unknown role fails" failed usage:
for u in 'bad user' -x '' Dravoip 'a;b'; do
  setup
  run ua "$u"
  check "usage: user '$u' fails" failed usage:
done
setup
sed -i /RUNC_VERSION/d "$R/etc/dravoip/versions.env"
run ua
check "versions: a missing key fails" failed 'read-versions: no DRAVOIP_RUNC_VERSION'
check "versions: nothing runs" not_logged '^systemctl'
# printf -v would run the $( ) of an array subscript in a key.
for l in "DRAVOIP_A[\$(mkdir $tmp/pwned)]=1" 'DRAVOIP_X=' 'dravoip_x=1' 'DRAVOIP_X'; do
  setup
  echo "$l" >>"$R/etc/dravoip/versions.env"
  run ua
  check "versions: line '$l' fails" failed 'read-versions: bad line'
  check "versions: line '$l' runs nothing" test ! -e "$tmp/pwned"
done
setup
echo 'disable --now unattended-upgrades.service apt-daily.timer apt-daily-upgrade.timer' >"$T/systemctl-fail"
run ua
check "a failing command fails its stage" failed 'stop-auto-upgrades: command failed'

# An old index and a failing update: the run stops there.
setup
mkdir -p "$R/var/lib/apt/lists"
echo old >"$R/var/lib/apt/lists/index"
echo 1 >"$T/update-fail-at"
run ua
check "stale index: fails at the update" failed refresh-index-debian:
check "stale index: installs nothing" not_logged ' install '

# A source other than the snapshot, in sources.list or another file, stops
# the run after the update.
for f in sources.list sources.list.d/mirror.list; do
  setup
  echo 'deb http://deb.debian.org/debian trixie main' >"$R/etc/apt/$f"
  run ua
  check "extra source in $f: fails" failed 'refresh-index-debian: APT has a source that is not pinned: http://deb.debian.org/debian'
  check "extra source in $f: installs nothing" not_logged ' install '
done
setup
printf 'Types: deb\nURIs: http://deb.debian.org/debian/\nSuites: trixie\n' >"$R/etc/apt/sources.list.d/other.sources"
run ua
check "extra deb822 source: fails" failed 'refresh-index-debian: APT has a source that is not pinned'

# A run after a successful one updates again.
setup
run ua
: >"$T/log"
run ua
check "rerun: succeeds" ok
check "rerun: updates again" logged "^$apt update --error-on=any$"
check "rerun: updates before installing" before ' update ' ' install '
check "rerun: keeps the image's sources as .orig" same "$R/etc/apt/sources.list.d/debian.sources.orig" "$orig"

# Two Signed-By values, also in another case, or one naming a missing file,
# or no debian.sources at all, stop the run.
setup
sed -i '0,/^Signed-By:.*/s//Signed-By: \/usr\/share\/keyrings\/other.gpg/' "$R/etc/apt/sources.list.d/debian.sources"
: >"$R/usr/share/keyrings/other.gpg"
run ua
check "two keys: fails" failed set-sources:
setup
sed -i '0,/^Signed-By:.*/s//signed-by: \/usr\/share\/keyrings\/other.gpg/' "$R/etc/apt/sources.list.d/debian.sources"
: >"$R/usr/share/keyrings/other.gpg"
run ua
check "two keys, one lowercase: fails" failed set-sources:
setup
rm "$R/etc/apt/sources.list.d/debian.sources"
run ua
check "no debian.sources: fails" failed 'set-sources: no '
setup
rm "$R/usr/share/keyrings/debian-archive-keyring.gpg"
run ua
check "missing key file: fails" failed set-sources:
check "missing key file: no update" not_logged ' update '

# The deadline. The fake clock moves only where a test sets it: the update
# takes 1000 seconds and the install 480, each within its 20 minutes, and
# the next step finds less than 30 seconds left.
setup
run ua
u=$(dates_until ' update ') i=$(dates_until ' install ') s=$(dates_until '^timeout .* systemctl stop ')
setup
{
  for ((k = 0; k < u; k++)); do echo 1000; done
  for ((k = u; k < i; k++)); do echo 2000; done
  echo 2480
} >"$T/dates"
run ua
check "deadline: update and install each fit" logged '^timeout -k 30 500 apt-get .* install '
check "deadline: the next step stops" failed 'set-chrony: deadline'
check "deadline: no directories" not_logged '^install -d'
# The stop of the automatic upgrades gets what is left, not its ten minutes.
setup
{
  for ((k = 1; k < s; k++)); do echo 1000; done
  echo 2000
} >"$T/dates"
run ua
check "deadline: the stop gets what is left" logged '^timeout -k 10 500 systemctl stop '
# A failing date fails the run, at the first call and at a later one.
for at in 1 2 "$u"; do
  setup
  {
    for ((k = 1; k < at; k++)); do echo 1000; done
    echo fail
  } >"$T/dates"
  run ua
  check "deadline: date failing at call $at fails" failed ''
done
setup
printf '1000\n\n' >"$T/dates"
run ua
check "deadline: date printing nothing fails" failed 'stop-auto-upgrades: date +%s printed'
setup
{
  for ((k = 1; k < u; k++)); do echo 1000; done
  echo 2000
} >"$T/dates"
run ua
check "deadline: apt-get gets what is left" logged '^timeout -k 30 500 apt-get .* update '
setup
{
  for ((k = 1; k < u; k++)); do echo 1000; done
  echo 2500
} >"$T/dates"
run ua
check "deadline: no second left fails, not timeout 0" failed 'refresh-index-debian: deadline'
check "deadline: no apt-get with no time" not_logged 'apt-get'

# chrony: its pool line is commented out and the lab host is its source.
setup
run ua
check "chrony: pool commented out" same "$R/etc/chrony/chrony.conf" "#pool 2.debian.pool.ntp.org iburst
sourcedir /run/chrony-dhcp
sourcedir /etc/chrony/sources.d"
check "chrony: lab host source" same "$R/etc/chrony/sources.d/dravoip-host.sources" 'server 10.78.0.1 iburst'
check "chrony: installed before configured" before ' install .*chrony' '^systemctl restart chrony$'
check "chrony: restarted before the next stage" before '^systemctl restart chrony$' '^install -d'
check "chrony: restart is the last command" same <(tail -1 "$T/log") 'systemctl restart chrony'
setup
printf 'server 2.debian.pool.ntp.org iburst\npool 3.debian.pool.ntp.org\nsourcedir /etc/chrony/sources.d\n' >"$T/chrony.conf"
run ua
check "chrony: server and pool lines commented out" same "$R/etc/chrony/chrony.conf" "#server 2.debian.pool.ntp.org iburst
#pool 3.debian.pool.ntp.org
sourcedir /etc/chrony/sources.d"
setup
sed -i '\#sources.d#d' "$T/chrony.conf"
run ua
check "chrony: no sourcedir for the lab host fails" failed 'set-chrony: chrony'
check "chrony: no sourcedir changes nothing" grep -q '^pool ' "$R/etc/chrony/chrony.conf"
setup
: >"$T/no-chrony-conf"
run ua
check "chrony: no chrony.conf fails" failed set-chrony:
check "chrony: no chrony.conf is named" grep -q chrony "$R/var/lib/dravoip/install-failed"
setup
sed -i /pool/d "$T/chrony.conf"
run ua
check "chrony: no pool line fails" failed 'set-chrony: chrony'
check "chrony: no restart after a failure" not_logged 'restart chrony'

# A worker installs containerd and runc and starts containerd.
setup_node
run worker
check "runtime: succeeds" ok
check "runtime: downloads within the deadline" logged '^timeout -k 30 600 curl -fsSL --retry 5 --retry-all-errors --connect-timeout 30 --max-time 600 -o '
check "runtime: unpacks containerd" logged "^tar -C $R/usr/local -xzf $R/var/lib/dravoip/download/containerd-2.3.9-linux-amd64.tar.gz$"
check "runtime: downloads the pinned runc" logged '^curl .* https://github.com/opencontainers/runc/releases/download/v1.5.4/runc.amd64$'
check "runtime: installs runc" logged "^install -m 0755 $R/var/lib/dravoip/download/runc.amd64 $R/usr/local/sbin/runc$"
check "runtime: systemd cgroups in the runc table" same "$R/etc/containerd/config.toml" "$(sed 's/SystemdCgroup = false/SystemdCgroup = true/' "$T/containerd-default.toml")"
check "runtime: reads the config back" logged '^containerd config dump$'
check "runtime: reloads before enabling" before '^systemctl daemon-reload$' '^systemctl enable --now containerd$'
check "runtime: checks it is active" before '^systemctl enable --now containerd$' '^systemctl is-active containerd$'
check "runtime: unit starts at boot" grep -qx 'WantedBy=multi-user.target' "$vm/containerd.service"
for c in tar containerd systemctl; do
  check "runtime: every $c runs under timeout" timed $c
done
r=$(dates_until '^timeout .* curl .*runc.amd64$')
setup_node
{
  for ((k = 1; k < r; k++)); do echo 1000; done
  echo 2500
} >"$T/dates"
run worker
check "runtime: no second left for runc fails" failed 'install-runtime: deadline'
check "runtime: no curl with no time" not_logged 'curl .*runc.amd64'
setup_node
echo 'other release' >"$T/files/containerd-2.3.9-linux-amd64.tar.gz"
run worker
check "runtime: wrong containerd hash fails" failed install-runtime:
check "runtime: names the file" grep -q 'containerd-2.3.9-linux-amd64.tar.gz' "$R/var/lib/dravoip/install-failed"
check "runtime: unpacks nothing" not_logged '^tar '
setup_node
echo 'other runc' >"$T/files/runc.amd64"
run worker
check "runtime: wrong runc hash fails" failed 'install-runtime: sha256 of runc.amd64'
check "runtime: installs no runc" not_logged '^install -m 0755'
for c in none two elsewhere; do
  setup_node
  case $c in
    none) sed -i /SystemdCgroup/d "$T/containerd-default.toml" ;;
    two) sed -i "s/^\( *\)ShimCgroup = ''$/&\n\1SystemdCgroup = false/" "$T/containerd-default.toml" ;;
    elsewhere) sed -i -e /SystemdCgroup/d -e "s/^\( *\)bin_dir = ''$/&\n\1SystemdCgroup = false/" "$T/containerd-default.toml" ;;
  esac
  run worker
  check "runtime: SystemdCgroup $c fails" failed install-runtime:
  check "runtime: SystemdCgroup $c starts nothing" not_logged 'enable --now'
done
for c in daemon-reload 'enable --now containerd' 'is-active containerd'; do
  setup_node
  echo "$c" >"$T/systemctl-fail"
  run worker
  check "runtime: systemctl $c fails" failed start-containerd:
done

# A worker adds the Kubernetes repository after checking its key.
setup_node
run worker
check "kubernetes: succeeds" ok
check "kubernetes: installs gpg first" before "^$apt install -y chrony tcpdump curl ca-certificates gpg nftables$" '^gpg '
check "kubernetes: gpg in a fresh home" logged '^gpg --homedir /[^ ]+ --show-keys --with-colons '
home=$(sed -n 's/^gpg --homedir \([^ ]*\) .*/\1/p' "$T/log")
check "kubernetes: gpg home under the test's TMPDIR" test "${home#"$T/tmp/"}" != "$home"
check "kubernetes: gpg home removed" test ! -e "$home"
check "kubernetes: no gpg files in the root" test ! -e "$R/root/.gnupg"
check "kubernetes: key in place" same "$R/etc/apt/keyrings/kubernetes.asc" 'kubernetes key'
check "kubernetes: sources" same "$R/etc/apt/sources.list.d/kubernetes.sources" 'Types: deb
URIs: https://pkgs.k8s.io/core:/stable:/v1.38/deb/
Suites: /
Signed-By: /etc/apt/keyrings/kubernetes.asc'
check "kubernetes: key hash and expiry recorded" grep -qx "k8s_key_sha256=$(sha256sum <"$T/files/Release.key" | cut -d' ' -f1) k8s_key_expires=1798511624" "$R/var/lib/dravoip/install-done"
k8s_update=$(grep -nE '^timeout .* update ' "$T/log" | sed -n 2p | cut -d: -f1)
check "kubernetes: second update after the key" test "$(line '^gpg ')" -lt "${k8s_update:-0}"
check "kubernetes: pinned packages" logged "^$apt install -y kubelet=1.38.0-1.1 kubeadm=1.38.0-1.1 kubectl=1.38.0-1.1 cri-tools=1.38.0-1.1 kubernetes-cni=1.9.1-1.1 conntrack ethtool socat iptables$"
check "kubernetes: installs after the second update" test "${k8s_update:-99}" -lt "$(line ' install -y kubelet=')"
check "kubernetes: holds them" logged '^apt-mark hold kubelet kubeadm kubectl cri-tools kubernetes-cni$'
check "kubernetes: node state dir" logged "^install -d -o root -g root -m 0700 $R/var/lib/dra-voip$"
for c in gpg apt-mark apt-get; do
  check "kubernetes: every $c runs under timeout" timed $c
done
check "kubernetes: its repository is a pinned source" logged '^apt-get indextargets '
check "kubernetes: crictl config" same "$R/etc/crictl.yaml" 'runtime-endpoint: unix:///run/containerd/containerd.sock'
setup_node
run control-plane
check "kubernetes: nftables on the control plane" logged "^$apt install -y chrony tcpdump curl ca-certificates gpg nftables$"
setup_node
echo 'kubernetes key, later expiry' >"$T/files/Release.key"
run worker
check "kubernetes: another file with the same key passes" ok
setup_node
printf 'sub:-:2048:1:1:1661472824:1798511624:::::e:\nfpr:::::::::0000000000000000000000000000000000000001:\n' >>"$T/gpg-out"
run worker
check "kubernetes: a subkey after the key passes" ok
pub='pub:-:2048:1:234654DA9A296436:1661472824:1798511624::-:::scESC::::::23::0:'
fpr='fpr:::::::::DE15B14486CD377B9E876E1A234654DA9A296436:'
other='fpr:::::::::0000000000000000000000000000000000000001:'
for c in fingerprint expired today unset two-pubs subkey-only; do
  setup_node
  case $c in
    fingerprint) printf '%s\n' "$pub" "$other" >"$T/gpg-out" ;;
    expired) printf '%s\n' "${pub/1798511624/999}" "$fpr" >"$T/gpg-out" ;;
    today) printf '%s\n' "${pub/1798511624/1000}" "$fpr" >"$T/gpg-out" ;;
    unset) printf '%s\n' "${pub/1798511624/}" "$fpr" >"$T/gpg-out" ;;
    two-pubs) printf '%s\n' "$pub" "$fpr" "$pub" "$fpr" >"$T/gpg-out" ;;
    subkey-only) printf '%s\n' "$pub" "$other" 'sub:-:2048:1:1:1661472824:1798511624:::::e:' "$fpr" >"$T/gpg-out" ;;
  esac
  run worker
  check "kubernetes: key $c fails" failed check-k8s-key:
  check "kubernetes: key $c names what it read" grep -q "fingerprint '[0-9A-F]*' and expiry '[0-9]*'" "$R/var/lib/dravoip/install-failed"
  check "kubernetes: key $c adds no source" test ! -e "$R/etc/apt/sources.list.d/kubernetes.sources"
done
setup_node
echo 2 >"$T/update-fail-at"
run worker
check "kubernetes: failed update fails" failed refresh-index-kubernetes:
check "kubernetes: failed update installs nothing" not_logged ' install -y kubelet'

# A worker loads its modules and sysctls now and waits for the CRI.
setup_node
echo 3 >"$T/crictl-fails"
run worker
check "cri: succeeds after three failures" ok
check "cri: four tries, each bounded" test "$(grep -c '^crictl --timeout 2s version$' "$T/log")" = 4
check "cri: modules at boot" same "$R/etc/modules-load.d/dravoip-k8s.conf" 'overlay
br_netfilter'
check "cri: sysctls at boot" same "$R/etc/sysctl.d/90-dravoip-k8s.conf" 'net.ipv4.ip_forward = 1
net.bridge.bridge-nf-call-iptables = 1
net.bridge.bridge-nf-call-ip6tables = 1'
check "cri: overlay now" before '^modprobe overlay$' '^crictl '
check "cri: br_netfilter now" before '^modprobe br_netfilter$' '^crictl '
check "cri: sysctls now" before '^sysctl --system$' '^crictl '
for c in modprobe sysctl crictl; do
  check "cri: every $c runs under timeout" timed $c
done
# The clock moves 2 seconds per sleep: 120 seconds hold 60 tries and the
# one at the end. The socket is a real one, so a check of the socket alone
# would pass.
setup_node
echo 1000 >"$T/crictl-fails"
mkdir -p "$R/run/containerd"
# Bound by a relative name: an absolute path may pass the 108 byte limit of
# a socket address when TMPDIR is long.
(cd "$R/run/containerd" && python3 -c 'import socket; socket.socket(socket.AF_UNIX).bind("containerd.sock")')
run worker
check "cri: a socket without answers fails" failed wait-cri:
check "cri: gives up after 120 seconds" test "$(grep -c '^crictl ' "$T/log")" = 61
check "cri: no chrony restart after it" test "$(grep -c '^systemctl restart chrony$' "$T/log")" = 1
# With less than 120 seconds left, the tries stop at the deadline: 60
# seconds hold 30 tries and the one at the end.
w=$(dates_until '^crictl ')
setup_node
echo 1000 >"$T/crictl-fails"
{
  for ((k = 1; k < w - 1; k++)); do echo 1000; done
  echo 2440
} >"$T/dates"
run worker
check "cri: gives up at the deadline" test "$(grep -c '^crictl ' "$T/log")" = 31
check "cri: the deadline fails it" failed 'wait-cri: crictl version did not answer'

# Nothing writes outside the fake root and the test's own directory.
strays=$(find "$tmp" -path '*/cwd/*' -print | head -5)
check "runs leave their working directories empty" test -z "$strays"
check "the working directory is as it was" test "$(ls -A)" = "$cwd_before"

total=$((passes + fails))
if ((fails)); then
  echo "install_test: $fails of $total checks failed"
  exit 1
fi
echo "install_test: $total checks passed"
