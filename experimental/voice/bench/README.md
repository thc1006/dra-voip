# Time of a voice-worker probe

A probe is `voice-worker -probe`, which codes 16,000 samples to and from G.711
and prints a checksum. `bench` runs probes one after another and times them in
one of two ways:

| `-mode` | `ElapsedNS` runs from, to |
|---|---|
| local | start of the process, its exit |
| cluster | request to create the Pod, its log received |

The two measure different things, so do not compare them with each other, nor
with the rows of [actor-lab](../substrate/README.md).

## Local

```sh
mkdir -p _output/bin runs
CGO_ENABLED=0 go build -o _output/bin/voice-worker ./experimental/voice/cmd/voice-worker
go build -o _output/bin/voice-bench ./experimental/voice/bench
_output/bin/voice-bench -worker _output/bin/voice-worker -warmup 10 -rounds 1000 -out runs/local
```

The worker gets `GOMAXPROCS=1` and no other variable. `bench` compares the
SHA-256 of the binary before and after the run.

## Cluster

This compares three arms on one node: the default runtime,
[gVisor](https://gvisor.dev/docs/user_guide/quick_start/kubernetes/) and
[Kata](https://github.com/kata-containers/kata-containers/blob/main/docs/kata-deploy-runtimeclasses.md).
The Kata class `kata-fc` is Firecracker and needs the devmapper snapshotter.

Before the run:

* Have a namespace for this only. `bench` refuses `default` and `kube-*`.
* Put the image on the node for each snapshotter in use, as the Pods never pull
  it. Set `IMAGE` to its name with the digest of its manifest.

  ```sh
  podman build -f experimental/voice/Containerfile -t localhost/voice-worker:lab _output/bin
  ```

* The user of the context needs `get` on the node and the two RuntimeClasses,
  `create`, `get`, `watch` and `delete` on Pods, and `get` on `pods/log`.
* Look up the names and handlers of the classes, which needs `list` on
  RuntimeClasses:

  ```sh
  kubectl --context voice-lab get runtimeclass -o custom-columns=NAME:.metadata.name,HANDLER:.handler
  ```

```sh
_output/bin/voice-bench -mode cluster -allow-pods -context voice-lab \
  -namespace voice-experiment -node worker-a -image "$IMAGE" \
  -gvisor gvisor=runsc -vm kata-fc=kata-fc -out runs/cluster
```

With the default of one warm-up round and 30 measured ones, this creates and
deletes 93 Pods, one at a time. They request 250 millicores and 64 MiB, run
without root and have no service account token.

`bench` checks the node, its boot ID and the RuntimeClasses before and after the
run, and each Pod for its node, runtime class, container and image ID. It
cannot check which binary or VMM a handler stands for, so record the
configuration of the container runtime too. The time includes the scheduler,
the kubelet and the API server, so it is not the boot time of a sandbox.

If `bench` is killed, or cannot delete a Pod, look for Pods with the label
`app.kubernetes.io/name=voice-bench`.

## Results

* `plan.json`: the settings and the order of the probes. Each six rounds have
  the three arms in all six orders. Rounds below 1 are warm-up.
* `samples.jsonl`: every probe, also the failed ones. `TerminalNS` is when the
  end of the Pod was seen, before its log was read.
* `summary.json`: nearest-rank p50 and p95 of the measured rounds, and of the
  difference to the default runtime in the same round. Failed probes are
  counted and have no time. With `N` 0 the other numbers mean nothing. Without
  this file the run was not complete.

## Traces of actor-lab

```sh
python3 -B experimental/voice/bench/actor_traces.py runs/trial-01.jsonl runs/trial-02.jsonl
```

This prints the p50 and p95 of each step over several `normal` runs of one
runtime, fidelity, template and pool. Pass the files of failed runs too: the
script names every file it left out, with the reason, and then exits with 1.
`post_resume_turn_minus_first_turn` is the first turn after the resume less the
first turn of the same Actor.

## Cost of idle workers

```sh
python3 -B experimental/voice/bench/idle.py gaps.csv --standby 0 --threshold-ms 0 500 5000
```

For gaps between requests that you measured, this computes what it would have
saved to suspend the worker after each idle time. It is arithmetic on your
numbers and no measurement. The columns of the file are
`gap_id,gap_ms,suspend_ms,resume_ms,budget_ms,warm_rate,asleep_rate,snapshot_fee,restore_fee`,
all but the first whole numbers. Times are in milliseconds, rates in
nanocurrency per second, and fees and `--standby` in nanocurrency.

* `asleep_rate` includes the storage, and the fees include the work of the
  suspension and the resume.
* A request during a suspension waits for its end. A delay of `budget_ms` or
  more counts as a miss.
* `net_saved_milli_nano` is in thousandths of nanocurrency, and is negative if
  suspending costs more.

The Python tests are not part of CI:

```sh
(cd experimental/voice/bench && python3 -B test_actor_traces.py && python3 -B test_idle.py)
```
