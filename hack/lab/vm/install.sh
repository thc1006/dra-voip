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

# Usage: dravoip-install ROLE VMUSER
#
# Installs a lab VM on its first boot, run by cloud-init from runcmd as
# /usr/local/sbin/dravoip-install. ROLE is control-plane, worker or ua and
# VMUSER is the user cloud-init made. Pinned values come from
# /etc/dravoip/versions.env. Success writes /var/lib/dravoip/install-done,
# only once everything is in effect, with those values and one line per
# package dpkg knows: its status, such as ii or rc for one removed with its
# config kept, name, version and architecture; failure writes
# install-failed, whose first line is "<stage>: <reason>", and exits non-zero.
# The whole run has DRAVOIP_DEADLINE_S seconds, 1500 by default.
# DRAVOIP_ROOT prefixes every file path, for the tests.

set -o errexit -o errtrace -o nounset -o pipefail

root=${DRAVOIP_ROOT:-}
deadline=${DRAVOIP_DEADLINE_S:-1500}
state=$root/var/lib/dravoip
env_file=$root/etc/dravoip/versions.env
stage=start budget=$deadline lim=0
apt_opts=(-o Acquire::Retries=8 -o DPkg::Lock::Timeout=600)

# fail STAGE REASON: records the failure and exits.
fail() {
  mkdir -p "$state"
  printf '%s: %s\n' "$1" "$2" >"$state/install-failed"
  echo "dravoip-install: $1: $2" >&2
  exit 1
}
trap 'fail "$stage" "command failed: $BASH_COMMAND"' ERR

# tick sets now to the time in seconds. A failing date fails the stage:
# inside $(( )) its failure would be lost.
tick() {
  now=$(date +%s)
  [[ $now =~ ^[0-9]+$ ]] || fail "$stage" "date +%s printed '$now'"
}

# remaining sets left to the seconds left of the deadline.
remaining() {
  tick
  left=$((deadline - (now - started)))
}

# step NAME: starts stage NAME, unless less than 30 seconds are left.
step() {
  stage=$1
  remaining
  budget=$left
  if ((budget < 30)); then fail "$stage" deadline; fi
}

# limit SECONDS: sets lim to SECONDS or to what is left of the deadline,
# whichever is less. With less than a second left, the stage fails, as
# timeout 0 would mean no limit at all.
limit() {
  remaining
  if ((left < 1)); then fail "$stage" deadline; fi
  lim=$((left < $1 ? left : $1))
}

# bounded SECONDS COMMAND...: runs COMMAND under timeout, for at most
# SECONDS and what is left of the deadline.
bounded() {
  limit "$1"
  shift
  timeout -k 10 "$lim" "$@"
}

# apt_get ARGS...: apt-get with retries and up to ten minutes of waiting
# for the dpkg lock, for at most 20 minutes and what is left.
apt_get() {
  limit 1200
  DEBIAN_FRONTEND=noninteractive timeout -k 30 "$lim" apt-get "${apt_opts[@]}" "$@"
}

# read_versions sets the DRAVOIP_ variables of versions.env, all of which
# must be there.
read_versions() {
  local k v
  [[ -f $env_file ]] || fail read-versions "no $env_file"
  while IFS='=' read -r k v; do
    [[ $k =~ ^DRAVOIP_[A-Z0-9_]+$ && -n $v ]] || fail read-versions "bad line in $env_file: $k"
    printf -v "$k" '%s' "$v"
  done <"$env_file"
  for k in CONTAINERD_SHA256 CONTAINERD_VERSION CRI_TOOLS_DEB DEBIAN_SNAPSHOT K8S_KEY_FINGERPRINT \
    K8S_REPO KUBERNETES_CNI_DEB KUBE_DEB RUNC_SHA256 RUNC_VERSION; do
    k=DRAVOIP_$k
    [[ -n ${!k:-} ]] || fail read-versions "no $k in $env_file"
  done
}

# stop_auto_upgrades stops what may be running, apt-daily with the lists
# lock, apt-daily-upgrade with the dpkg lock and unattended-upgrades, whose
# stop waits for an upgrade in progress, and keeps it all from starting
# again.
stop_auto_upgrades() {
  step stop-auto-upgrades
  bounded 600 systemctl stop apt-daily.service apt-daily-upgrade.service unattended-upgrades.service
  bounded 60 systemctl disable --now unattended-upgrades.service apt-daily.timer apt-daily-upgrade.timer
}

# stop_timers keeps the image's other timer jobs out of the lab's runs: a
# revert brings the disks back to where a job not yet run is still due.
stop_timers() {
  step stop-timers
  bounded 60 systemctl disable --now apt-listchanges.timer dpkg-db-backup.timer e2scrub_all.timer fstrim.timer man-db.timer
  # A static unit cannot be disabled.
  bounded 60 systemctl mask --now systemd-tmpfiles-clean.timer
}

