# Architecture

Last reviewed on 2026-12-14 against `main` at `679dad873`, with part of
G2 merged.

DRA VoIP gives each RTPengine relay a fixed endpoint block: an address on one
node, a UDP media range, a gate port that receives Kamailio's commands, and a
backend port between the gate and RTPengine. A relay writes the block's
advertised address and media ports into the SDP of its calls, and Kamailio's
rtpengine module sends each call's later commands to the relay that took it. A
block must therefore stay the same while a call uses it, and must not go to a
second relay while the first may still send or receive media.

Kubernetes Dynamic Resource Allocation (DRA) decides which block each relay's
ResourceClaim is allocated. Whether the claim may use it is decided by
`dra-voip-node`, the node driver, from its local state: the state of every block
it publishes, kept on its disk. Three custom resources connect that local state
to the cluster:

- `EndpointOwnership` names the machine that may publish the blocks of one
  address. Without it, a second machine joined under the same node name could
  publish the same address and ports as free.
- `RelayEpoch` names one start of one relay on one block. A block keeps its gate
  port from one relay to the next, and from G2 the epoch lets the gate refuse a
  command meant for another start.
- `BlockQuarantine` reports each time a node took a block out of service because
  it could no longer trust who used the block or that no old call still sends to
  it. The node's local state records the quarantine first, and the node then
  creates the object. In v1 such a block is only retired, so its ports never go
  to a new call.

Stages: G0 is a media baseline without DRA, G1 the DRA core without media, G2
adds calls through Kamailio and the gate, G3 faults, G4 other profiles; v1 is
all five ([acceptance table](docs/acceptance.md)).

## What Kubernetes leaves to the driver

On a normal Pod deletion the kubelet stops every container before it unprepares
the claim (`SyncTerminatingPod` in
[`kubelet.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/kubelet/kubelet.go)).
Otherwise:

- The kubelet may call Prepare more than once for a claim. The plugin library
  calls the driver "the last line of defense" against two workloads using one
  device (`DRAPlugin` in
  [`draplugin.go`](https://github.com/kubernetes/dynamic-resource-allocation/blob/v0.38.0/kubeletplugin/draplugin.go)).
- The library reads the claim from the API before it takes its lock, and
  Unprepare takes the lock without reading (`NodePrepareResources`,
  `NodeUnprepareResources`). If the kubelet gives up on a Prepare after its
  default 45-second call timeout
  ([`dra_plugin.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/kubelet/cm/dra/plugin/dra_plugin.go))
  and sends Unprepare, the Prepare can reach the driver after the Unprepare.
- The kubelet unprepares the claims of a Pod it no longer counts as active
  without waiting for its containers, so after a forced deletion Unprepare can
  arrive while the relay still runs (`reconcileLoop` in
  [`manager.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/kubelet/cm/dra/manager.go)).
  After an unexpected node shutdown, drivers "should not expect
  `UnprepareNodeResources` to be always called"
  ([KEP-4381](https://github.com/kubernetes/enhancements/blob/880183cf97e9b175f6c22e454085a88c54959165/keps/sig-node/4381-dra-structured-parameters/README.md#handling-non-graceful-node-shutdowns)).
- A `NoSchedule` device taint lets Pods that bypass the scheduler start
  (`DeviceTaintEffectNoSchedule` in
  [`types.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/api/resource/v1/types.go)).
  Taints also vanish with their ResourceSlices, which the kubelet deletes when
  it starts
  ([`dra_plugin_manager.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/kubelet/cm/dra/plugin/dra_plugin_manager.go))
  and from 30 seconds after no instance of their driver is connected any more
  (`defaultWipingDelay` in
  [`manager.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/kubelet/cm/dra/manager.go)).
- A ResourceSlice for one node's devices names that node by `nodeName`; the DRA
  API has no field for the machine behind a node name.

So Prepare checks the block's state itself, Unprepare leaves an entry that
refuses a late Prepare, and `EndpointOwnership` names the machine.

## Components and who writes what

