# Voice worker on Agent Substrate

`actor-lab` takes two Actors that run `voice-worker` through one lifecycle and
prints the time of each step as JSON Lines. It touches no SIP proxy, media
relay or DRA claim.

The client runs the installed `kubectl-ate` in its current context. It was
written against Agent Substrate at commit
[e25999d9](https://github.com/agent-substrate/substrate/tree/e25999d9378a3ea22b66ef61b6bc9bb90c92c818):
its [commands](https://github.com/agent-substrate/substrate/blob/e25999d9378a3ea22b66ef61b6bc9bb90c92c818/docs/reference/kubectl-ate.md),
its [API](https://github.com/agent-substrate/substrate/blob/e25999d9378a3ea22b66ef61b6bc9bb90c92c818/api/ateapi/v1/ateapi.proto)
and its [snapshot and eviction rules](https://github.com/agent-substrate/substrate/blob/e25999d9378a3ea22b66ef61b6bc9bb90c92c818/docs/reference/api-guide.md).
It has not run against a cluster yet. A running Actor without an activation UID
or a sandbox runtime, which the API leaves optional, is refused.

## Limits

* `kubectl-ate` names an Actor only by its name. The client reads the Actor
  before and after each command and compares UID, version, activation, worker,
  pool and runtime, but a change between a read and a command can go unnoticed.
  So give a run its own atespace, with no other controller and no automatic
  suspension. The gRPC API has preconditions for this, which the command does
  not pass on.
* After an error the Actor may have changed all the same. Read it again, and
  use a new prefix for the next run.
* `kubectl-ate proxy` resumes an Actor that is suspended.

## Before a run

* A WorkerPool per runtime, in this example in the namespace `voice-workers`,
  each with a label of its own and one sandbox class. The microVM pool needs
  nodes that can run it and a microVM SandboxConfig.

  | Pool | Label | `spec.sandboxClasses[0].name` |
  |---|---|---|
  | voice-gvisor | workload=voice-gvisor | gvisor |
  | voice-microvm | workload=voice-microvm | microvm |

* An image of `experimental/voice/Containerfile`, by digest.
* For `kubectl-ate proxy`, the right to create, get and delete
  PodCertificateRequests in the namespace of Agent Substrate, and
  `spiffe://cluster.local/ns/ate-system/sa/atenet-client` in its
  `--ingress-allowed-spiffe-ids`.

## Run

These commands create objects in the current context. Use a new `SPACE` and
`RUN` each time.

```sh
kubectl config current-context
mkdir -p _output runs
go build -o _output/actor-lab ./experimental/voice/substrate/cmd/actor-lab
export SPACE=voice-test-01 RUNTIME=gvisor RUN=trial-01
export POOL="voice-$RUNTIME"
: "${IMAGE:?set it to the voice-worker image by digest}"
kubectl-ate create atespace "$SPACE"
kubectl-ate create actor-template -f - <<YAML
metadata:
  atespace: $SPACE
  name: $POOL
workerSelector:
  matchLabels:
    workload: $POOL
containers:
- name: voice-worker
  image: "$IMAGE"
  command: ["/voice-worker", "-http=:8080", "-eviction"]
  wakeupProbe:
    httpGet:
      path: /readyz
      port: 8080
resources:
  limits:
    cpuMillicores: 1000
    memoryBytes: 536870912
snapshotConfig:
  preferredFidelity: SNAPSHOT_FIDELITY_MEMORY
YAML
kubectl-ate get actor-template "$POOL" -a "$SPACE" -o yaml
```

Once the golden snapshot of the template is ready:

```sh
_output/actor-lab -atespace "$SPACE" -namespace voice-workers -pool "$POOL" \
  -runtime "$RUNTIME" -template "$POOL" -prefix "$RUN" -mode normal \
  -timeout 10m -execute >"runs/$RUN.jsonl"
```

| `-mode` | What happens |
|---|---|
| normal | A answers a turn, is suspended and resumed, answers another and is suspended. Then a new Actor B answers one. |
| eviction | The same, but the lab waits for the SIGTERM of A's worker before it suspends A, and A must come back on another worker. |
| crash | The lab waits until A has crashed, and then starts B. |

The lab does not cause the eviction or the crash. Cause it yourself once the
`turn` row (eviction) or the `proxy` row (crash) is there. An eviction needs a
second worker in the pool. Agent Substrate kills an Actor that is not suspended
30 minutes after the SIGTERM of its worker Pod, and the node may end the Pod
sooner.

A and B stay after the run, and after an error either may still run. Delete
them, the template and the atespace yourself.

## Reading the rows

* The run is good if the command exits with 0. Its last row is then `finish`.
* For a lifecycle step, `duration_ns` holds the runs of `kubectl-ate` and the
  reads around them. `proxy` also holds the rows that ran inside it, so do not
  add them up.
* `sigterm` and `observe-crash` hold the wait until you cause the event, with a
  look once a second. They do not time the event itself.
* A `turn` is an HTTP request through a proxy that is up already. It says
  nothing of the delay in a call.
* With `-fidelity memory` the worker must be the same process after the
  resume. With `rootfs` or `volumes`, and a template that prefers
  `SNAPSHOT_FIDELITY_ROOTFS` or `SNAPSHOT_FIDELITY_VOLUMES`, it must be a new
  one. What is in the volumes is not checked.
