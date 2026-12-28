# Exclusive CPUs for relays

This file records the lab series of
[#2634](https://github.com/thc1006/dra-voip/issues/2634): whether exclusive CPUs from
[dra-driver-cpu](https://github.com/kubernetes-sigs/dra-driver-cpu) protect a relay's media
from a CPU-bound neighbour on the same node.
[g4-cpu-request.md](g4-cpu-request.md) records a later series with a neighbour that
requests CPUs.

The series ran on 2026-12-14 on the G0b lab: five VMs on one host with an AMD EPYC 7R32.
relay-1 ran on worker-a, a VM with 4 vCPUs and one NUMA node, Debian 13 with kernel
6.12.118, Kubernetes v1.37.4 and containerd 2.3.8. The lab was reverted to its base
snapshot before the series and after it.

The scripts and raw outputs behind these results are not in this repository. The
maintainer keeps them; the hash of the archive's `SHA256SUMS` file is at the end of this
file.

## How the runs were made

dra-driver-cpu v0.3.1 ran on worker-a from its chart 0.3.1, with its defaults: one device
per NUMA node, so one device with 4 CPUs, and no reserved CPUs. Its image was
`registry.k8s.io/dra-driver-cpu/dra-driver-cpu:v0.3.1@sha256:2f9e2ee2ef932471b7b611ee875e8ad6851508eb1591881ceb870e3ae3b0d861`.

relay-1 ran RTPengine mr26.0.1.30 from this project's image, forwarding in user space
(`--table=-1`) on media ports 20000 to 20255, with RTPengine's default threads and the
default scheduling policy. Its Pod had what voip-controller gives a relay Pod: host
network, user and group 10001, no capabilities, the RuntimeDefault seccomp profile, node
affinity to worker-a, and no CPU request. It ran RTPengine as the container's command,
without voip-relay and without a port block, since the lab has no dra-voip-node.

Each run used one of four arms:

| Arm | Neighbour | relay-1 |
|---|---|---|
| none | no | as above, BestEffort |
| neighbour | yes | as above, BestEffort |
| request | yes | CPU request and limit of 1, Burstable |
| exclusive | yes | CPU request and limit of 1 and a claim of 1 `dra.cpu/cpu` from the class `dra.cpu` |

The neighbour was a BestEffort Pod on worker-a with four busy loops, one per vCPU. relay-1
was created 5 to 6 s after the neighbour was ready. In the exclusive arm the driver gave
relay-1 CPU 0 alone and moved the neighbour to CPUs 1 to 3; each run records both CPU
lists.

In each run, cp set up 52 calls with RTPengine's NG offer and answer. ua-1 and ua-2 then
sent one 172-byte PCMU packet per call every 20 ms for 60 s, with the calls' phases spread
over the 20 ms: 312,000 packets through relay-1. tcpdump on the lab host captured
worker-a's tap with nanosecond timestamps. The relay's delay per packet is the time from a
packet's arrival at relay-1's media port to its copy leaving relay-1, paired by SSRC,
sequence number and timestamp. A run's measure is the 99.9th percentile of that delay.
Loss per leg is what one UA sent less what the other received.

The 40 runs ran in one fixed random order, drawn with seed 82338310422164.

## Differences from the plan in #2634

* The calls were RTP streams on NG sessions, not two oracle calls and 50 SIPp calls: no
  SIP, no Kamailio and no pjsua took part. So empty jitter buffers at the receivers were
  not counted. The counts of packets the relay held over 20 ms and over 60 ms stand in for
  them.
* relay-1 ran RTPengine without voip-relay and without its port block claim, as noted
  above.
* Where the media NIC's interrupts went was not fixed in advance; see below.

## Results

Every run carried all 312,000 packets through relay-1, none was lost on any leg, and
tcpdump dropped none. All relay threads ran under SCHED_OTHER. The measure of each run is
its relay delay p99.9:

| Arm | Runs | p99.9, median | p99.9, lowest to highest | Packets held over 20 ms | over 60 ms |
|---|---|---|---|---|---|
| none | 10 | 0.78 ms | 0.54 to 1.29 ms | 16 | 2 |
| neighbour | 10 | 1.80 ms | 1.00 to 4.90 ms | 45 | 1 |
| request | 10 | 0.85 ms | 0.57 to 4.79 ms | 180 | 4 |
| exclusive | 10 | 2.03 ms | 0.83 to 18.98 ms | 706 | 8 |

Per run, in run order (run number and p99.9 in ms):

* none: 01 0.55, 03 1.29, 09 0.83, 20 0.86, 25 0.54, 26 1.14, 28 0.73, 31 0.62, 32 0.55, 37 1.04
* neighbour: 06 2.43, 07 4.90, 16 3.22, 22 1.26, 24 1.37, 27 2.22, 29 1.48, 35 1.00, 36 2.13, 40 1.19
* request: 04 0.58, 08 4.79, 10 1.42, 11 0.82, 12 0.57, 15 0.65, 17 1.01, 19 0.87, 30 0.79, 39 3.42
* exclusive: 02 0.98, 05 18.98, 13 4.81, 14 1.83, 18 1.39, 21 0.94, 23 7.53, 33 0.83, 34 2.23, 38 4.37

Over each run, worker-a's CPUs were 11 to 12 % busy in the arm none, 100 % in the arms
neighbour and request, and 83 % in the arm exclusive, where the relay's CPU 0 was not
kept busy by the neighbour. Steal time stayed at or below 0.1 %.

## Verdicts

Both comparisons are one-sided exact Mann-Whitney tests on the runs' p99.9, 10 runs
against 10, with Holm's correction over the two. The differences are those of the arms'
medians.

* The neighbour is not harmful by the rule. It raised the median p99.9 by 1.02 ms, from
  0.78 to 1.80 ms, which is below the 2 ms the rule asks for, although the rise is clear
  (U = 95, p = 0.0001, after Holm 0.0002).
* Exclusive CPUs do not help by the rule. The arm exclusive had a median p99.9 1.18 ms
  higher than the arm request, not 2 ms lower (U = 21 for request above exclusive,
  p = 0.99).

A CPU request and limit of 1 alone brought the median back to 0.85 ms, 0.07 ms above no
neighbour (one-sided p = 0.16 for request above none).

So, by the rules of #2634, the neighbour does not slow the relay enough, a CPU request is
enough, and exclusive CPUs do not help. The issue's plan is that the profile is then not
added.

## The media NIC's interrupts

worker-a's media NIC is a virtio device with one receive and one transmit queue and no
receive packet steering. Read on worker-a during run 08 from `/proc/interrupts`,
`/proc/softirqs` and `/proc/irq/<n>/effective_affinity_list`, its receive interrupt went
to CPU 1 and its transmit interrupt to CPU 2, and NET_RX softirqs ran on CPUs 1 and 2
(totals at that time):

| | CPU 0 | CPU 1 | CPU 2 | CPU 3 |
|---|---|---|---|---|
| receive interrupts (irq 39) | 0 | 1,886,186 | 0 | 0 |
| transmit interrupts (irq 40) | 0 | 0 | 2,608,549 | 0 |
| NET_RX softirqs | 408 | 1,725,008 | 1,989,825 | 7,422 |

In every run of the arm exclusive the driver gave relay-1 CPU 0 and moved the neighbour to
CPUs 1 to 3. The kernel therefore handled relay-1's received packets, and the completions
of the ones it sent, on CPUs that the neighbour kept busy, while relay-1's own CPU was
about a third busy. The arm exclusive measured
the driver with that placement, which the rules of #2634 did not fix in advance.

## Exploratory addendum: interrupts on the relay's CPU

This addendum is outside the rules of #2634 and decides nothing. Right after the 40 runs,
10 more ran in a fixed random order drawn with seed 61705518937212: 5 of the arm exclusive
and 5 of the arm exclusive-irq, which is the arm exclusive with the media NIC's interrupts
moved to relay-1's CPU for the run (`smp_affinity_list` of each of its interrupts) and set
back to the CPU each was delivered to before.

Every run recorded where its interrupts were delivered: CPU 0 in the arm exclusive-irq,
CPUs 1 and 2 in the arm exclusive. Every run carried all 312,000 packets and lost none.

| Arm | Runs | p99.9, median | p99.9, lowest to highest | Packets held over 20 ms | over 60 ms |
|---|---|---|---|---|---|
| exclusive | 5 | 3.11 ms | 1.28 to 28.97 ms | 631 | 51 |
| exclusive-irq | 5 | 3.25 ms | 0.77 to 22.60 ms | 759 | 3 |

Per run: exclusive 43 8.94, 44 1.57, 47 1.28, 49 3.11, 50 28.97; exclusive-irq 41 0.77,
42 22.60, 45 5.70, 46 3.02, 48 3.25.

Moving the interrupts to relay-1's CPU did not lower the delay (one-sided Mann-Whitney
p = 0.5), so the interrupt placement does not explain why the arm exclusive did worse than
the arm request. Two candidates were not tested. RTPengine started 4 poller threads, one
per CPU it sees, and in the arm exclusive they all shared 1 CPU. And relay-1's CPU was
about a third busy in that arm, while the neighbour kept every CPU busy in the arm request.

## Evidence

The maintainer keeps the scripts, the records of each run and the tap captures of all 50
runs and of 5 pilot runs of 20 s, which are not counted. The SHA-256 of the archive's
`SHA256SUMS` file is
`1658e106f638564e4599f053d7b74c0c94e7588492400caae1462f8e869a6dce`.