# set_sources points APT at the Debian snapshot, signed by the key the image's
# own debian.sources names. The original stays as debian.sources.orig.
# deb822 field names are case-insensitive.
set_sources() {
  step set-sources
  local src=$root/etc/apt/sources.list.d/debian.sources keys tmp snap=${DRAVOIP_DEBIAN_SNAPSHOT}
  [[ -f $src ]] || fail "$stage" "no $src"
  mapfile -t keys < <(sed -n 's/^signed-by:[[:space:]]*//Ip' "$src" | sort -u)
  ((${#keys[@]} == 1)) || fail "$stage" "want one Signed-By value in $src, found ${#keys[@]}"
  [[ ${keys[0]} == /* && -f $root${keys[0]} ]] || fail "$stage" "Signed-By ${keys[0]} is not a file"
  [[ -e $src.orig ]] || cp -p "$src" "$src.orig"
  tmp=$(mktemp "$src.XXXXXX")
  cat >"$tmp" <<EOF
Types: deb
URIs: https://snapshot.debian.org/archive/debian/$snap/
Suites: trixie trixie-updates
Components: main
Signed-By: ${keys[0]}
Check-Valid-Until: no

Types: deb
URIs: https://snapshot.debian.org/archive/debian-security/$snap/
Suites: trixie-security
Components: main
Signed-By: ${keys[0]}
Check-Valid-Until: no
EOF
  chmod 0644 "$tmp"
  mv "$tmp" "$src"
}

# refresh_index NAME: apt-get update right after a source changed. Any error,
# a transient one too, fails it, so an old index is never used. Then every
# source APT has must be the pinned snapshot or Kubernetes repository: one
# that the image or cloud-init added would be used too.
refresh_index() {
  step "refresh-index-$1"
  apt_get update --error-on=any || fail "$stage" "apt-get update failed"
  check_sources
}

# check_sources fails unless every repository of every index target, as
# apt-get indextargets lists it for all configured sources, fetched or not,
# is one of the pinned ones.
check_sources() {
  local repos r snap=${DRAVOIP_DEBIAN_SNAPSHOT}
  limit 60
  # shellcheck disable=SC2016 # $(REPO_URI) is apt's field, not the shell's
  repos=$(timeout -k 10 "$lim" apt-get indextargets --no-release-info --format '$(REPO_URI)')
  [[ -n $repos ]] || fail "$stage" "apt-get indextargets lists no repository"
  while read -r r; do
    case $r in
      "https://snapshot.debian.org/archive/debian/$snap/" | "https://snapshot.debian.org/archive/debian-security/$snap/" | "${DRAVOIP_K8S_REPO}") ;;
      *) fail "$stage" "APT has a source that is not pinned: $r" ;;
    esac
  done < <(sort -u <<<"$repos")
}

# hold_kernel keeps the kernel packages, as VMs boot the host's copy of the
# image's kernel and an update would change the modules under it.
hold_kernel() {
  step hold-kernel
  bounded 60 apt-mark hold linux-image-cloud-amd64 "linux-image-$(uname -r)"
}

install_packages() {
  step install-packages
  local pkgs=(chrony tcpdump curl ca-certificates)
  if [[ $1 == ua ]]; then pkgs+=(podman); else pkgs+=(gpg); fi
  # nft loads dra-voip-node's table of media counters on each install, on a
  # UA the NAT of a call behind one, and on the control plane the ingress.
  pkgs+=(nftables)
  apt_get install -y "${pkgs[@]}"
}

# download URL FILE: curl for at most 10 minutes and what is left of the
# deadline.
download() {
  limit 600
  timeout -k 30 "$lim" curl -fsSL --retry 5 --retry-all-errors --connect-timeout 30 --max-time "$lim" -o "$2" "$1"
}

# fetch URL FILE SHA256: downloads URL to FILE and checks its hash.
fetch() {
  local got
  download "$1" "$2"
  got=$(sha256sum "$2" | cut -d' ' -f1)
  [[ $got == "$3" ]] || fail "$stage" "sha256 of ${2##*/} is $got, want $3"
}

# install_runtime installs the release binaries of containerd and runc and
# starts containerd with the systemd cgroup driver. cloud-init has written
# its unit file.
install_runtime() {
  step install-runtime
  local dl=$state/download v=${DRAVOIP_CONTAINERD_VERSION} tgz conf tmp table
  tgz=containerd-$v-linux-amd64.tar.gz
  mkdir -p "$dl" "$root/etc/containerd"
  fetch "https://github.com/containerd/containerd/releases/download/v$v/$tgz" "$dl/$tgz" "${DRAVOIP_CONTAINERD_SHA256}"
  bounded 120 tar -C "$root/usr/local" -xzf "$dl/$tgz"
  fetch "https://github.com/opencontainers/runc/releases/download/v${DRAVOIP_RUNC_VERSION}/runc.amd64" "$dl/runc.amd64" "${DRAVOIP_RUNC_SHA256}"
  install -m 0755 "$dl/runc.amd64" "$root/usr/local/sbin/runc"
  conf=$root/etc/containerd/config.toml
  table="[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]"
  tmp=$(mktemp "$conf.XXXXXX")
  bounded 60 containerd config default >"$tmp"
  cgroup_line "$tmp" "$table" false || fail "$stage" "containerd config default does not have one SystemdCgroup = false, under $table"
  sed -i 's/^\([[:space:]]*\)SystemdCgroup = false$/\1SystemdCgroup = true/' "$tmp"
  mv "$tmp" "$conf"
  bounded 60 containerd config dump >"$state/containerd-dump.toml"
  cgroup_line "$state/containerd-dump.toml" "$table" true || fail "$stage" "containerd config dump does not have one SystemdCgroup = true, under $table"
  step start-containerd
  bounded 60 systemctl daemon-reload || fail "$stage" "systemctl daemon-reload failed"
  bounded 120 systemctl enable --now containerd || fail "$stage" "systemctl enable --now containerd failed"
  bounded 30 systemctl is-active containerd || fail "$stage" "containerd is not active"
}

# cgroup_line FILE TABLE VALUE: FILE has exactly one SystemdCgroup line, it
# is SystemdCgroup = VALUE and it is in TABLE.
cgroup_line() {
  awk -v table="$2" -v want="SystemdCgroup = $3" '
    /^[[:space:]]*\[/ { cur = $0; sub(/^[[:space:]]+/, "", cur); sub(/[[:space:]]+$/, "", cur) }
    /^[[:space:]]*SystemdCgroup[[:space:]]*=/ {
      n++
      line = $0; sub(/^[[:space:]]+/, "", line); sub(/[[:space:]]+$/, "", line)
      ok = (cur == table && line == want)
    }
    END { exit !(n == 1 && ok) }' "$1"
}

# check_key FILE: FILE is the pinned key, by its fingerprint, and has not
# expired. The file changes when its expiry is extended, so its hash is only
# recorded. gpg gets a fresh home, removed again, so it writes nowhere else.
check_key() {
  local home colons pubs fpr expires
  home=$(mktemp -d)
  limit 60
  colons=$(timeout -k 10 "$lim" gpg --homedir "$home" --show-keys --with-colons "$1") || {
    rm -rf "$home"
    fail "$stage" "gpg cannot read $1"
  }
  rm -rf "$home"
  pubs=$(grep -c '^pub:' <<<"$colons" || true)
  fpr=$(awk -F: '/^pub:/ { p = 1; next } p && /^fpr:/ { print $10; exit }' <<<"$colons")
  expires=$(awk -F: '/^pub:/ { print $7; exit }' <<<"$colons")
  tick
  if [[ $pubs != 1 || $fpr != "${DRAVOIP_K8S_KEY_FINGERPRINT}" || ! $expires =~ ^[0-9]+$ ]] || ((expires <= now)); then
    fail "$stage" "Kubernetes key has $pubs pub lines, fingerprint '$fpr' and expiry '$expires', want one, ${DRAVOIP_K8S_KEY_FINGERPRINT} and after $now"
  fi
  key_report="k8s_key_sha256=$(sha256sum "$1" | cut -d' ' -f1) k8s_key_expires=$expires"
}

# install_kubernetes adds the pinned Kubernetes repository and installs its
# packages at the pinned versions.
install_kubernetes() {
  step check-k8s-key
  local keyring=$root/etc/apt/keyrings tmp
  mkdir -p "$keyring"
  tmp=$(mktemp "$keyring/kubernetes.asc.XXXXXX")
  download "${DRAVOIP_K8S_REPO}Release.key" "$tmp"
  check_key "$tmp"
  chmod 0644 "$tmp"
  mv "$tmp" "$keyring/kubernetes.asc"
  tmp=$(mktemp "$root/etc/apt/sources.list.d/kubernetes.sources.XXXXXX")
  printf 'Types: deb\nURIs: %s\nSuites: /\nSigned-By: /etc/apt/keyrings/kubernetes.asc\n' "${DRAVOIP_K8S_REPO}" >"$tmp"
  chmod 0644 "$tmp"
  mv "$tmp" "$root/etc/apt/sources.list.d/kubernetes.sources"
  refresh_index kubernetes
  step install-kubernetes
  apt_get install -y "kubelet=${DRAVOIP_KUBE_DEB}" "kubeadm=${DRAVOIP_KUBE_DEB}" "kubectl=${DRAVOIP_KUBE_DEB}" \
    "cri-tools=${DRAVOIP_CRI_TOOLS_DEB}" "kubernetes-cni=${DRAVOIP_KUBERNETES_CNI_DEB}" conntrack ethtool socat iptables
  bounded 60 apt-mark hold kubelet kubeadm kubectl cri-tools kubernetes-cni
  printf 'runtime-endpoint: unix:///run/containerd/containerd.sock\n' >"$root/etc/crictl.yaml"
}

# apply_kernel_settings loads the modules and sets the sysctls Kubernetes
# needs now, and on every later boot. kubeadm runs before the next boot.
apply_kernel_settings() {
  step kernel-settings
  mkdir -p "$root/etc/modules-load.d" "$root/etc/sysctl.d"
  printf 'overlay\nbr_netfilter\n' >"$root/etc/modules-load.d/dravoip-k8s.conf"
  printf '%s\n' 'net.ipv4.ip_forward = 1' 'net.bridge.bridge-nf-call-iptables = 1' \
    'net.bridge.bridge-nf-call-ip6tables = 1' >"$root/etc/sysctl.d/90-dravoip-k8s.conf"
  bounded 60 modprobe overlay
  bounded 60 modprobe br_netfilter
  bounded 60 sysctl --system
}

# wait_cri waits for containerd to answer a CRI call, trying every 2 seconds
# until 120 seconds, or what is left of the deadline, have passed. Each try
# waits at most 2 seconds. The socket alone does not count.
wait_cri() {
  step wait-cri
  local end
  tick
  end=$((now + (budget < 120 ? budget : 120)))
  until timeout -k 1 5 crictl --timeout 2s version >/dev/null 2>&1; do
    tick
    ((now < end)) || fail "$stage" "crictl version did not answer"
    sleep 2
  done
}

# make_dirs VMUSER ROLE
make_dirs() {
  step make-dirs
  install -d -o "$1" -g "$1" -m 0755 "$state/runs" "$state/kamailio"
  install -d -o "$1" -g "$1" -m 0700 "$state/kubeadm"
  # dra-voip-node mounts it as a hostPath of type Directory.
  if [[ $2 != ua ]]; then
    install -d -o root -g root -m 0700 "$root/var/lib/dra-voip"
  fi
}

# set_chrony points chrony at the lab host only, through its sourcedir, and
# restarts it, so the clock follows the lab host from right after the
# packages on.
set_chrony() {
  step set-chrony
  local conf=$root/etc/chrony/chrony.conf
  [[ -f $conf ]] || fail "$stage" "chrony: no $conf after installing chrony"
  grep -qE '^(pool|server)[[:space:]]' "$conf" || fail "$stage" "chrony: no pool or server line in $conf"
  grep -qx 'sourcedir /etc/chrony/sources.d' "$conf" || fail "$stage" "chrony: $conf does not read /etc/chrony/sources.d"
  sed -i -E 's/^(pool|server)([[:space:]])/#\1\2/' "$conf"
  mkdir -p "$root/etc/chrony/sources.d"
  echo 'server 10.78.0.1 iburst' >"$root/etc/chrony/sources.d/dravoip-host.sources"
  bounded 60 systemctl restart chrony
}

mkdir -p "$state"
rm -f "$state/install-done" "$state/install-failed"
role=${1:-} vmuser=${2:-}
case $role in
  control-plane | worker | ua) ;;
  *) fail usage "ROLE must be control-plane, worker or ua, not '$role'" ;;
esac
[[ $vmuser =~ ^[a-z_][a-z0-9_-]*$ ]] || fail usage "bad VMUSER '$vmuser'"
tick
started=$now
key_report=
read_versions
stop_auto_upgrades
stop_timers
set_sources
refresh_index debian
hold_kernel
install_packages "$role"
set_chrony
if [[ $role != ua ]]; then
  install_runtime
  install_kubernetes
  apply_kernel_settings
  wait_cri
fi
make_dirs "$vmuser" "$role"
report=$(mktemp "$state/install-done.XXXXXX")
{
  grep '^DRAVOIP_' "$env_file"
  if [[ -n $key_report ]]; then echo "$key_report"; fi
  # shellcheck disable=SC2016 # ${db:Status-Abbrev} and the rest are dpkg-query's fields
  bounded 60 dpkg-query -W -f '${db:Status-Abbrev}\t${Package}\t${Version}\t${Architecture}\n'
} >"$report"
chmod 0644 "$report"
step restart-chrony
bounded 60 systemctl restart chrony
mv "$report" "$state/install-done"