| Component | Runs as | Writes |
|---|---|---|
| `dra-voip-node` | DaemonSet with host network and host PID | its local state and its node's ResourceSlices; the status of `EndpointOwnership` while it is the owner; `RelayEpoch`; `BlockQuarantine`; the status of each `HolderRelease` for its node; a conflict on an `EndpointOwnership` that names another machine |
| `voip-controller` | Deployment, one replica, `Recreate` strategy | relay Pods, the claim template of each managed namespace, the ledger and the status of each `Relay`; with the witness source `none`, the witness in `EndpointOwnership`; with `kamailio`, its leader's Lease, the term in `ControlTerm`, the registration, the drain mark and the request to end calls in each relay's `SetAuthority`, drain requests in `RelayEpoch` and the status of `RelayDrain` |
| Kamailio executor ([`internal/executor`](internal/executor)) | a container of the Kamailio Pod, which the chart installs with the witness source `kamailio` | the witness in `EndpointOwnership` and the status of `ControlTerm` and `SetAuthority`, and Kamailio's status in `RelayEpoch` |
| `voip-relay` | PID 1 of each relay container | nothing in the API; it asks `dra-voip-node` to authorize its start, and runs RTPengine and the gate with `--demo-media`, or under protocol 2 once `ConfirmStart` is answered |
| administrator | the `dra-voip-plan` tool, and `kubectl` for `Relay`, `ControlTerm`, repairs of a `SetAuthority`, and deletes | the spec of `EndpointOwnership`, `AddressPartition`, `RelayDrain` and `HolderRelease`; `Relay` objects; with the witness source `kamailio`, `setID`, `member`, `disabled` and `revision` in each `SetAuthority` and `spec.recovery` in `ControlTerm` |

An administrator asks for a relay with a `Relay` object in a managed
namespace, one per relay, with the name of the relay's first Pod
([`relays.yaml`](deployments/helm/dra-voip/crds/relays.yaml)). Its spec lists
the names of the Nodes the relay may run on, or none for any Node, and never
changes. Only the controller writes its status: the current Pod's UID and
claim, the UIDs of the Pods it aborted (`abortedPodUIDs`), and a condition
`Stopped` whose reason says why the relay ended (`PodFailed`, `PodSucceeded`,
`PodGone`, or `NotCreated` for a name admitted whose Pod is never created).
With `--relay-start-deadline` set, the controller aborts a Pod that stays
bound to a node but not prepared that long: it deletes the Pod, unless the Pod
changed since the controller read it, appends the Pod's UID to
`abortedPodUIDs`, and creates the next one as `<name>.<n>` after n-1 aborts,
with a new claim. The chart sets the deadline from
`relay.startDeadlineSeconds`, 120 s by default, and 0 turns the abort off.
After `--relay-max-starts` Pods (`relay.maxStarts`, 3 by default), the last
abort also sets `Stopped` with reason `StartAborted`, and no next Pod is
created.
A controller that ends between the delete and a status write that succeeds, or
gets no reply to a delete that was done, records no abort: the relay gets no
next Pod, and is stopped once its Pod is gone.
A `Relay`'s name has no dot, so no `Relay` takes such a name. Deleting a
`Relay` leaves its Pod. A `Relay` has no replica count and no port range.

