# A relay beside a neighbour that requests CPUs

This file records the lab series of
[#3055](https://github.com/thc1006/dra-voip/issues/3055): whether a CPU request of 1
protects a relay's media from a CPU-bound neighbour that has a CPU request of its own, and
whether one exclusive CPU with one RTPengine poller thread does better. It follows the
series in [g4-cpu.md](g4-cpu.md), whose neighbour was BestEffort.

The series ran on 2026-12-27 on worker-a of the G0b lab, a VM with 4 vCPUs and one NUMA
node: Debian 13 with kernel 6.12.118, Kubernetes v1.38.0 and containerd 2.3.9. The lab was
reverted to its base snapshot before the series and after it.

## How the runs were made

The load, the relay Pod and the measure are those of [g4-cpu.md](g4-cpu.md): 52 calls set
up over NG, 312,000 packets through relay-1 in 60 s, and per run the 99.9th percentile of
relay-1's delay per packet on worker-a's tap. RTPengine was mr26.0.1.33 from this
project's image. dra-driver-cpu v0.3.1 ran in all arms, with the settings and the image
digest given there.

In every arm relay-1 had a CPU request and limit of 1:

| Arm | Neighbour | relay-1 besides its request and limit |
|---|---|---|
| quiet | no | nothing |
| neighbour | yes | nothing |
| exclusive | yes | a claim of 1 `dra.cpu/cpu` from the class `dra.cpu`, and `--num-threads=1` |
| threads | yes | `--num-threads=1` |

The neighbour was a Pod with a CPU request of 2.8 and no limit, with four busy loops.
relay-1 was created 5 to 6 s after the neighbour was ready.

The 40 runs ran in one fixed random order, drawn with seed 61710569317511. One pilot run
of 20 s of each arm came before them and is not counted.

## Difference from the plan in #3055

The plan gives the neighbour a CPU request of 3. It had 2.8, the most that fits on
worker-a: of its 4 CPUs, relay-1 requests 1, and the Pods of flannel and dra-driver-cpu
0.1 each.

## Results

Every run carried all 312,000 packets through relay-1, none was lost on any leg, and
tcpdump dropped none.

| Arm | Runs | p99.9, median | p99.9, lowest to highest | Packets held over 20 ms | over 60 ms |
|---|---|---|---|---|---|
| quiet | 10 | 2.39 ms | 1.47 to 3.25 ms | 3 | 0 |
| neighbour | 10 | 4.41 ms | 3.68 to 5.83 ms | 75 | 0 |
| exclusive | 10 | 5.20 ms | 3.77 to 9.73 ms | 43 | 0 |
| threads | 10 | 6.96 ms | 6.04 to 10.55 ms | 27 | 0 |

Per run, in run order (run number and p99.9 in ms):

* quiet: 03 1.47, 04 1.54, 08 3.11, 11 2.24, 18 2.33, 29 2.79, 32 3.25, 37 2.45, 39 1.71, 40 2.48
* neighbour: 02 5.83, 09 4.90, 10 4.15, 13 5.03, 17 3.68, 26 4.39, 28 4.42, 30 3.87, 33 4.98, 36 3.82
* exclusive: 01 9.73, 06 5.23, 07 3.77, 12 5.51, 14 7.25, 15 4.21, 16 5.16, 21 5.37, 22 5.16, 34 4.50
* threads: 05 6.75, 19 6.08, 20 10.55, 23 8.70, 24 7.27, 25 7.17, 27 6.04, 31 6.64, 35 7.95, 38 6.46

Three records of each run, taken before, during and after its media, show the same
placement in all runs of an arm:

* In the arm exclusive, relay-1 ran on CPU 0 alone and the neighbour on CPUs 1 to 3. In
  the other arms relay-1 could use all 4 CPUs, and so could the neighbour where there was
  one.
* RTPengine had 4 poller threads in the arms quiet and neighbour, and 1 in the arms
  exclusive and threads. All its threads ran under SCHED_OTHER, and its CPU limit never
  throttled it.
* The media NIC's receive interrupt went to CPU 1 and its transmit interrupt to CPU 2.
* The cgroup CPU weight was 100 for relay-1 and 227 for the neighbour.

Over each run, worker-a's CPUs were 13 to 18 % busy in the arm quiet, 100 % in the arms
neighbour and threads, and 83 to 84 % in the arm exclusive. Steal time stayed below 0.2 %.

## Verdicts

The comparisons are one-sided exact Mann-Whitney tests on the runs' p99.9, 10 runs against
10, with Holm's correction over the three. The differences are those of the arms' medians.

* A CPU request of 1 is not enough by the rule. The neighbour raised the median p99.9 by
  2.015 ms, and the rule asks for 2 ms or more (U = 100, p < 0.0001 after Holm).
* One exclusive CPU with one poller thread does not help by the rule, which asks for a
  median p99.9 lower by 2 ms and by half. The arm exclusive had one 0.79 ms higher than
  the arm neighbour (U = 24, p = 0.98, after Holm 1).
* One poller thread without an exclusive CPU does not help either. The arm threads had a
  median p99.9 2.55 ms higher than the arm neighbour (U = 0, p = 1).

The first verdict is a narrow one. The difference is 0.015 ms above the rule's 2 ms. The
test shows that the delay was higher with the neighbour. It does not show that the true
difference is 2 ms or more: every run of the arm neighbour was slower than every run of
the arm quiet, but with 2 ms taken off each of them the same test gives p = 0.37. That
last test is not one of the rules.

So the rules of #3055 give no reason to add a profile with exclusive CPUs. None of the
settings tried here kept the delay down beside such a neighbour.

## Compared with the series of #2634

The delays of the two series cannot be set side by side. With no neighbour the median
p99.9 was 0.78 ms there and is 2.39 ms here. relay-1 had no CPU request in that arm there,
and RTPengine, Kubernetes and containerd were older. The cause of the difference was not
examined. Each verdict above compares arms of this series only.

## Evidence

The maintainer keeps the scripts, the records of each run and the tap captures of the 40
runs and the 4 pilot runs. The SHA-256 of the archive with the records, which lists the
hashes of the scripts and of the captures, is
`e790aeb50a4b22969b5b529e1d35a27b20625b27f0e0ec7019aae5fd117fa848`.
