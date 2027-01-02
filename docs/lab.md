# The lab

The lab is the `lab` environment of [docs/acceptance.md](acceptance.md): five libvirt
virtual machines on one Linux host, the lab host. `labctl` builds, checks, snapshots,
reverts and removes it, and [hack/lab/lab.sh](../hack/lab/lab.sh) runs `labctl` there from
the development host, where the repository is checked out. This guide takes a clean lab
host through a build of the lab, the G0b and G1 runs and the other core cases, and back.

`<lab-host>` stands for the lab host as `ssh <lab-host>` reaches it from the development
host. Paths in commands that run on the lab host are relative to the home directory there.

The guide follows the code on main at
`a60691dfc9d1a417505850ea5c8c82559665a34fc5c26fb2b70efe108b1b521b`. A step marked *Not
yet run from this guide* has not been followed from this text, most because it needs a
lab host; where some of its lines were run as written at that commit, the step says
which. Build the lab from main, not from that commit. [The core cases on the
lab](#the-core-cases-on-the-lab) follows main at
`b030db9a99eb0168c8cd292ef53fcb7a26e677fdc6e54def04b092e4f8837e02`, which has the scripts it names.
[#2970](https://github.com/thc1006/dra-voip/issues/2970) tracks an automated run that
follows this guide on a clean host, using only the public documentation, and keeps the
output of each command.

On 2026-12-24 `lab.sh push`, `down`, `up`, `snapshot`, `check`, `g0run lab m01` and `revert`
ran in that order with the commands below, except that the call had another `-out`, from main
at `12892983f73d61599edf95c2fe4611222e38e7ad18c1d859042bb8dec06f758c`, and each exited 0. The
build is `lab-20261224T184654Z-3360`. That lab host had been set up for earlier builds, so this
was not the run on a clean host.

| VM | Runs | vCPUs | Memory | Disk | lab-mgmt | lab-media |
|---|---|---|---|---|---|---|
| `cp` | the control plane and Kamailio | 4 | 8 GiB | 20 GiB | 10.78.0.10 | 10.77.0.10 |
| `worker-a` | relay-1 | 4 | 6 GiB | 20 GiB | 10.78.0.11 | 10.77.0.11 |
| `worker-b` | relay-2 | 4 | 6 GiB | 20 GiB | 10.78.0.12 | 10.77.0.12 |
| `ua-1` | ua-a and ua-c | 2 | 2 GiB | 10 GiB | 10.78.0.21 | 10.77.0.21, 10.77.0.23 |
| `ua-2` | ua-b and ua-d | 2 | 2 GiB | 10 GiB | 10.78.0.22 | 10.77.0.22, 10.77.0.24 |

The libvirt domains are named `dravoip-lab-<VM>`. lab-mgmt, 10.78.0.0/24, is a NAT network
with the lab host at 10.78.0.1: the lab host reaches the VMs through it, and the VMs reach
the internet through it while they install. lab-media, 10.77.0.0/24, carries the calls.
The injector sends from the injection point, a network namespace on the lab host named
`dravoip-lab-injector` with 10.77.0.25 on lab-media; `labctl up` makes it and `down`
removes it.
[test/media/lab/inventory.go](../test/media/lab/inventory.go) holds these values.

## The development host

The development host builds the lab tools and the images. It needs Linux on amd64, Go
1.27 as `go.mod` names it, GNU make, a C compiler with a static C library for the clock
probes, podman for [hack/build-images.sh](../hack/build-images.sh), `jq`, and ssh and scp
to the lab host. The clone must use SHA-256 object IDs, as the repository does: `make lab-tools`
refuses any other commit ID. The commands for the development host run in the clone:

```
git clone https://github.com/thc1006/dra-voip.git
cd dra-voip
```

On Debian 13 the packages are `git make gcc libc6-dev podman jq curl openssh-client`. Its
`golang-go` is Go 1.24, so take Go from <https://go.dev/dl/>, unpack it into `/usr/local`
and put `/usr/local/go/bin` on `PATH`. After podman is installed, run
`systemctl --user daemon-reload && systemctl --user start dbus.socket`. Before that,
`hack/build-images.sh` stopped with `sd-bus call: Interactive authentication required.:
Permission denied`, as the user had no session bus.

## The lab host

The lab host needs what this list names. `labctl up` checks each item that names a
`precondition/<item>` before it changes anything, and refuses to build while one does not
hold; its message names the item.

- Debian 13 on amd64, and KVM: `/dev/kvm`, from nested virtualization when the lab host is
  itself a VM. The G0b baseline ran on kernel 6.12.88. Runs on a host whose kernel is not from
  the 6.12 series count as formal only once a G0b check suite has passed on that host with that
  kernel, as [Qualifying a lab host](#qualifying-a-lab-host) says.
  A lab host VM whose CPU reports an invariant TSC, as one defined with
  `<cpu mode='host-passthrough' migratable='off'/>` can, needs `clocksource=kvm-clock` on
  its kernel command line: its kernel otherwise switches to `tsc`, and the build checks of
  `labctl up` fail `clocksource/lab-host`. On a bare-metal lab host that check wants `tsc`;
  the lab VMs use `kvm-clock` either way. Give a lab host VM at least as many vCPUs as the
  lab VMs have together: 16, and 4 more while worker-c runs. On a 12-thread
  machine, with 12 vCPUs in the lab host VM and the five lab VMs running, lab VMs stopped
  answering ssh three times in about 20 minutes. The cause is not known.
- libvirt 11.3.0 and QEMU 10.0.13, from the Debian 13 packages `libvirt-daemon-system`,
  `libvirt-clients`, `qemu-system-x86` and `qemu-utils` (`precondition/libvirt`). An
  upgrade can move them; `apt-mark hold` keeps them.
  [Another libvirt or QEMU version](#another-libvirt-or-qemu-version) says what to do when the
  host has others.
- The tools labctl runs: `cloud-image-utils` for `cloud-localds`, `fdisk` for `sfdisk`,
  `e2fsprogs` for `debugfs`, `nftables`, `tcpdump`, `iproute2`, `chrony`, `curl` and
  `openssh-client`. The G0b archive and the G1 run also need `jq`, and the G1 run `kubectl`
  and `helm` on `PATH`. [The other core cases](#the-core-cases-on-the-lab) need these three
  too, and the G3 runner `git`.
- A user in the groups `libvirt` and `kvm`, so that `virsh -c qemu:///system` works
  without sudo, and who may run with `sudo -n` the root commands that
  [test/media/lab/sudo.go](../test/media/lab/sudo.go) allows. The G0b block also runs
  `sudo modprobe` over ssh, where sudo cannot ask for a password. `sudo.go` names `nftclock`
  and `injector` by the directory of the tool that runs them: `bin/` of the lab tools, and `bin/`
  of the stage for the stage's own tools. Three core cases run more as root than `sudo.go`
  lists: D11-G1 and D11 `nft -j list ruleset bridge`, and D13 `ip neigh replace` and
  `ip neigh del` after `ip netns exec dravoip-lab-injector`.
- `firewall_backend = "nftables"` in `/etc/libvirt/network.conf`
  (`precondition/firewall-backend`). libvirtd reads it when it starts, so restart libvirtd
  after the change while no libvirt network is active.
- No bridge netfilter: `br_netfilter` not loaded, or `net.bridge.bridge-nf-call-iptables`,
  `net.bridge.bridge-nf-call-ip6tables` and `net.bridge.bridge-nf-call-arptables` all 0,
  and no rule of the nftables bridge family that uses `ct`
  (`precondition/bridge-netfilter`).
- `net.ipv4.ip_forward` 1 (`precondition/ip-forward`). libvirt sets it when it starts
  lab-mgmt; labctl leaves that host-wide change to the operator.
- An untainted kernel: `/proc/sys/kernel/tainted` 0 (`precondition/taint`).
- chrony with a selected source, and serving its time to the VMs as a local reference
  (`precondition/chrony`). A file in `/etc/chrony/conf.d/` with these lines does it, after
  `sudo systemctl restart chrony`:

  ```
  local stratum 10 distance 0
  allow 10.78.0.0/24
  ```

  Use NTP servers that answer the lab host quickly: `sudo chronyc ntpdata` prints each
  one's `Peer delay`. On one lab host, servers from the pool that Debian's chrony uses by
  default answered in 180 to 370 ms and disagreed by up to 48 ms, and the VMs' clocks had not
  converged when `up` was stopped after 19 minutes. Why they were slow from there is not
  known. The clocks did converge in a build with four other servers that answered in about
  2 ms, polled with `minpoll 8 maxpoll 10` and started once the host's clock had settled. To
  name your own servers, comment out the `pool` line of `/etc/chrony/chrony.conf`, write a
  line `server <name> iburst` for each into `/etc/chrony/sources.d/dra-voip-lab.sources` and
  restart chrony. *Not yet run from this guide.*

  The source is an NTP server or, when the lab host is itself a VM, its hypervisor's clock
  through the KVM PTP device: `ptp_kvm` in a file in `/etc/modules-load.d/`, and in a file
  in `/etc/chrony/conf.d/`

  ```
  refclock PHC /dev/ptp0 poll 2 dpoll -2 prefer trust
  ```

  The first file loads the module from the next boot on. Run `sudo modprobe ptp_kvm` before
  the restart of chrony, which does not start without `/dev/ptp0`.

  `trust` keeps chronyd from rejecting the device when public servers, read through the
  VM's own network, disagree with it. After a restart of chronyd, wait 10 minutes before a
  run: the VMs needed up to 7.5 minutes to converge again.

- No route of routing table 52, which Tailscale uses, into 10.77.0.0/24 or 10.78.0.0/24
  (`precondition/table52`). Neither network may be in use on the host.
- While no libvirt network is active, the tables `ip libvirt_network` and
  `ip6 libvirt_network` hold only libvirt's empty template,
  [hack/lab/libvirt-network-empty.nft](../hack/lab/libvirt-network-empty.nft)
  (`precondition/libvirt-tables`). On a clean host both can still be missing after a restart
  of libvirtd. While one is, labctl waits up to 10 minutes for libvirtd to exit idle. Run no
  `virsh` meanwhile: each call keeps libvirtd running.
- In `MemAvailable`, the memory of the five VMs (24 GiB) and 256 MiB more for each, plus
  2 GiB for the host: 27.25 GiB (`precondition/memory`). The VMs can come to use all of
  their memory, and the host gets none of it back. `create-worker-c` checks nothing: D13
  needs 6.25 GiB more while worker-c runs. When the lab host is itself a VM, its hypervisor
  needs room for all of the VM's memory: a lab host VM that was partly swapped out stopped
  with the kernel panic `Host injected async #PF in kernel mode` during `up`.
- Transparent hugepage `defrag` at `defer` or `never` (`precondition/thp-defrag`), which
  each G0b run checks again, as a reboot of the lab host can undo it. QEMU asks the kernel
  to back a VM's memory with huge pages. At `madvise`, the kernel's default, and at `always`
  and `defer+madvise`, a fault on that memory can make the VM's CPU wait while the kernel
  compacts memory for one. With `defer` the kernel compacts in the background; with `never`
  the fault starts no compaction. On one lab host at `madvise`, UAs stopped sending for over
  100 ms in KubeVoIP runs of the case B02, and attempts were INVALID;
  [docs/baselines/g3.md](baselines/g3.md#b02) has the numbers.
- CPUs that no other load takes. A G0b run fails with `maintenance/steal-time` when steal
  takes 10% or more of the lab host's CPU time in any second of it. On a bare-metal lab host
  steal is always 0, so this check does not see other load there.
- Free space on the file systems of `/var/lib/libvirt/images/dravoip-lab` (27 GiB),
  `dra-voip-lab` (5 GiB) and `dra-voip-evidence` (3 GiB), added up where they share one,
  with 100,000 free inodes on each (`precondition/disk-space`, `precondition/inodes`).
- Outbound HTTPS: labctl downloads the Debian cloud image, and the VMs download their
  packages and images on their first boot.

These commands install the packages, except `kubectl` and `helm`, and make the settings that
every lab host needs, except the rule for `sudo -n`. When one of them fails, the ones after
it do not run: fix the cause and run the block again. If `/etc/libvirt/network.conf` has a
`firewall_backend` line without a `#`, set that line to `"nftables"` and leave the `echo`
line out of the block, as libvirt takes the first. Log in again afterwards, so that the
groups apply. A reboot sets `ip_forward` back; `defrag` is set to `defer` again at each boot,
from the file that the block writes to `/etc/tmpfiles.d/`. Before you run the block the first
time, note the value in brackets that `cat /sys/kernel/mm/transparent_hugepage/defrag` prints,
for [Restoring the host](#restoring-the-host). The block's two commands for `defrag` are *not
yet run from this guide*. The block keeps Debian's NTP pool: when its servers answer slowly,
name others as the list above says.

```
sudo apt-get update &&
sudo apt-get install -y libvirt-daemon-system libvirt-clients qemu-system-x86 qemu-utils \
  cloud-image-utils fdisk e2fsprogs nftables tcpdump iproute2 chrony curl openssh-client jq &&
sudo apt-mark hold libvirt-daemon-system libvirt-clients qemu-system-x86 qemu-utils &&
sudo usermod -aG libvirt,kvm "$USER" &&
echo 'firewall_backend = "nftables"' | sudo tee -a /etc/libvirt/network.conf &&
sudo systemctl restart libvirtd &&
sudo sysctl -w net.ipv4.ip_forward=1 &&
printf 'w /sys/kernel/mm/transparent_hugepage/defrag - - - - defer\n' |
  sudo tee /etc/tmpfiles.d/dra-voip-lab-thp.conf &&
sudo systemd-tmpfiles --create /etc/tmpfiles.d/dra-voip-lab-thp.conf &&
printf 'local stratum 10 distance 0\nallow 10.78.0.0/24\n' | sudo tee /etc/chrony/conf.d/dra-voip-lab.conf &&
sudo systemctl restart chrony
```

The lab host also needs `kubectl` and `helm` on its `PATH`. Install `kubectl` there:

```
curl -fsSLO https://dl.k8s.io/release/v1.38.0/bin/linux/amd64/kubectl &&
curl -fsSLO https://dl.k8s.io/release/v1.38.0/bin/linux/amd64/kubectl.sha256 &&
echo "$(cat kubectl.sha256)  kubectl" | sha256sum -c &&
sudo install -m 0755 kubectl /usr/local/bin/kubectl
```

[hack/fetch-helm.sh](../hack/fetch-helm.sh) downloads Helm v4.3.3 and v3.22.2 into
`_output/helm/<version>/helm` of the clone. The D11-G1 run of 2026-12-19 used v3.22.2. On the
development host:

```
hack/fetch-helm.sh
scp _output/helm/v3.22.2/helm <lab-host>:helm
ssh -t <lab-host> sudo install -m 0755 helm /usr/local/bin/helm
```

Two settings that labctl does not check stopped, or would have stopped, the lab on a lab
host that is a hardened cloud VM:

- The host's connections to the VMs take local ports from `net.ipv4.ip_local_port_range`.
  A firewall rule that drops by destination port without a `ct state` test, such as a
  Kubernetes guard left on 30000 to 32767, then drops a VM's reply when the range reaches
  those ports. A build phase fails with `ssh: connect to host 10.78.0.10 port 22:
  Connection timed out` while ping works. Keep the kernel's default range, 32768 to 60999,
  in a file of `/etc/sysctl.d/` that sorts after every file that sets
  `net.ipv4.ip_local_port_range`, then run `sudo sysctl --system`:

  ```
  net.ipv4.ip_local_port_range = 32768 60999
  ```

  Or put `ct state established,related accept` in the same chain, before the drops that
  could match it. An accept in another base chain does not help.
- An input chain with policy drop must accept what arrives on `lab-mgmt`, such as the VMs'
  NTP to chrony. A drop in any nftables table is final, so the accept goes into the chain
  that drops, before the drops that could match it: `iifname "lab-mgmt" accept` in the file
  the host loads at boot, such as `/etc/nftables.conf`, and in the live ruleset, for
  example `sudo nft insert rule inet filter input iifname "lab-mgmt" accept`.

These commands read the items on the lab host and change nothing. *Not yet run from
this guide.*

```
env LC_ALL=C virsh -c qemu:///system version
grep -n '^firewall_backend' /etc/libvirt/network.conf
lsmod | grep -E '^(br_netfilter|nf_conntrack_bridge) '
cat /proc/sys/net/ipv4/ip_forward /proc/sys/kernel/tainted
cat /sys/kernel/mm/transparent_hugepage/defrag
chronyc -c tracking | cut -d, -f1
chronyc -n sources
ip route show table 52
grep MemAvailable /proc/meminfo
cat /proc/sys/net/ipv4/ip_local_port_range
sudo nft list ruleset | grep -n -E 'policy drop|dport|lab-mgmt'
```

`virsh version` names libvirt 11.3.0 and QEMU 10.0.13; `chronyc -c tracking` prints the
reference `7F7F0101`, and one line of `chronyc -n sources` starts with `^*`, or with `#*`
when the source is the PTP device. The value of `defrag` is the one in brackets, `[defer]` or
`[never]`. On a host without Tailscale, `ip route show table 52` prints nothing or
`Error: ipv4: FIB table does not exist.` The port range is 32768 to 60999, or no rule that
drops by destination port reaches into it, and a chain with `policy drop` has a `lab-mgmt`
accept.

### Another libvirt or QEMU version

`labctl up` and `rebuild` compare the two versions that `virsh version` prints with the ones
in [test/media/labctl/prereq.go](../test/media/labctl/prereq.go), libvirt 11.3.0 and QEMU
10.0.13. With any other they stop, and no flag changes that. `rebuild` stops before it takes
the lab down:

```
precondition/libvirt: libvirt <version> and QEMU <version>, want 11.3.0 and 10.0.13
```

A new Debian revision of the same version, such as `11.3.0-3+deb13u3` after `11.3.0-3`,
passes. What counts is what `virsh version` prints on the lab host, not what Debian 13 ships: a
host whose held packages are still these two needs nothing from this section, and its lab
stays.

When it prints another version, install the two from Debian's snapshot archive at the time that
the lab VMs' packages come from. The pin puts that archive first for the packages of libvirt and
QEMU alone, also when a newer version is installed. If a lab is built on that host, first remove
it with `LAB_HOST=<lab-host> hack/lab/lab.sh run down` on the development host. After the block,
run `up`, `check` and `snapshot` again, as in [Building the lab](#building-the-lab). *Not yet run
from this guide.*

```
echo 'deb [check-valid-until=no signed-by=/usr/share/keyrings/debian-archive-keyring.gpg]' \
  'https://snapshot.debian.org/archive/debian/20261201T000000Z trixie main' |
  sudo tee /etc/apt/sources.list.d/dra-voip-lab.list &&
printf 'Package: src:libvirt src:qemu\nPin: origin snapshot.debian.org\nPin-Priority: 1001\n' |
  sudo tee /etc/apt/preferences.d/dra-voip-lab &&
sudo apt-get update &&
sudo apt-mark unhold libvirt-daemon-system libvirt-clients qemu-system-x86 qemu-utils &&
sudo apt-get install -y --allow-downgrades libvirt-daemon-system libvirt-clients qemu-system-x86 qemu-utils &&
sudo apt-mark hold libvirt-daemon-system libvirt-clients qemu-system-x86 qemu-utils &&
sudo systemctl restart libvirtd
```

On 2026-12-30 `apt-get -s install --allow-downgrades` with this source and pin chose
`11.3.0-3+deb13u3` and `1:10.0.13+ds-0+deb13u1` over the installed versions of Debian
unstable. It only simulates the install. These packages get no security updates while they
are held.

Each build records its versions, and `g0run` holds back a call on a host with others, with a
`libvirt-version` reason.

To move the lab itself to newer versions, change `wantLibvirt` and `wantQEMU` in `prereq.go`
in a pull request. That changes the platform of every later lab run, so propose it in an
issue first.

## Versions

[test/media/lab/versions.go](../test/media/lab/versions.go) pins what the VMs install,
[test/media/kamailiocfg/kamailiocfg.go](../test/media/kamailiocfg/kamailiocfg.go) the
Kamailio image by digest, and `images/` the RTPengine and pjsua images. Each build records
them in its `build.json` and `images.json`.

| What | Version |
|---|---|
| Debian cloud image | `debian-13-genericcloud-amd64-20261130-2678.qcow2` |
| Debian packages | snapshot.debian.org at `20261201T000000Z` |
| containerd | 2.3.9 |
| runc | 1.5.4 |
| kubeadm, kubelet and kubectl | v1.38.0, packages `1.38.0-1.1` from pkgs.k8s.io |
| cri-tools and kubernetes-cni | `1.38.0-1.1` and `1.9.1-1.1` |
| flannel | v0.28.11 |
| Kamailio | `ghcr.io/kamailio/kamailio-ci:6.1.6` |
| RTPengine | mr26.0.1.33 and mr26.3.1.8 |
| pjsua and pjsua-dtls | 2.18-35-g24abb067 |

Each VM installs them on its first boot with
[hack/lab/vm/install.sh](../hack/lab/vm/install.sh), which cloud-init runs.

## Building the lab

### Lab tools

`hack/lab/lab.sh push` makes `dra-voip-lab`, `dra-voip-lab/bin` and `dra-voip-lab/images`
with mode 0700 when they are missing, as labctl wants, then a new directory for the lab
tools with `mktemp -d` under `dra-voip-lab/bin`.

```
LAB_HOST=<lab-host> hack/lab/lab.sh push
ssh <lab-host> dra-voip-lab/bin/current/labctl version
```

`push` runs `make lab-tools` in a work tree with no changes, copies `labctl`, `g0run`,
`nftclock`, `pidwatch`, `ngquery`, `injector`, `resetprobe`, the clock probes `probe`
and `resp`, and `archive-suite.sh`, and checks each copy by its SHA-256. Its last line is
`dra-voip-lab/bin/current is <commit>.<random>`. `labctl version` prints the commit,
`dirty false` and `git describe`. `LAB_SSH_CONFIG=FILE` gives ssh a config file.

The other labctl steps run as `LAB_HOST=<lab-host> hack/lab/lab.sh run SUBCOMMAND ARGS...`.
It starts the subcommand as a job on the lab host and prints `job <ID>`, waits for it,
prints its output and `done <status>`, and exits with that status. A job runs for at most
6 hours and goes on when ssh drops: lab.sh then exits 6, and
`LAB_HOST=<lab-host> hack/lab/lab.sh status <ID>` later prints `done <status>`, `running`,
`canceled` or `unknown`; `cancel <ID>` stops it. One labctl or g0run at a time holds the
lab; another fails with `the lab is locked`.

### Image archives

`labctl up` loads both RTPengines into the workers, and pjsua and pjsua-dtls, the same with
OpenSSL, into the UA VMs, from archives in `dra-voip-lab/images` listed in `images.json`
there.
[hack/lab/images.sh](../hack/lab/images.sh) builds and saves the images on the
development host and writes `images.json`, with each image's ID, its archive's SHA-256 and the
commit. Like `lab.sh push` it wants a work tree with no changes, so its new directory is
outside the clone, here `~/lab-images`. *Not yet run from this guide.*

```
hack/lab/images.sh ~/lab-images
scp ~/lab-images/*.tar ~/lab-images/images.json <lab-host>:dra-voip-lab/images/
```

Kamailio needs no archive: the build pulls it on `cp` by its digest.

### Build

`labctl up` downloads the pinned Debian cloud image into `.cache/dra-voip-lab` on the lab
host, unless a copy with the pinned SHA-512 is there; `-base-image FILE` takes a copy
already on the lab host instead, which must have the pinned SHA-512 too.

```
LAB_HOST=<lab-host> hack/lab/lab.sh run up
```

It runs the phases `prereq`, `boot-files`, `disks`, `seeds`, `networks`, `table`, `injector`,
`domains`, `first-boot`, `cluster`, `images` and `checks`, and reads the host's state before
and after each. A build prints nothing of its own: the output ends with `done 0`. In the two
rebuilds of [docs/baselines/g0.md](baselines/g0.md#lab-rebuild), these phases took 395.5
and 317.3 seconds.

`-disk-cache unsafe` on `up` or `rebuild` makes QEMU ignore the guests' flushes to their
own disks, the qcow2 files of the VMs in `/var/lib/libvirt/images/dravoip-lab`, worker-c's
too. It holds for the build it makes: a `rebuild` without it builds with QEMU's default.
The seeds and every file of the host keep their flushes. It is for a lab host whose disk is
slow to flush: on one cloud VM a flush took 78 to 145 ms, a revert 7 to 9.7 minutes, and
pjsua in a UA missed the 20 s readiness check of the first call after a revert. A host
crash can then lose the VM disks' recent writes or break them, and as every build makes
these disks again, the cost is a `down` and an `up`. `build.json` records the mode as
`diskCache`, absent for QEMU's default; `create-worker-c` takes it from there. A
qualification of a lab host names the build record it ran on.

On that cloud VM, measured on 2026-12-19 from the same inputs, with a call placed right
after each revert:

| | QEMU's default | `-disk-cache unsafe` |
|---|---|---|
| `labctl up` | 17 minutes | 9 minutes |
| `labctl snapshot` | 7.5 minutes | 2 minutes |
| `labctl revert` | 9.7 minutes | 1.1 minutes |
| device flushes during the revert | 3,860, 145 ms each on average | 183, 107 ms each, all the host's own |
| from the callee's pjsua start to the caller's | 39.5 s | 1.7 s |

Over the 43 runs of a pre-qualification with `-disk-cache unsafe` on that host, the last
row had a median of 1.71 s and a 99th percentile of 3.38 s. On the lab host where the G0b
baseline ran, it was at most 5.07 s over its 592 recorded runs.

The build is named `lab-<UTC time>-<4 hex digits>`, and `dra-voip-lab/current` holds its
name. `dra-voip-lab/builds/<build>/` holds `build.json`, the cluster's admin `kubeconfig`,
in `ssh/` the key and `known_hosts` for the VMs, whose user is `dravoip`, and in `images/`
a copy of each media archive the build loaded, which `down` leaves in place;
`dra-voip-evidence/lab-build/<build>/build.json` is a copy of `build.json`, and
`network/<vm>/` beside it holds the netplan and networkd files of each VM's first boot.
From the lab host, with a `kubectl` within one minor version of v1.38 (*not yet run from
this guide*):

```
kubectl --kubeconfig dra-voip-lab/builds/$(cat dra-voip-lab/current)/kubeconfig get nodes
```

A failed phase leaves the build pending and failed, with the reason in `build.json`;
`labctl down` removes it.

### Checks, base snapshot and a first call

```
LAB_HOST=<lab-host> hack/lab/lab.sh run check
LAB_HOST=<lab-host> hack/lab/lab.sh run snapshot
LAB_HOST=<lab-host> hack/lab/lab.sh run g0run lab m01 -state dra-voip-lab -out m01-first
```

`check` runs the build's checks again and prints a line for each, `ok <check>` or
`FAIL <check>: <detail>`; it exits 1 when one fails. `snapshot` takes the base snapshot
`dravoip-base`, once per build: it records the cluster's health, shuts the VMs down one
at a time, snapshots each and starts the lab again. `g0run lab m01` places one call from
ua-a to ua-b and writes `smoke.txt` and `run.json` into `m01-first`. It is a smoke check
with the lab's gates, and exits 0 when they hold.

### When a step fails

labctl prints `labctl: ` and the error, and exits 1. A step that failed can be run again;
`up` cannot, until `down` has removed its failed build.

| Message | What to do |
|---|---|
| `precondition/not-clean: ... holds lab build ...; run labctl down first` | `lab.sh run down`, then `up` again. |
| `precondition/not-clean: the host holds lab resources` | A domain, network, file or nftables table of a lab that this state directory does not hold. `virsh list --all`, `virsh net-list --all`, `ls /var/lib/libvirt/images/dravoip-lab` and `sudo nft list tables` show it. |
| `precondition/libvirt: libvirt ... and QEMU ..., want ...` | [Another libvirt or QEMU version](#another-libvirt-or-qemu-version). |
| `precondition/<item>: ...` for another item | Set the item as [the lab host](#the-lab-host) describes; every failed item has its own line. |
| `base image ... has SHA-512 ..., not the pinned ...` | The file given with `-base-image` is not the pinned image. Give the right one, or leave the flag out: labctl then uses its cached copy, or downloads the image. |
| `<archive> has SHA-256 ..., not the pinned ...` | An archive in `dra-voip-lab/images` does not have the SHA-256 that `images.json` gives for it. Copy the archives and `images.json` to the lab host again, as in [Image archives](#image-archives). |
| `downloading <URL>: it has ..., not the pinned ...` | The URL sent another file than the pinned one, and labctl did not cache it. Try again later. For the base image, `-base-image` also takes a copy already on the lab host. |
| `labctl was built without a full commit ID` | Build labctl with `make lab-tools`, as `lab.sh push` does. |
| `the lab is locked (...)` | Another labctl or g0run holds the lab; the message names it. `lab.sh status` tells when a job ends. |
| `needs-revert: run ... left the lab to revert` in a run's precheck | `lab.sh run revert`. |
| `lab.sh` exits 6 | ssh dropped; the job goes on. `lab.sh status <ID>`. |
| `lstat /run/netns/dravoip-lab-injector: permission denied` | An `up` of an older labctl made `/run/netns` 0700. `sudo chmod 0755 /run/netns`, then the step again. |
| `INVALID` as the verdict of a run | The run was voided and does not judge the case. `verdict.json` of the variant, or the `run.json` that has the verdict, gives the reason. Run it again once, into a new directory, as [docs/acceptance.md](acceptance.md) allows. |
| `a formal attempt needs: ...` from the G3 runner | No run was made. Set what the message names, as [the G3 runner](#the-g3-runner) describes, and start the attempt again. |
| `precondition/kernel-module: sch_netem not loaded` | `sudo modprobe sch_netem` on the lab host, then the run again. |
| `lab.sh status` prints `unknown` | The job left no record of its end. Take the lab as unfinished: `revert`, or `down` and `up`. |

### Revert, rebuild and removal

`rebuild` has not yet been run from this guide.

```
LAB_HOST=<lab-host> hack/lab/lab.sh run revert
LAB_HOST=<lab-host> hack/lab/lab.sh run rebuild -m01
LAB_HOST=<lab-host> hack/lab/lab.sh run down
```

The sections below need a lab. After `down`, run `up`, `check` and `snapshot` again first, or
labctl stops with `no current lab build`.

`revert` forces each VM off, reverts it to `dravoip-base` and starts the lab once all five
are reverted. It then loads the lab's nftables table again, which the snapshots do not
hold, compares the cluster's health with the snapshot's and clears a needs-revert mark.
The G0b suites and the G1 lab run revert by themselves. So does the G3 runner,
except after a check with `-keep-failed` that is not PASS: it then prints the revert command.
Until the lab is reverted no G3 attempt starts, and one already running looks before each
revert whether the lab is kept, and leaves a kept lab as it is. A lab kept between that look
and the revert is still reverted. With `-keep-failed` the runner also reverts the lab when
the check was canceled, when the last variant stopped before its install, or when the runner
itself failed or could not mark the lab as kept.
`g0run lab` refuses a kept lab too, but d11.sh, g2path.sh, m04lab.sh and `labctl suite`
revert it. Use `-keep-failed` only for a check that someone watches, as other jobs on the
lab host may wait until the lab is reverted.

`rebuild` starts from the whole running lab of the current build, and with `-times N`
runs N cycles of `down`, a check that nothing of the lab is left, `up` and the base
snapshot, each with a new build and new host keys. With `-m01` each cycle ends with the
call of `g0run lab m01`. It writes a record of each cycle to
`dra-voip-evidence/G0/lab-build/rebuild-<build>.json`, whose `packagesDiffer` names the VMs
whose `install-done`, which has their packages, is not as in the build before. Before each
`down` it checks the
host as `prereq` does, and leaves the lab up if a check fails. Free memory, disk space,
inodes and the `libvirt_network` tables are checked only after `down`.

`down` removes the build that `current` or a pending build names: its domains, networks,
nftables table and files in `/var/lib/libvirt/images/dravoip-lab`, then its keys and seeds.
It changes nothing unless every lab resource on the host is proven to be the build's, and
then checks that none is left. Run again after a failure, it takes up where it stopped.
`-build <build>` names the build to remove.

### One worker's snapshot

*Not yet run from this guide.*

```
dra-voip-lab/bin/current/labctl worker-snapshot -vm worker-a -name d14 [-memory] [-lock-fd N]
dra-voip-lab/bin/current/labctl worker-revert -vm worker-a -name d14 [-lock-fd N]
dra-voip-lab/bin/current/labctl worker-snapshot-delete -vm worker-a -name d14 [-lock-fd N]
```

These commands restore one worker, never cp, which holds etcd. They run on the lab host
against the current build, refuse cp and the UAs, and print the step as one line of JSON:
`vm`, `name`, `op`, the snapshot's `state` (`shutoff` or `running`) and the `started` and
`ended` times around the virsh call. A runner that holds the lab lock passes it with
`-lock-fd`. Without `-memory` the worker is shut down, its disk is snapshotted and it is
started again, also when the snapshot fails; with `-memory` the snapshot is taken while it
runs. When a snapshot fails, a retry may find it there (`snapshot exists`): delete it with
`worker-snapshot-delete` and take it again. `worker-revert` refuses a snapshot taken in any
state but shut off or running. `worker-revert` saves the
worker's serial log, reverts it, boots a disk snapshot and checks that the worker runs on
the snapshot. A run deletes its snapshots with `worker-snapshot-delete`; the base revert
leaves them in place, and `labctl check` fails `snapshots/<vm>` for each one left.

### etcd's snapshot

*Not yet run from this guide.*

```
dra-voip-lab/bin/current/labctl etcd-snapshot -name d14 [-lock-fd N]
dra-voip-lab/bin/current/labctl etcd-restore -name d14 [-lock-fd N]
```

These run [hack/lab/vm/etcd.sh](../hack/lab/vm/etcd.sh) on cp: the first saves etcd to
`/var/lib/dravoip/etcd/d14.db` there, and the second puts that back in place of etcd's data.
cp keeps running, and so does Kamailio on it; kubelet, etcd and the API server stop for the
restore, which returns once the API server is ready. The restore raises etcd's revision by a
billion and marks the older ones compacted, as etcd's guide recommends for Kubernetes, so that
every client lists again; an object has the UID and `resourceVersion` that it had in the
snapshot. `etcd-restore` takes only a snapshot saved since the last restore, as the revision
would otherwise go back, and `etcd-snapshot` refuses a name that is there. Each prints the step
as one line of JSON: `name`, `op`, the `started` and `ended` times and etcdutl's status of the
snapshot. The base revert takes back both the data and the file.

### worker-c

*Not yet run from this guide.*

```
virsh -c qemu:///system destroy dravoip-lab-worker-a
kubectl --kubeconfig dra-voip-lab/builds/$(cat dra-voip-lab/current)/kubeconfig delete node worker-a
dra-voip-lab/bin/current/labctl create-worker-c [-base-image FILE] [-lock-fd N]
dra-voip-lab/bin/current/labctl join-worker-c -node worker-a [-lock-fd N]
dra-voip-lab/bin/current/labctl remove-worker-c [-lock-fd N]
```

D13 joins a new machine, worker-c, under the node name of an old worker. worker-c is not
one of the five VMs: the base snapshot, `check` and the G0b runs leave it out. With
`-g2` and `-worker-c`, which names worker-c's VM record, `g0run lab` places a call over the G2
path with worker-c in worker-a's place.
`create-worker-c` makes it from the base image as `up` makes a VM, with lab-mgmt and
lab-media address .13, its own MACs, taps `lg-worker-c` and `lm-worker-c` and its own
libvirt UUID, which the guest reads as its product_uuid, and waits for its first boot. Its
VM record goes to `dra-voip-evidence/lab-build/<build>/worker-c.json`. A run that cuts
its lab-media before the join names the tap `lm-worker-c`. The three worker-c commands print nothing
when they succeed. `join-worker-c` joins it with
kubeadm as the given node and waits until that Node is Ready. kubeadm refuses the join while
the old worker's Node is Ready. D13 cuts the old worker off first; by hand, the `virsh` and
`kubectl` lines stop it and delete its Node, and on the development host
`LAB_HOST=<lab-host> hack/lab/lab.sh run revert` brings both back.
After a failed join, remove worker-c and create it again, as nothing runs `kubeadm reset` on
it. `remove-worker-c` removes the domain and its files and leaves the Node to the run.
`revert` removes worker-c first, so an attempt leaves nothing of it. Remove worker-c before
`down`.

### ua-a behind a NAT

*Not yet run from this guide.*

```
dra-voip-lab/bin/current/labctl ua-nat-up [-lock-fd N]
dra-voip-lab/bin/current/labctl ua-nat-down [-lock-fd N]
```

`ua-nat-up` makes ua-1 the NAT of case N01, which keeps the port. It makes the network
namespace `dravoip-lab-uanat` on ua-1 with ua-a's inside address, 10.77.1.21, and translates
the UDP sent from it to 10.77.0.21. A run of N01 or N02 through `hack/lab/g2path.sh` makes and
removes its NAT by itself, N02's one that rewrites the port, and starts ua-a in the
namespace. `ua-nat-down` removes the
namespace, its veth and the nft table. It leaves IP forwarding on and conntrack's UDP timeouts
set in ua-1; `revert` undoes them. Both commands print nothing when they
succeed. A runner that holds the lab lock passes it to either command with `-lock-fd`.

## G0b runs

A G0b suite plans each item of the G0b baseline three times with an approved oracle, and
`labctl suite` runs it on the lab. [docs/baselines/g0.md](baselines/g0.md#g0b-baseline-in-the-lab)
records the counted baseline. With the lab tools pushed and the lab built, on the
development host: *Not yet run from this guide.*

```
LAB_HOST=<lab-host> hack/lab/lab.sh run revert
LAB_HOST=<lab-host> hack/lab/lab.sh run check
O=d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae.json
ssh <lab-host> install -d -m 0700 dra-voip-suites
scp test/media/oracle/approved/$O <lab-host>:dra-voip-suites/
ssh <lab-host> lsmod >~/lsmod-before.txt
ssh <lab-host> sudo modprobe nft_numgen
ssh <lab-host> dra-voip-lab/bin/current/g0run suite new -env g0b -oracle dra-voip-suites/$O -out-root dra-voip-suites
LAB_HOST=<lab-host> hack/lab/lab.sh run suite -dir dra-voip-suites/<suite> -oracle dra-voip-suites/$O
ssh <lab-host> sudo modprobe -r nft_numgen
ssh <lab-host> dra-voip-lab/bin/current/archive-suite.sh dra-voip-suites/<suite> -
LAB_HOST=<lab-host> hack/lab/lab.sh run revert
```

`g0run suite new` prints the suite's directory, `dra-voip-suites/<suite>`, whose
`suite.json` holds the plan. `-purpose check -only M01,T6/kill` plans a check of a few
items, and `-purpose robustness` plans M20 under netem jitter, by default a delay of 150 ms
and a jitter of 140 ms, or the delay and jitter of `-netem-delay-ms` and `-netem-jitter-ms`.
The robustness series judges calls only up to 70 ms of jitter. Over that, a suite is a
stress run: the receiver's jitter buffer conceals so many markers that a call made invalid
by its pre-injection placement is expected, and `robustness.txt` says so in its first lines
(#3310). `labctl suite` reverts the
lab before each item's group, after a run that was not kept and after a run that marks the
lab to revert, runs each call with `g0run lab variant` and judges it with
`g0run suite analyze`, which writes `SHA256SUMS` beside `suite.json`. The baseline suite
of 2026-12-13 ran for 2 hours 28 minutes, within the 6 hours a job may run.

The runs load no kernel module. T7 needs `nft_numgen` loaded, and a robustness suite
needs `sch_netem`, `sch_htb` and `cls_u32`; a run without them is held back with a
`kernel-module` reason. Unload what was loaded for the suite after it, and compare `lsmod`
with its list from before.

`archive-suite.sh DIR -` archives the suite on the lab host into `dra-voip-evidence/G0`:
each run's directory as `G0/<run>/`, and `suite.json` and `SHA256SUMS` as
`G0/index/g0b/<suite>.json` and `<suite>.SHA256SUMS`. It refuses a suite with a run not
yet captured or analyzed, a file that `SHA256SUMS` does not list or lists with another
hash, and a path it would overwrite.

### Qualifying a lab host

A lab host whose kernel is not from the 6.12 series is qualified for that kernel by a G0b
check suite of all 78 runs, planned with `g0run suite new -env g0b -purpose check` without
`-only` and run as above. The suite passes when `labctl suite` exits 0 and each of the 26
items held in all three attempts. It may run before or after the formal runs that need it.

An item holds when its runs come out as the item declares, which for some is a fail or a
void. The exit status alone does not say that the items held. On the lab host, this lists
every run that did not hold, with its failed judgments:

```
jq -r 'select(.outcome.holds | not) | [.runID, .caseID, .variant // "", (.judgments[]? | select(.result == "fail").id)] | join(" ")' dra-voip-suites/<suite>/*/run.json
```

The suite can repeat a run that was void or whose fault injection had no effect, and the
attempt then holds if the new run does. The new run's `reruns` in `suite.json` names the run
it replaced, which the command still lists. An attempt in which a run failed a check its item
needs does not hold, even if the suite repeated it for maintenance of the lab host.

When a suite ends with an item that did not hold, or exits 1 because two of T1's runs differ
by more than their limit, no formal run made on that host with that kernel before the suite
ended counts, and a later suite that passes does not change that. Formal runs made after it
count only once a later suite has passed. A suite that was stopped after an attempt that did
not hold, and was not finished, is treated the same. The record of the formal runs names the
kernel and every such suite started with it on that host, and says how each ended.

## The G1 lab run

D11-G1 is the G1 case judged on the lab. `go test -run 'TestD11$'` on the development host
runs each variant with [hack/lab/d11.sh](../hack/lab/d11.sh) on the lab host, copies what
the script collected and judges it; [docs/cases/g1.md](cases/g1.md#d11-g1) describes the
case. For each variant, d11.sh reverts the lab, installs dra-voip from a stage directory
on the lab host, sets up the variant, resets worker-a with `virsh reset` and collects the
records of the new boot.

### The stage

[hack/lab/g2stage.sh](../hack/lab/g2stage.sh) makes the stage on the development host, in a
clone with no changes at the commit under test: the images, a dra-voip-node image with the
`dravoip_faults` build of the binary for the `register-early` variant, a voip-relay image
with its `dravoip_faults` build for the gate fault cases, `RELAY_FAULTS` in `images.env`,
whose binary and `sbom.txt` stay in `relay-faults/` for their judge, a voip-kamailio-executor
image with its `dravoip_faults` build, `EXECUTOR_FAULTS`, SIPp's image in `sipp/`,
which only the UA VMs load, and the tools d11.sh runs. A formal run takes a stage from a clone
whose `.git` is a directory; `-check` also takes a `git worktree`, where Go writes the commit
into a binary too. `-rollback` also builds RTPengine mr26.3.1.8 for the rollback cases, into
`images-rollback/` and as `RTPENGINE_ROLLBACK` in `images.env`, and `-delayed` an image of
mr26.0.1.33 compiled with delayed endpoint learning as its default for F04, into
`images-delayed/` and as `RTPENGINE_DELAYED`. Copy the stage to the lab host.

```
hack/lab/g2stage.sh _output/d11-stage
scp -r _output/d11-stage <lab-host>:d11-stage
```

A formal run checks that the three image records name HEAD's commit and that
`dra-voip-node-faults.buildinfo` shows `-tags=dravoip_faults`, `vcs.revision=<HEAD>` and
`vcs.modified=false`. After each variant it also compares the commit label of each dra-voip
image that the Pods used with HEAD, and a run that would pass is INVALID when one differs.
d11.sh in a formal run creates `dra-voip-remote/QUIET`, which keeps the project's remote jobs
off the lab host, and makes `dra-voip-remote` when it is missing; a run with `-purpose=check`
does neither.

### The chart on the lab

d11.sh loads each `images/*.oci.tar` into containerd on cp and both workers and installs the
chart in `chart/` with `helm`, by image digest, with these values, which run voip-controller
on cp. `helm template` with the same values and digests of zeros renders the chart without
error; the install was not run from this guide.

```
helm install dra-voip <stage>/chart --kubeconfig <kubeconfig> --namespace dra-voip-system --create-namespace \
  --wait --timeout 5m --set witness.source=none --set 'managedNamespaces={voip-ns1}' \
  --set images.node=<NODE>@<digest> --set images.controller=<CONTROLLER>@<digest> \
  --set-json 'controller.nodeSelector={"node-role.kubernetes.io/control-plane": ""}' \
  --set-json 'controller.tolerations=[{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists", "effect": "NoSchedule"}]' \
  --set relay.image=<RELAY>@<digest> --set relay.rtpengineImage=localhost/dra-voip/rtpengine@<digest> \
  --set relay.protocol=1 --set relay.startDeadlineSeconds=0
```

Before the install it creates `/var/lib/dra-voip` on each worker for dra-voip-node's state
and the namespace `voip-ns1`. After it, `manifests` writes an EndpointOwnership with two
blocks for each worker, and `nftrules` the table `inet dravoip` that counts each block's
packets, which d11.sh loads on the worker with `nft -f -`. The relay Pods come from
`Relay` objects in `voip-ns1`. The revert before the next variant removes all of it.

### The run

*Not yet run from this guide.*

```
LAB_HOST=<lab-host> go test ./test/e2e/g1 -tags e2e -count=1 -timeout 150m -v -run 'TestD11$' \
  -args -env=lab -series=<s> -attempt=<n> -evidence=<dir> -stage=d11-stage -purpose=formal
```

`<s>` is the number of the series and `<n>` the attempt, 1 to 3.
Each attempt needs an evidence directory of its own, given as an absolute path: the test runs in
`test/e2e/g1` and reads a relative one from there. The test writes
`<dir>/D11-G1/<variant>/run.json` for each variant and the attempt's summary
`<dir>/D11-G1/series-<s>-attempt-<n>.json`. It logs a line such as `starting: PASS []`
for each variant, and the attempt's verdict last. `LAB_SSH_CONFIG=FILE` gives ssh a config file, as for
lab.sh.

`-run 'TestD11G2$'` runs [D11](cases/g2.md#d11), whose one variant `serving` installs the G2 path
and has a Serving relay that carries a call at the reset. `-oracle` names the approved oracle that
judges the first call. Of the three in `test/media/oracle/approved/`, only the one in this command
has a batch of calls from the lab:

```
LAB_HOST=<lab-host> go test ./test/e2e/g1 -tags e2e -count=1 -timeout 150m -v -run 'TestD11G2$' \
  -args -env=lab -series=<s> -attempt=<n> -evidence=<dir> -stage=d11-stage -purpose=formal \
  -oracle=d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae
```

A formal run also checks the executor's image record. Both calls of a formal run have
netem delay and jitter: load `sch_netem` on the lab host before it, besides the `sch_htb` and
`cls_u32` that `up` loads, or the calls do not start. Unload it after the run, as after a
suite. The verdict is in `<dir>/D11/serving/run.json`, and the attempt's summary in `<dir>/D11/`.

## The core cases on the lab

These are the core cases that [docs/acceptance.md](acceptance.md) judges on the lab, with what
runs each. The verdict of a case comes from the three attempts of a formal series. A run made
to follow this guide changes no row of that table.

| Runs with | Cases |
|---|---|
| `go test` on the development host, as in [the G1 lab run](#the-run) | D11-G1, D11 |
| `g2path.sh` of the stage, on the lab host | M01, and from its formal runs also M02, M21 and NG01; M20 |
| `m04lab.sh` of the stage, on the lab host | M04 |
| [the G3 runner](#the-g3-runner), on the lab host | the other 32, listed there |

The three attempts of a series have the same series number, and each writes into a new directory.
The commands below are for attempt 1. For attempt 2, give `go test` and the G3 runner `-attempt=2`,
change `-attempt 1` to `-attempt 2` in `$F` for `g2path.sh`, and set `M04_ATTEMPT=2` for
`m04lab.sh`. Attempt 3 takes 3 in the same places. [docs/acceptance.md](acceptance.md) has the rule
that makes one verdict of the three, and says which runs may be made again. For the core cases of
the G3 runner, its `audit-series` applies that rule, and for M01 and M20 its `audit-path`. No script
does for the others.

### M01, M20 and M04

*Not yet run from this guide.* [hack/lab/g2path.sh](../hack/lab/g2path.sh) and
[test/e2e/g2/m04/m04lab.sh](../test/e2e/g2/m04/m04lab.sh) are in [the stage](#the-stage) and run
on the lab host, with `kubectl`, `helm` and `jq` on `PATH`. `lab.sh run` does not start them. Run
them in a session that goes on when ssh drops, such as one of `tmux`, which
`sudo apt-get install -y tmux` installs. Each reverts the lab first, takes the lab lock, holds
`dra-voip-remote/QUIET` while it runs and writes into a new directory, its last argument. At the
end the lab still has the chart: revert it from the development host.

A check of M01 and of each variant of M04 needs only the stage:

```
d11-stage/g2path.sh d11-stage m01-check
d11-stage/m04lab.sh d11-stage m04-check
M04_WORKERB=1 d11-stage/m04lab.sh d11-stage m04-workerb-check
M04_LOAD=1 d11-stage/m04lab.sh d11-stage m04-load-check
```

The verdict is the first line of `verdict.txt` in that directory, and `verdict` in its
`run.json`. Both scripts exit 0 when the run passed and 1 when it did not, and 75 when the lab is
locked or the project's remote jobs on the host did not end in time.

A formal run has netem delay and jitter and is judged by an approved oracle. It needs `sch_netem`
loaded, as D11 does, the oracle file that [the G0b runs](#g0b-runs) copy to `dra-voip-suites`,
and a plan: a file that you write before the first formal run, with each case and variant, its
series and its attempts. Nothing checks what it says. The `run.json` of each formal call records
its SHA-256, in `call/` for M01 and M20 and in `call-a/` and each `call-n<i>/` for M04, so keep it
unchanged with the evidence. For example:

```
echo '{"series": 1, "attempts": [1, 2, 3], "cases": ["M01", "M20 port-block", "M20 stop-relay", "M04"]}' >plan.json
```

The blocks below share `$O` and `$F`, so run them in one shell.
This is attempt 1 of series 1 of M01, on the lab host:

```
O=$HOME/dra-voip-suites/d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae.json
F="-purpose formal -oracle $O -plan $HOME/plan.json -series 1 -attempt 1 -netem-delay-ms 150 -netem-jitter-ms 70"
sudo modprobe sch_netem
G0RUN_VARIANT="-case M01 $F" d11-stage/g2path.sh d11-stage m01-1
d11-stage/bin/path judge -formal m01-1
```

The verdict of a formal run comes only from `path judge -formal`, which `g2path.sh` does not run.
Run it whatever `g2path.sh` exited with, as neither that status nor `verdict.txt` uses the oracle.
Neither `g2path.sh` nor `m04lab.sh` makes a formal run on a stage that does not match its
`SHA256SUMS`. If `m01-1/commit`, the stage's commit, is not the one that g0run was built from, the
run cannot be PASS: it is FAIL if another judgment fails, and INVALID otherwise.
Without `m01-1/call/run.json`, as after 75, there is no run to judge. The judge prints M01's
verdict, writes it to `m01-1/call/run.json` and exits 0 only for PASS. From the same call it writes
the runs of M02, M15-MVP, M21 and NG01 to `run.json` in `m01-1/m02`, `m01-1/m15`, `m01-1/m21` and
`m01-1/ng01`. Read their verdicts there, as the exit status is M01's alone:

```
jq -r '[.caseID, .verdict.value] | join(" ")' m01-1/call/run.json m01-1/{m02,m15,m21,ng01}/run.json
```

M20 has two variants, each a run of its own, judged into `call/run.json` in the same way:

```
G0RUN_VARIANT="-case M20 -variant port-block $F" d11-stage/g2path.sh d11-stage m20-port-block-1
d11-stage/bin/path judge -formal m20-port-block-1
G0RUN_VARIANT="-case M20 -variant stop-relay $F" d11-stage/g2path.sh d11-stage m20-stop-relay-1
d11-stage/bin/path judge -formal m20-stop-relay-1
```

After the three attempts of a series, give [the G3 runner](#the-g3-runner)'s `g3run` their
directories in the order of the attempts, one variant at a time:

```
~/g3run audit-path m01-1 m01-2 m01-3
```

It prints the verdict of the series, with the reasons of each run that is not PASS, and exits 0
only for PASS. It prints none if the runs differ in case, variant, series, plan, oracle, commit or
images, or if a file that a `run.json` lists has changed. It does not read the runs that M01's call
makes for other cases.

A formal run of M04 is judged by `m04lab.sh` itself, into `verdict.txt` and `run.json` as a check
is. `M04_WORKERB=1` or `M04_LOAD=1` before the line gives the other variants:

```
M04_PURPOSE=formal M04_ORACLE=$O M04_PLAN=$HOME/plan.json M04_SERIES=1 M04_ATTEMPT=1 \
  d11-stage/m04lab.sh d11-stage m04-1
```

After the last run, `sudo modprobe -r sch_netem` on the lab host, and on the development host
`lab.sh run revert` and `lab.sh run check`.

### The G3 runner

*Not yet run from this guide.* [test/e2e/g3/cmd/run](../test/e2e/g3/cmd/run) runs an attempt of a
case: for each variant it reverts the lab, installs the stage, runs the case's driver and judges
what the driver left. At the end it reverts the lab and runs `labctl check`. It runs on the lab
host in a clone of the repository at the stage's commit, as it starts the drivers from there.
Build it on the development host, in the clone that made the stage:

```
CGO_ENABLED=0 go build -o _output/g3run ./test/e2e/g3/cmd/run
scp _output/g3run <lab-host>:g3run
```

Then on the lab host, in a session that goes on when ssh drops, as above:

```
sudo apt-get install -y git
git clone https://github.com/thc1006/dra-voip.git
cd dra-voip
git checkout "$(cat ~/d11-stage/commit)"
~/g3run -env=lab -stage=$HOME/d11-stage -evidence=$HOME/g3-evidence K05
```

With `-dry-run` before the case it prints the steps and runs none, also on a host without a lab.
Given `-seed=<seed>` too, it prints the variants in the order that an attempt with that seed runs
them in.
Each printed line that has `test/e2e/` in it is a variant's driver script, with the variables that
select the variant before it and its evidence directory after it. The last part of that directory
is the variant's name. The sections of [docs/cases](cases/) say what each case does. Variants
named after the case run alone; without them all run. The run's purpose is `check` unless `-purpose=formal` is given. A
formal attempt runs all variants, takes `-series=<s>` and `-attempt=<n>`, and refuses to
start unless the clone has no changes, the stage is from its commit and matches its
`SHA256SUMS`, `dra-voip-remote/QUIET` exists, none of the project's remote jobs runs on the
host, and transparent hugepage `defrag` is at `defer` or `never`. A check with `-preflight`
refuses in the same way. The runner does not create `QUIET`. Each attempt of a case, a check
included, needs an evidence directory without an earlier attempt of that case. The runner starts
in the clone:

```
cd ~/dra-voip
mkdir -p ~/dra-voip-remote && touch ~/dra-voip-remote/QUIET
~/g3run -env=lab -stage=$HOME/d11-stage -evidence=$HOME/g3-formal-1 -purpose=formal -series=1 -attempt=1 K05
rm ~/dra-voip-remote/QUIET
```

| Cases to name | What they need besides the stage |
|---|---|
| K05, K06, F06, M18, NG02, NG03, NG07, NG08, D03, D12, D14, F02, F03, X03 | nothing |
| M05, M10, M11, M12, M13, M14, M16, M17, NG05, NG11, NG13 | for a formal attempt, `sch_netem` loaded on the lab host as for M01 |
| D08 | the second stage below |
| D13 | room for worker-c: 6.25 GiB more memory and 4 more vCPUs |

The runner also takes cases that are not core. Of those, M06, M08, M09, M09-MVP, M19, NG14, NG15
and X04 need `sch_netem` for a formal attempt too. M19 and NG15 need a stage that
`hack/lab/g2stage.sh -rollback` made.

D08's variants `node-upgraded` and `node-rolled-back` start from an older dra-voip-node, which the
stage has to hold too. Make this second stage in the same clone, at the same commit as
`d11-stage`, and give the runner `-stage=$HOME/d08-stage`:

```
hack/lab/g2stage.sh -base e1dd36456772b159acd48a8a897092a8d7e44555e17dd1da53a6eff6cd46b154 _output/d08-stage
scp -r _output/d08-stage <lab-host>:d08-stage
```

The stage was made with that older commit when this guide was followed. D08's formal series
started from `c4f02e65e58903041f4b4a23dd127cbbe336ffe608b2af0f82491bda8290d0d7`. Another
earlier commit of main can stand in its place. Its `SupportedSchemas` in
[internal/state/schema.go](../internal/state/schema.go) must have the `TargetSchema` of the
stage's commit, or the older dra-voip-node does not start again in `node-rolled-back`.

Five core cases are judged from the runs of another case and cannot be named: NG04 from M17's
`listen` and `bound`, NG06 from K06's `second-start`, NG09 from M10, NG10 from M16, and NG12
from M14, except its `reinvite-cancel`.

The last line that the runner prints has the verdict of the attempt, such as
`K05 series 1 attempt 1: PASS []`. Above it is one such line for each other case judged from its
runs. The runner exits 0 only if all of them are PASS. In the evidence directory:

- `<case>/<variant>/run.json` has the variant's verdict, and `driver.log` beside it what the
  driver printed.
- `<case>/series-<s>-attempt-<n>.json` is the summary of the attempt, with its verdict.
- `<case>/also/<other case>/` holds a `run.json` for each variant, and a summary, of a case
  judged from these runs.

After the three attempts of a formal series, give the same `g3run` their `-evidence` directories, in
the order of the attempts. For an attempt that was run again, give the directory of the rerun.

```
~/g3run audit-series -series=1 K05 $HOME/g3-formal-1 $HOME/g3-formal-2 $HOME/g3-formal-3
```

It prints the verdict of the case and of each case judged from its runs, and exits 0 only if all of
them are PASS. It prints no verdict if one of these files is missing, or if:

- a summary, a `run.json` or a file that a `run.json` lists has changed;
- a `run.json` has no `driver-log` in its list of files, or one that does not name `driver.log`;
- two of the runs have the same run ID;
- the runs are of more than one commit, `INVALID` ones too;
- a variant had other images in one attempt than in another (a run that is `INVALID` for every
  case judged from it does not count);
- a run lists no image, or one without an ID, with the same exception;
- `plan.json` is not the plan of the attempt, or a run has another seed than it;
- a `verdict.json` has another case, observation or verdict than the `run.json` beside it;
- a verdict does not follow from the observations beside it;
- a run in `also` is not the run of the same variant beside `also`, or has other observations of the
  runner, whose names start with `g3-`;
- `SHA256SUMS` has anything but the hash of the summary beside it and, outside `also`, then that
  of `end-check.txt`, which the runner adds only when `labctl revert` and `labctl check` both
  exited with 0;
- `end-revert.txt` is not empty, or `end-check.txt` has a check that failed.

A summary of the runner has `"format": 1`. If a summary has no `format`, its `SHA256SUMS` may lack the
line of `end-check.txt`. The command then says so on stderr, since it does not notice if
`end-check.txt` was cut or if `labctl` did not exit with 0.

The runs of a summary without a `format` may list an image without an ID. The command names it on
stderr, and compares it with the other attempts by its name and reference.

A summary without a `format` may also lack the list `missing`, which does not change the verdict. Any
list that is there has to be the one of its runs.

It does not read the captures and logs again. `test/e2e/g3/cmd/judge` does. That command replaces
`verdict.json` when it is given `-overwrite`, so give it a copy of the evidence.

`audit-check` reads one check in the same way. The check has to be of the commit given and to have
run all variants. If it ran with `-series` or `-attempt`, give `audit-check` the same. With `core`
in place of the case it reads a check of each case in the table above, all in the same `-evidence`
directory, and says why for each case that it prints no verdict of. It takes B01 and B02 too, which
`audit-series` refuses, as those are judged from pairs of runs. A check does not count for
[docs/acceptance.md](acceptance.md), which takes formal series only.

For M19 and NG15 both print `without dtls`: `g2path.sh` runs the variant `dtls`, and the case is
PASS only if its series is PASS too.

`-commit` is the commit of the clone that the check ran from. Only with `-preflight` does a check
refuse a stage of another commit.

```
~/g3run audit-check -commit="$(git rev-parse HEAD)" K05 $HOME/g3-evidence
```

### The times of X04

*Not yet run from this guide.* [test/e2e/g2/x04timing](../test/e2e/g2/x04timing) runs X04's `main`
20 times with the G3 runner and reports how long the steps of the handover took. Build both on the
development host, in the clone that made the stage, without changes in it:

```
for c in g3/cmd/run g2/x04timing; do
  CGO_ENABLED=0 go build -o "_output/$(basename "$c")" "./test/e2e/$c"
done
scp _output/run <lab-host>:g3run
scp _output/x04timing <lab-host>:x04timing
```

On the lab host, in a session that goes on when ssh drops, as above, and in the clone at the
stage's commit, it prints the 20 commands and runs none. With `-execute` it runs them, each of
which reverts the lab:

```
cd ~/dra-voip
~/x04timing -stage=$HOME/d11-stage -evidence=$HOME/x04-timing
sudo modprobe -a sch_netem sch_htb cls_u32
mkdir -p ~/dra-voip-remote && touch ~/dra-voip-remote/QUIET
~/x04timing -stage=$HOME/d11-stage -evidence=$HOME/x04-timing -execute
rm ~/dra-voip-remote/QUIET
```

It stops at the first run that does not count, such as one that is not a PASS or whose times cannot
be read. A run does not count either if the clone, the stage, the runner or the lab's build is not as
it was at the start once the run has ended. The study does not go on with that directory later: start
again with another. `run-<n>/runner.log` has what the G3 runner printed.

After a first ^C it finishes the run in hand, which reverts the lab, and starts no other. A second
one stops that run too. If you stopped a run, or the runner or the host died in the middle of one,
revert the lab. After the study, unload with `sudo modprobe -r` the modules that were not loaded
before.

After the last run it prints the report, as JSON. `~/x04timing -report=$HOME/x04-timing` prints it
again from the evidence, also of a study that stopped, with why a run does not count. The times are
worker-a's time since boot, in nanoseconds, from the events that its dra-voip-node logged. The
statistics of each interval are there only if all 20 runs count.

### The time until a block is used again

*Not yet run from this guide.* [test/e2e/g2/reusemeasure](../test/e2e/g2/reusemeasure) compares two
builds of dra-voip-node, A and B, by the time from the end of a relay until its block is Available,
and from then until the next relay on the block is a Kamailio candidate. Build it on the development
host and copy it:

```
CGO_ENABLED=0 go build -o _output/reusemeasure ./test/e2e/g2/reusemeasure
scp _output/reusemeasure <lab-host>:reusemeasure
```

On the lab host, make the plan once. It has 42 pairs of runs, in an order that the seed draws:

```
mkdir ~/reuse-study && ~/reusemeasure plan <seed> >~/reuse-study/plan.json
```

Before each run, have the run's build of dra-voip-node on both workers, the chart with one block on
worker-a, one relay on it that is a candidate, and a second relay for worker-a that waits Pending
for the block. There must be no calls. Start `watch`, and delete the first relay's Pod once it
prints `ready`. In a run whose `restart` is true in the plan, also delete dra-voip-node's Pod on
worker-a while the block is Cleaning or Cooling:

```
b=~/dra-voip-lab/builds/$(cat ~/dra-voip-lab/current)
~/reusemeasure watch -kubeconfig=$b/kubeconfig -ssh=$b/ssh -addr=10.78.0.11 -node=worker-a \
  -block=<block> ~/reuse-study/<run>
~/reusemeasure read ~/reuse-study/<run>
```

`watch` ends when the second relay is a candidate. It changes nothing on the lab. `read` prints the
times of the run, or why it does not count. Make the second run of a pair right after the first,
with the relay that came in the first and without a reboot of worker-a. A run that failed because of
the lab or of `watch` is repeated together with the other run of its pair: move both directories to
other names first. A run that failed for another reason is not repeated, as the build may be the
cause.

`~/reusemeasure compare ~/reuse-study` prints the medians of both builds and of their paired
difference, and exits 0 only if all 84 runs count. The intervals are in nanoseconds on worker-a's
clock, each as its least and its most.

## The G4 cases on the lab

None of these is a core case. Their verdicts are in [docs/acceptance.md](acceptance.md) too, each
from formal series of three attempts, and [docs/cases/g4.md](cases/g4.md) says what each does. N03
needs hosts outside the lab and is BLOCKED. *Not yet run from this guide.*

`g2path.sh` runs these, one variant at a time:

| Case | Variants |
|---|---|
| N01 | `preserve` |
| N02 | `rewrite`, `return-dropped` |
| X01 | `first`, `second` |
| F05 | `wrong-key`, `replay` |
| M15-P2 | `update`, a call of 11 minutes |
| M19, NG15 | `dtls`, on relays with the RTPengine mr26.3.1.8 of the [image archives](#image-archives) |

A formal run is made as one of [M20](#m01-m20-and-m04) is, with `sch_netem` loaded and with the
same `$O` and `$F`, whose 150 ms of delay and 70 ms of jitter M15-P2, M19 and NG15 require. Name
the case and variant in the plan. This is attempt 1 of N01, on the lab host:

```
G0RUN_VARIANT="-case N01 -variant preserve $F" d11-stage/g2path.sh d11-stage n01-preserve-1
d11-stage/bin/path judge -formal n01-preserve-1
```

[The G3 runner](#the-g3-runner) runs the others, all variants of a case in each attempt:

| Case to name | Variants | What a formal attempt needs |
|---|---|---|
| M09, for M09-P2 | `change`, `refused`, `restart` | `sch_netem` |
| NG14 | `refuse`, `cancel` | `sch_netem` |
| M19 | `refuse`, `mixed` | `sch_netem` and the stage below |
| NG15 | twelve, from `untracked` to `gate` | `sch_netem` and the stage below |
| D09-P2 | `works` | nothing more |
| N02-REPAIR, the part of N02 after a repair | `move` | nothing more |

The timer part of NG14 is judged from M15-P2. M19 and NG15 need a stage with RTPengine mr26.3.1.8.
Make it in the clone that made `d11-stage`, at the same commit:

```
hack/lab/g2stage.sh -rollback _output/g4-stage
scp -r _output/g4-stage <lab-host>:g4-stage
```

Then on the lab host, with `QUIET` as for a formal attempt of K05:

```
cd ~/dra-voip
~/g3run -env=lab -stage=$HOME/g4-stage -evidence=$HOME/g4-formal-1 -purpose=formal -series=1 -attempt=1 M19
```

Three attempts make a verdict by the rule for [the core cases](#the-core-cases-on-the-lab):
`~/g3run audit-series` applies it to the cases of this second table, and `~/g3run audit-path` to
those of `g2path.sh`.

## Restoring the host

`revert` leaves the lab at its base snapshot, and `down` removes it. What `down` leaves
on the lab host, and what to undo by hand to give the host back as it was, is listed
below. *Not yet run from this guide.*

- `dra-voip-lab`: the pushed tools in `bin/`, the image archives, the jobs' logs, each
  build's records in `builds/`, and `persistent/`. `.cache/dra-voip-lab` holds the base
  image, `dra-voip-evidence` the evidence, and `dra-voip-suites`, `d11-stage` and
  `dra-voip-remote` what the runs above used, besides `plan.json`, the clone `dra-voip`,
  `g3run`, `x04timing`, `reusemeasure`, `d08-stage`, `g4-stage`, `g3-evidence`, `g3-formal-1`,
  `g4-formal-1`, `x04-timing`, `reuse-study` and the directories you named for the runs' output. `dra-voip-d11` holds D11's plans and oracle, and what `d11.sh` collected in each
  run of D11-G1 and D11. The test copies that to the development host, except the directories
  `runs/<run>.host`, which have the lab host's own nftables rules, ip rules and routing table 52.
  `.dra-voip-lab.lock` is the lab lock's file. Remove what is not kept.
- libvirt's AppArmor profile of each lab VM, `/etc/apparmor.d/libvirt/libvirt-<UUID>`,
  which libvirt keeps after the VM ends and `down` leaves. Each VM has a fixed UUID, so a
  later build reuses its profile, and `dra-voip-lab/persistent` records each profile's
  first SHA-256 for that build to compare. To give the host back, remove these files with
  sudo after `down`, together with `dra-voip-lab/persistent`. The UUIDs are
  `d53e25a8-fc83-5525-bf5a-1a69f1c9fc22` for `cp`, `7c355ab0-e830-56cc-aa5c-8b3b328b2908`
  for `worker-a`, `a1fe0485-5b9a-55de-8c7b-b40447deca69` for `worker-b`,
  `d786b696-68ac-5196-a6f2-b341161a39c3` for `ua-1`,
  `6e4b6a9b-0d6f-54e7-a025-1d5992e153b4` for `ua-2`, and
  `7cff7bb0-4e0f-5685-84ed-838df2b627c7` for D13's `worker-c` if a run made it.
- Kernel modules loaded for a suite: `sudo modprobe -r` each, and compare `lsmod` with its
  list from before. `up` also loads `cls_u32` and `sch_htb`, so a list saved after `up` has
  them: after `down`, remove them too, unless the host had them before the lab.
- The packages that the blocks above installed and the host did not have before, `tmux`
  and `git` among them, and `kubectl` and `helm` in `/usr/local/bin`. The files `kubectl`,
  `kubectl.sha256` and `helm` in the home directory are from their installation.
- The host settings made for the lab, in reverse: the chrony files, the `pool` line of
  `/etc/chrony/chrony.conf` if you commented it out, and a restart,
  `ptp_kvm`, `net.ipv4.ip_forward`, the file with `net.ipv4.ip_local_port_range`, the
  `lab-mgmt` accept in the boot file and in the live ruleset, `firewall_backend` and the
  libvirtd restart, the bridge netfilter settings, the sudo rule, the group memberships,
  `apt-mark unhold`, and
  `/etc/apt/sources.list.d/dra-voip-lab.list` and `/etc/apt/preferences.d/dra-voip-lab` if
  you made them. Remove `/etc/tmpfiles.d/dra-voip-lab-thp.conf`, and set `defrag` to the value
  you noted, for `madvise` with
  `echo madvise | sudo tee /sys/kernel/mm/transparent_hugepage/defrag`.