The abort was chosen over the device binding conditions of the DRA API
(`bindingConditions` and `bindingFailureConditions` in a ResourceSlice). Those
hold the bind until each condition is True in the claim's `status.devices`, so
they act only before the bind, and Prepare can still refuse a block after it:
acceptance case [D12](docs/cases/g3.md#d12) revokes the claim between the bind
and its first Prepare. They would also need a component that writes
`status.devices`, with the permission on `resourceclaims/status` and on the
synthetic subresource `resourceclaims/driver` that the API server checks for
it; none of ours has either. The abort needs no new permission: the Pod delete
and the `Relay` status update it makes are already granted to `voip-controller`
in each managed namespace (`voip-controller-relays` in
[`rbac.yaml`](deployments/helm/dra-voip/templates/rbac.yaml)).

The ledger is an empty ConfigMap `voip-relays-ledger` that the chart creates in
each managed namespace and keeps on uninstall
([`ledgers.yaml`](deployments/helm/dra-voip/templates/ledgers.yaml)). The
controller records each relay's name there before it creates the Pod, so that a
deleted relay is not created again, even when its `Relay` is deleted and
created again. It sends a Pod's create request again only after the API server
refused it, so a lost reply does not make a second Pod under the same name.
A controller that stops while a Pod's create is still refused, as after an
upgrade whose relay rules refuse it, writes `create-refused` for the name; the
next controller sets it back to empty and creates the Pod.
Releases before the `Relay` read the relays from a ConfigMap `voip-relays`.
The controller reads it only to record a Warning Event `VoipRelaysIgnored`
for names there that the ledger lacks, and nothing removes it, so a rollback
finds it and the ledger as it left them; a relay asked for with a `Relay` is then
kept like a name left out of `voip-relays`. After an upgrade, a relay that
`voip-relays` asked for keeps its Pod without a `Relay`; a `Relay` of the
same name then shows its status and creates no second Pod
([Upgrading from voip-relays](docs/operations.md#upgrading-from-voip-relays)).

`dra-voip-node` keeps its local state in `/var/lib/dra-voip/state.db`, a bbolt
database. Two locks, both built, keep a second `dra-voip-node` on the machine
from running: an abstract unix socket `@dra-voip-node` in the host network namespace
and a flock on `/var/lib/dra-voip/lock` ([`internal/state`](internal/state)).
With the chart's `node.handover`, off by default, and
`node.updateStrategy.maxSurge` above 0, an upgrade starts the new Pod beside the
old one, which releases both locks for it
([Upgrading and rolling back the chart](docs/operations.md#upgrading-and-rolling-back-the-chart)).

Every value in `state.db` is stored with a crc32c over its bucket path, its key
and its bytes, and `meta/schema` numbers the layout, now 3. A start verifies the
file read-only in a child process and then brings an older schema to the current
one in a single transaction ([`schema.go`](internal/state/schema.go)). A
`dra-voip-node` that does not read the stored schema, as after a rollback past
the release that introduced it, refuses to start and writes nothing: it does not
take the newer layout for corruption, which would archive the file and
quarantine every block. Schema 3 gave each record the bucket `claimepochs`,
keyed by a claim's UID and an epoch's ID, so the node finds the epochs it
authorized for a claim without reading the record's whole history. All of this
is built.

## A block's states

The local state gives each block a state and a holder, the claim UID that
Prepare granted it to. Every state except Available carries a `NoSchedule`
device taint with the key `dra.voip/state`, and so does an Available block while
the node driver has stopped making the blocks of its address more available; a
Retired block is not published. The node driver publishes the states in its
periodic rounds, so a ResourceSlice can lag behind the local state. Prepare
checks the local state either way. All of this is built; a Quarantined block
that is marked retired becomes Retired once its relay has ended.

<img src="docs/diagrams/block-states.svg" width="480" alt="A block goes from Available through Prepared, Starting, Serving, Draining, Cleaning and Cooling, and back to Available; Unprepare takes Prepared to Cleaning, a relay that ends takes Starting there, and a relay that ends after ReportDrainComplete takes Draining there.">

The cycle. Prepare moves a block from Available to Prepared, and the relay's
AuthorizeStart moves it to Starting. A protocol 2 relay then sends ConfirmStart,
which makes the block Serving, and ReportDraining when it drains, which makes it
Draining; if ReportDraining was lost, ReportDrainComplete does the same. The
block goes to Cleaning when Unprepare comes before any start, when the relay of
a Starting block ends in the same boot, or when the relay of a Draining block
ends after ReportDrainComplete and its journal agrees with the report. Once no
socket is left on its ports it goes to Cooling; for a confirmed start its media
counter must also stay still for 10 seconds first. After 30 seconds without
inbound packets and with no holder it is Available again; if its relay was ready
to register but was not registered, only once its RelayEpoch says that the relay
ended. A block starts as Available when the node first stores it.

[Mermaid source](docs/diagrams/block-states.mmd)

<img src="docs/diagrams/block-states-quarantine-held.svg" width="690" alt="A reboot during the start quarantines a Prepared block, and a relay of an earlier boot that ended quarantines a Starting one; a Serving or Draining block is quarantined when its relay ends before ReportDrainComplete or the drain is forced, and a Draining one also when ReportDrainComplete is contradicted. The caption lists the causes that hold in each of these states.">

Quarantine while a relay holds the block. A reboot during the start quarantines
a Prepared block, and a Starting block is quarantined when the relay of an
earlier boot has ended. A Serving or Draining block is quarantined when its
relay ends before ReportDrainComplete or a forced drain stops it. A Draining
block is also quarantined when a second, different ReportDrainComplete arrives
or the relay's journal contradicts the first. Each of these four states is also
quarantined when the record names another machine (row 3 of the reconcile
table), when the local state cannot be trusted (rows 9, 10 and 13), when a
witness shows a Kamailio dialog that the state does not expect, when a foreign
socket holds a port of the block, and when one claim is used by two Pods.

[Mermaid source](docs/diagrams/block-states-quarantine-held.mmd)

<img src="docs/diagrams/block-states-quarantine-unheld.svg" width="480" alt="A transfer or lost local state starts a block Quarantined; a Cleaning block is quarantined after 120 s, when a socket appears or its counter moves, or when Kamailio's evidence is distrusted, and a Cooling block when packets arrive, its counter resets, a socket appears or Kamailio is distrusted. The caption lists the causes that hold in Available too.">

Quarantine when no relay holds the block. A block starts as Quarantined after a
transfer to this machine, or when the local state lost its record. A Cleaning
block is quarantined after 120 seconds, when a socket is found on its ports (a
block never authorized may still have one on its gate port), when its media
counter moves in the quiet window, or when Kamailio's cleaning evidence cannot
be trusted. A Cooling block is quarantined when packets arrive, its counter
resets, a socket is found on its ports, or its relay was ready to register and
has `status.kamailio.candidate` in its RelayEpoch. An Available block is
quarantined when the record names another machine (row 3 of the reconcile
table), when the local state cannot be trusted (rows 9, 10 and 13) or when a
witness shows a Kamailio dialog that the state does not expect. So are
Cleaning and Cooling blocks, which are also quarantined when one claim is used
by two Pods.

[Mermaid source](docs/diagrams/block-states-quarantine-unheld.mmd)

<img src="docs/diagrams/block-states-retirement.svg" width="674" alt="The spec retires a block from Available, from Cooling once it has cooled for 30 s, and from Quarantined once no relay runs for it; a block whose add finished after the spec retired it starts Retired.">

Retirement. A block the spec marks retired goes to Retired from Available, from
Cooling after it has cooled for 30 seconds, and from Quarantined once no relay
runs for it. A block is stored as Retired from the start in one rare case: the
record took its add but the node missed the reply, and the spec had retired the
block by the time the node completed the add.

[Mermaid source](docs/diagrams/block-states-retirement.mmd)

Each block moves on its own, and dra-voip-node takes every arrow. Each figure
shows the causes that belong to its states, and the captions name the ones that
hold in several. A block reaches Serving and
Draining through `ConfirmStart`, `ReportDraining` and `ReportDrainComplete`,
which only a relay on protocol 2 sends (`voip-relay run --protocol=2`).
voip-controller creates its relay Pods on protocol 1 unless it runs with
`--relay-protocol=2`. With `--demo-media`, as in `make demo-handover`, RTPengine
starts without `ConfirmStart`, so the block stays Starting for the whole call.
Retired is the only end state.

Before Cooling, G1 needs evidence that the relay process authorized for the
epoch has ended and that a complete socket scan finds no socket on the block's
ports; a block never authorized needs only the scan. The authorized process is
PID 1 of the relay container's PID namespace (`CheckCaller`), and when it ends
the kernel kills every other process in that namespace
(`zap_pid_ns_processes` in
[`pid_namespace.c`](https://github.com/torvalds/linux/blob/v6.12/kernel/pid_namespace.c)).
G2 adds evidence from the gate, the relay's journal and Kamailio. Cooling counts
inbound packets on the media range with an nftables counter for at least 30
seconds in one boot, and starts again after a reboot. A cooled block returns to
Available only once Unprepare has also cleared its holder. Only a block retired
from Available or at the end of Cooling frees its media and backend ports, and a
gate port is never given to another block, even after its own block retires
([`collision.go`](pkg/endpoint/collision.go)).

dra-voip-node runs a round of its checks every 5 seconds, and one more when the
quiet window or Cooling of a block ends, at least a second after the last. Until
the quiet window starts, a block in Cleaning gets a round each second, for 120
seconds at most, to read the answer of Kamailio's executor. Each of these makes
the same checks as any other: a timer only says when to look, and both waits
are measured again, on `CLOCK_BOOTTIME`, before the block moves on.
What Kamailio still asks the node to wait counts on `CLOCK_MONOTONIC`, which
stands still while the machine is suspended
([`periodic.go`](internal/reconcile/periodic.go)).

## EndpointOwnership

Built: the CRD and its rules, `Evaluate`, the conditional writes, what rows 3,
6, 7, 8, 9, 10, 12, 13 and 14 of the table do and part of rows 1, 2, 4, 5 and
11, the retirement of a block, and the `dra-voip-plan` commands `enroll`,
`reenroll`, `add-block`, `retire`, `ack-conflicts` and `transfer`. Rows 1, 2, 4,
8 and 14 freeze the record: its Available blocks are published with the taint
`Frozen`. On rows 8 and 14 that lasts until the node has written its own
generation back.

### A second machine under the same node name

Machine A owns `192.0.2.10` and runs relays with calls. A loses contact with the
control plane, and an operator joins machine B under A's node name with the same
address. Without `EndpointOwnership`, B's driver starts with an empty local
state, finds no socket on the ports and publishes every block as free, and two
machines offer the same address and ports. With it, B finds that the owner's
machine UUID is not its own, so `Evaluate` returns row 3 and B's `dra-voip-node`
appends a `ForeignMachine` conflict and stops with an error before it registers
or publishes anything. This needs B to report a machine UUID other than A's. A,
when it next reads `EndpointOwnership`, sees the unacknowledged conflict and
stops making blocks more available while its relays keep running. To check:
`Evaluate` returns row 3 for a foreign owner and row 4 for an unacknowledged
conflict (`TestRows1To4` in [`internal/reconcile`](internal/reconcile)), and row
3 appends one conflict (`TestReconcileStartRefusesOtherMachine` in
[`internal/node`](internal/node)). D13 runs this on the lab
([case](docs/cases/g3.md#d13)).

### How it works

There is one cluster-scoped `EndpointOwnership` for each `realm` (a scope in
which addresses must not collide) and `localIP` (the address RTPengine binds
to), named `<realm>.<localIP>`
([CRD](deployments/helm/dra-voip/crds/endpointownerships.yaml)). The
administrator writes the blocks and a list of owners; the last owner is current.
Each owner names a machine UUID, a node name and an incarnation that each
transfer raises by one. The machine UUID is taken from outside the machine, for
example from the hypervisor. The owner's `dra-voip-node` writes the status: a
generation of its local state, a random `bootNonce` per boot and a new `writeID`
per write.

A change that makes a block more available, such as a grant, is first written to
`EndpointOwnership` on the resourceVersion the node driver read, and only if the
object still shows this machine as owner, this boot's `bootNonce`, a `writeID`
this machine wrote and no unacknowledged conflict. It also needs a fresh
witness: a count of the Kamailio dialogs on this address, with none
on the block and none outside the blocks the node holds. A count read from
Kamailio is exact only for a set the read closed, so the change also waits
until the read closes the Kamailio set of each block it makes more available
and reports no counter fault. Other changes reach `EndpointOwnership` later.

The node driver compares its local state with `EndpointOwnership`, and the
first matching row of a table decides
([`Evaluate`](internal/reconcile/table.go)). The design runs this at start,
after a write with an unknown outcome, and periodically. In the design, if
`EndpointOwnership` looks older, for example after an etcd restore, the node
driver stops making blocks more available, keeps its relays running and writes
its values back, or waits for the administrator to enroll the address again
when the object is gone or older than the last transfer. If the local state
looks older or foreign, it quarantines every block of the address and stops its
relays. The way out is a `transfer` to a new incarnation after the
administrator has fenced every other copy of the machine; the new owner starts
with every block Quarantined.
[docs/operations.md](docs/operations.md#transferring-an-address-to-a-new-machine)
gives the steps.

On `main`, `dra-voip-node` serves one record, the `EndpointOwnership` whose
current owner names its node; if its first look finds more than one, it stops
with an error. Until there is one, it registers with no blocks and looks again
in each round, and its start goes on once the record appears. The table runs at
start and in each periodic round. The quarantine for a local state that looks
older or foreign (rows 3, 9, 10 and 13) is built, and so is the start of a new
owner after a transfer (row 7). At start, rows 1, 2 and 3, and a few cases of
rows 4 and 5, stop `dra-voip-node` with an error before it publishes a
block; row 4 with no other row under it leaves the record frozen. A periodic
round acts only on rows 3, 5 (an open initialization), 7, 9, 10 and 13, and on
these, as a start does:

- row 2: it adds an `OlderOwner` conflict to the record;
- rows 8 and 14: it writes the node's generation, incarnation and `bootNonce`
  to the record;
- row 12: it writes this boot's `bootNonce` back.

On rows 8, 12 and 14 it also adds the Retired blocks that `status.retiredBlocks`
lacks and the record retires.

On every update, the CRD keeps `realm` and `localIP` fixed, lets blocks and
owners only be appended, and lets the generation go down only when the writer's
incarnation goes up. Kubernetes does not apply these rules to a create, so a
re-created object or a restored etcd starts from whatever the new object holds;
the table handles that case.

`dra-voip-plan` ([`internal/plan`](internal/plan)) has rules of its own:

- `enroll`, `reenroll` and `transfer` add no owner while a `ReenrollNeeded`
  Event names the record at a later incarnation, or at the same one for another
  machine. `enroll` and `reenroll` compare the Event with the incarnation they
  are given, and `transfer` with the last owner. An `enroll` without an
  incarnation refuses on any such Event of the record.
- `reenroll` writes the owner and `conflictAck` in one update. A run that finds
  its owner in the record writes nothing, and fails on such an Event or on a
  conflict that is not acknowledged.
- `reenroll` acknowledges the `OlderOwner` conflicts of the machine it is given,
  and writes nothing while another machine has an open one; `transfer` writes
  nothing while any machine has one.
- `add-block` adds none of the record's missing blocks while one of them has a
  relay on another node than the owner's, of an earlier machine under the
  owner's node name, or of a later incarnation than the owner's. The incarnation
  in the `RelayEpoch` tells which machine started the relay.

### What it does not do

A copy of the machine that cannot reach the API and was never fenced is not
detected, so no machine may be copied or restored before it is fenced. If etcd
and the local state both go back, only the witness can tell, and only while
Kamailio still has a call on the address. With the chart's default witness
source, `kamailio`, the chart installs Kamailio and its executor, and the
executor answers witness requests from a read of Kamailio. With `none`, as in
`make demo-handover`, the controller answers every request with an empty witness
marked `source: none`, so an install with `none` does not detect this case.

## RelayEpoch

Built: the CRD and its rules, `CheckCaller`, start authorization, the objects,
epoch retirement, the gate's check under protocol 2, and the node driver's
answers to `ConfirmStart`, which only `voip-relay run --protocol=2` sends, and
`RetireEpoch`, which no relay sends yet.

### A second relay on the same block

A relay Pod is force-deleted during calls while its RTPengine still runs, and
Unprepare can come at once. A naive driver frees the block for a second relay,
and binding the media ports would not stop the second RTPengine: RTPengine sets
`SO_REUSEADDR` on the sockets it binds through `open_socket` in
[`lib/socket.c`](https://github.com/sipwise/rtpengine/blob/mr26.0.1.33/lib/socket.c),
its media ports among them, and Linux lets two UDP sockets in one network
namespace that both set it bind the same address and port (`udp_lib_lport_inuse`
in [`udp.c`](https://github.com/torvalds/linux/blob/v6.12/net/ipv4/udp.c)).

In this design the block returns to Available only once the first relay's PID 1
has ended and no socket holds its ports, so Prepare refuses a new claim on it.
Once a claim is authorized, another process of it that passes the caller check
gets `AlreadyAuthorized`, and the gate port, bound without `SO_REUSEADDR`,
cannot be bound twice in the host network namespace. From G2 Kamailio sends the
claim UID and epoch with every command of a call. Under protocol 2 the gate
refuses a pair that is not its own, so a command for one start cannot act on a
later start on the same gate port; with `--demo-media` the gate, under protocol
1, forwards each command unchanged. To check: start authorization is tested by
`TestAuthorizeRefusals` in [`internal/node`](internal/node), its caller check by
`TestCheckCallerRejects` in [`internal/proc`](internal/proc), and the gate's
refusal by `TestEpochGate` in [`internal/relay`](internal/relay).

### How it works

A `RelayEpoch` is one start of one relay on one block
([CRD](deployments/helm/dra-voip/crds/relayepochs.yaml)). Its epoch is a 128-bit
random value: it identifies a start but does not order two starts, and the local
state says which one is current. The CRD lets its phase only move forward.

1. The relay binds its gate port, then asks `dra-voip-node` for `AuthorizeStart`
   over a unix socket.
2. The node driver checks through the caller's pidfd that it is PID 1 of a
   container in the claim's Pod (`CheckCaller`).
3. It authorizes each claim once, and the same process asking again gets the
   same epoch. Another process gets `AlreadyAuthorized`, a claim revoked first
   gets `Revoked`, and a claim that does not hold a Prepared block gets
   `NotPrepared`. The relay retries only `Unavailable` and a failed connection,
   for up to 120 seconds in all.
4. After the local commit it creates the `RelayEpoch` and returns the epoch. For
   a claim that does not hold the block, it creates none and answers `Revoked`.
5. When the relay's PID 1 exits, the node driver retires the epoch itself.

The object carries the epoch out of the node. The controller reads it to
register the relay in Kamailio (G2), and a transfer reads it to list the old
incarnation's claims. An object naming an epoch the local state lacks shows that
the local state went back. While its claim holds the block, the node driver
creates the object again if it goes away. The object is not kept for good: once
the block is granted again, the node driver deletes the objects of its earlier
claims. The local state keeps every claim UID it granted or revoked permanently,
so Prepare refuses a claim it granted before and no longer holds, or revoked,
such as one that an etcd restore brings back.

### What it does not do

Epochs, nonces and write IDs assume that random numbers do not repeat. On a VM
restored from a memory snapshot, the kernel reseeds when the hypervisor
notifies the guest's vmgenid driver, so numbers drawn after that differ from the
original VM's (`vmgenid_notify` in
[`vmgenid.c`](https://github.com/torvalds/linux/blob/v6.12/drivers/virt/vmgenid.c)).
Numbers drawn before the restore come back with the snapshot. `Recreate` waits
for the old controller Pod only during a rollout, so a controller that was
paused while its replacement took over could still send a late change to
Kamailio. The Kamailio executor refuses a change to a set whose term is not that
of the current `ControlTerm`
([#1364](https://github.com/thc1006/dra-voip/issues/1364)).

## BlockQuarantine

Built: the CRD and its rules, and the objects. A block quarantined across a
reboot gets one too, and a create request that failed is tried again.

### Old RTP after a killed relay

From G2, a relay in Serving is killed during calls, and one call's BYE never
reaches the far end, which keeps sending RTP to the block's media ports. Without
quarantine the block is free once the Pod is gone, and a new relay on it sooner
or later hands that port to a new call and receives the old far end's RTP there.
With quarantine, the relay did not end with a planned drain, so the block goes
to Quarantined and a `BlockQuarantine` records why. With `--demo-media` the block
stays Starting, so a relay killed during a call takes the block through
Cleaning to Cooling, where packets that arrive while it cools move it to
Quarantined; a far end that stays silent until Cooling ends and then sends again
is not seen. To check: a block retired unclean keeps its ports in
`TestPublicTupleApproved` and `TestRetiredWithoutStatus`
([`pkg/endpoint`](pkg/endpoint)).

### How it works

A `BlockQuarantine` holds the block, the reason, the epochs involved, the call
IDs still open and the block's state, and no one may change it
([CRD](deployments/helm/dra-voip/crds/blockquarantines.yaml)). Each time a
block enters Quarantined, `dra-voip-node` records the quarantine in its local
state, kills the block's relay if one runs and then creates one; an object for
a new reason found while the block is already Quarantined is planned. Only an
administrator may delete it, with a role that grants the delete, such as
cluster-admin (the chart's `dra-voip-admin` does not), and the node driver
creates it again while the block stays Quarantined. The local state stays the
authority; `BlockQuarantine` explains it to the people who decide on retirement.

### What it does not do

Cooling detects late packets but does not prove that a sender has stopped. It
keeps the packet count of the counter with the handles of the counter and its
table, so a counter or table made again during Cooling quarantines the block as
a reset counter does (`TestCoolingNotOffered` in
[`internal/node`](internal/node)).

The quiet window of 10 seconds before Cooling only detects a sender that is
still live; each dialog's evidence that it ended is what keeps one from the
next holder. The window must be longer than the longest gap between the
packets of a live call, and is twice the longest gap measured below. On the G0a
containers (pjsua 2.18, RTPengine mr26.0.1.30), three
calls of 120 seconds with both UAs on VAD, two seconds of tone and then
silence, gave a longest gap of 4.1 to 5.0 seconds between the packets one UA
sent to the relay's media ports: RTP came every 5.0 seconds and RTCP every 4.5
to 5.5 seconds. With `--no-vad`, as in the lab's other calls with pjsua, the
longest gap was 29 to 40 ms. `g0run vad` runs such a call and `g0run send-gaps`
measures it. In three such calls with VAD
[on the lab](docs/baselines/g3.md#q03), where dra-voip-node holds the blocks,
the longest gap was 2.8 to 5.0 seconds. In three more [lab runs](docs/baselines/g3.md#q02)
one UA got no BYE and went on sending, and the bridge dropped its media. The block
ended Quarantined in each.

A counter can also be reset in place, as `nft reset counters` does, which keeps
its handle. `dra-voip-node` quarantines the block when it reads a count other
than the window's base, as it did in three
[lab runs](docs/baselines/g3.md#q01) that reset the counters during a window. A
reset that reads 0 at both ends of a window looks like silence. Linux has audit
events for these resets, but v1 does not read them, and audit is off on the
lab's workers, where `resetprobe` got none.

With `WITH_PORT_LATCHING`, which the chart defines by default, g2.cfg sets
`port-latching` in every rtpengine_offer and rtpengine_answer, with which
RTPengine keeps a side's relay ports even if its SDP names another address or
port. Kamailio takes no re-INVITE, and no 2xx to one, that moves the media.

v1 does not fully isolate media between calls that one relay serves within one
epoch. RTPengine gives a deleted call's ports to a later call, and a sender of
the earlier call that never got its BYE then sends into the later one. With
`WITH_STRICT_SOURCE`, which the chart defines by default, g2.cfg sets
`strict-source` in every rtpengine_offer and rtpengine_answer, so the relay
drops a packet whose source is neither the endpoint it learned nor the one the
SDP names. RTPengine mr26.0.1.33 applies the flag only to the side whose SDP the
message carries, hence both. Two windows stay open: before the answer RTPengine
checks no source (`daemon/media_socket.c` L3189), and under its default
learning it forwards packets from another source until the first packet from
the signalled endpoint (L3327 to L3335).

`g0run reuse` measures this on the G0a containers (RTPengine mr26.0.1.30): ua-a calls ua-b through
relay-1 for 10 seconds with every BYE to ua-b dropped, so that ua-b keeps
sending, and ua-c then calls ua-d through relay-1 until a later call gets
ua-b's relay port, the 64th with the relay's 256 media ports. Without the flag,
or with it in the offer only, the relay sent all of ua-b's 250 packets of that
call on to ua-c in each of six runs, and ua-c's recording held ua-b's tone.
With the flag in the offer and the answer it sent 2 in each of three runs, in
the about 40 ms between the answer and ua-d's first packet, and none after it. When ua-d rang for 3 seconds
before it answered, it sent 159, 160 and 162, all but one or two before the
answer, in three runs. `endpoint-learning-off` beside `strict-source` closes the second window
(0 packets in three runs) but not the first (157 or 158 in three runs while ua-d
rang), and it drops all media of a UA behind a NAT whose SDP gives its private
address: in three such calls neither side heard the other, while with
`strict-source` alone both did throughout. v1 does not set it.

In the lab, [Q04](docs/baselines/g3.md#q04) ran a call on a reused port three times with
`strict-source` in the offer and the answer and three times without it, on RTPengine
mr26.0.1.33. With it, the relay sent 2 or 3 of ua-b's packets on to ua-c, and none of
them had come after ua-d's first packet. Without it, the relay sent on all 251, and
ua-c's recording of that call was silent.

v1 also gives RTPengine no `--endpoint-learning`, so mr26.0.1.33 learns with its
default, `heuristic`, which prefers the source that the SDP names. `delayed` has
no such preference: it keeps the source of the first packet that comes 3 seconds
after the last signalling. In [F04](docs/cases/g3.md#f04)'s lab runs of `delayed`
without `strict-source` that was a late sender, and ua-d got 12 to 60 of the 506
packets sent to it. `delayed` with `strict-source` was not run. By the code, the
relay would then drop the packets of the real user agent. No learning mode
closes the window before the answer.

## Prepare and Unprepare

Both are built. Prepare first stores its intent, with the bytes of both files,
in `state.db`. Then it makes the conditional write to `EndpointOwnership`, and
only after that write takes effect does it write the files; it commits once they
read back. So a later start, Prepare or Unprepare finishes or abandons a
Prepare that a crash cut at any step. The tests' crash points are named after
these steps ([`points.go`](internal/fault/points.go)).

```mermaid
sequenceDiagram
    participant L as plugin library
    participant N as dra-voip-node
    participant DB as state.db
    participant API as API server
    L->>API: GET ResourceClaim, before the library lock
    L->>N: PrepareResourceClaims, under the lock
    N->>DB: does this claim already hold the block?
    Note over N,DB: if so, not revoked and Prepared, Starting, Serving or Draining, rewrite missing files and return the same CDI ID
    N->>N: check the claim, revocations, holder, state and sockets
    N->>DB: write the intent with the bytes of endpoint.json and the CDI spec
    N->>API: witness request, read EndpointOwnership, update its status
    N->>N: write the CDI spec and the configuration, read them back
    N->>DB: commit Prepared
    N-->>L: CDI device ID
```

Prepare refuses a claim UID this machine granted before and no longer holds, and
any revoked one; an incomplete socket scan counts as unknown. After a crash, a
later Prepare finishes an update that took effect from the stored bytes, unless
Unprepare came first. Every rebuild uses the same bytes, so a rebuilt file
matches the one a running relay has. An intent is abandoned if it is from before a
reboot, if its conditional write was never sent, or if the record no longer shows
that write.

Unprepare writes a revocation entry, deletes the CDI spec and then the
configuration directory, and clears the holder last, without an API call: on a
normal termination the kubelet waits for it before it reports the Pod
terminated. When an authorized relay still runs, as after a forced deletion,
Unprepare keeps the configuration directory and its socket until the relay ends.
A failed step keeps the holder, so other claims are refused until the kubelet
retries. A never-seen claim UID still gets a revocation entry, which stops the
late Prepare. The block's state follows the relay, except that a block Prepared
and never authorized moves to Cleaning.

After a restart of `dra-voip-node` in the same boot, it watches each running
relay again, checks the sockets on the relay's block and serves the socket of
each claim that is not revoked and still holds a Prepared, Starting, Serving or
Draining block. It also serves the socket of a revoked claim whose relay still
runs, so that the relay can still report its drain.

## Tests

Unit tests check the CRD rules in
[`pkg/apis/dravoip/v1alpha1`](pkg/apis/dravoip/v1alpha1) and the reconcile table
in [`internal/reconcile`](internal/reconcile) (`TestRowsByOwnership` and the
`TestRows` tests). The end-to-end tests of the G1 cases are in
[`test/e2e/g1`](test/e2e/g1): K01 to K04, D01, D02, D04 to D07, D09-MVP and D10
run on kind, and D11-G1 in the lab. They need the `e2e` build tag; `make test`
sets it but skips them. The commands of their formal runs are in
[`docs/baselines/g1.md`](docs/baselines/g1.md). The cases in
[`docs/acceptance.md`](docs/acceptance.md) decide when a stage is complete.

## Not in this design

- Returning a Quarantined block to service.
- Keeping a call alive when its relay Pod is killed.
- Tenants who act in bad faith, and root processes on the node.
- Fencing at a shared public address (G4).
