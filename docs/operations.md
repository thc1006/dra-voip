# Maintenance, retirement and transfer

This guide is for the administrator of a cluster that runs DRA VoIP. Its procedures are:
retiring a block, moving media ports of a shared public address, declaring a SIP proxy,
clearing a claim that kubelet never unprepares, transferring an address to a new machine,
maintenance of a node with relays, stopping dra-voip-node on a node, reopening Kamailio
after its executor closed it, bringing back the sets and records after a restore of the
API server's data, replacing blocks after a restart of Kamailio, an upgrade or a rollback
of the chart, the upgrade from a release that reads `voip-relays`, and confirming a
replaced relay ledger. Most steps say what to check after them and how to go on when they
fail, also when the API server goes away halfway.
[ARCHITECTURE.md](../ARCHITECTURE.md) explains the records and the states of a block that
the steps change. The cluster should run the Kubernetes, containerd and runc versions that
[README.md](../README.md#scope-and-assumptions) names.

The steps use `kubectl`, `jq`, [dra-voip-plan](../cmd/dra-voip-plan) and
[nftrules](../hack/kind/nftrules), built with
`go build -o _output/bin/ ./cmd/dra-voip-plan ./hack/kind/nftrules`.
dra-voip-plan reaches the cluster with
`-kubeconfig FILE`, or else `$KUBECONFIG` or `~/.kube/config`, and its writes need an
identity in the chart's `adminGroup`. `transfer` also lists Pods and ResourceClaims in
every namespace, and RelayEpochs, which `enroll` and `add-block` list too. `enroll`,
`reenroll` and `transfer` list the nodes' Events in namespace `default`. An `adminGroup`
that is not cluster-admin gets these, and what the `dra.voip` steps of this guide need,
from the chart's ClusterRole `dra-voip-admin` and, for the Events, its Role
`dra-voip-admin` in `default`. The chart binds neither: bind the ClusterRole to
`adminGroup` with a ClusterRoleBinding, and the Role with a RoleBinding in `default`. The
ClusterRole grants no watch. It reads RelayEpochs, BlockQuarantines and Relays only as
lists, and HolderReleases only by name, and it does not delete a RelayEpoch, a
BlockQuarantine or a Relay. Earlier charts granted these; cluster-admin, or a role that
the cluster's owner adds, still does.
`<node>`, `<record>` and `<block>` stand for a node, an EndpointOwnership and a block's
device name; the chart's namespace is `dra-voip-system` here.

Some steps use Kubernetes objects outside DRA VoIP, which the chart's roles do not
grant. An administrator who is not cluster-admin needs these from the cluster's own
roles:

| Section | Needs |
|---|---|
| What to look at | list `resourceslices`; get `deployments`, `pods` and `pods/log` in `dra-voip-system`; only to read `auth_ready`, get `deployments` and create `pods/exec` in Kamailio's namespace; for the `Opened` Event, list `events` there |
| Prepare retries with a stale witness | list `events` in every namespace; get `deployments`, `pods` and `pods/log` in `dra-voip-system` and in Kamailio's namespace |
| Warning Events of the Kamailio executor | list `events` in Kamailio's namespace |
| Retiring a block | delete `pods` in the relays' namespaces |
| Clearing a claim | delete `pods` and `resourceclaims` in the relays' namespaces |
| Transferring an address | delete `pods` in the relays' namespaces and in `dra-voip-system` |
| Maintenance of a node | patch `nodes`; delete `pods`; for the drain, get `pods` and `daemonsets` and create `pods/eviction` |
| Stopping dra-voip-node | patch `nodes` and delete `pods`, as for maintenance; get `nodes/proxy`; what Helm needs |
| Reopening Kamailio | delete `pods` in `dra-voip-system` |
| Replacing blocks after a restart of Kamailio | patch `nodes` and delete `pods`, as for maintenance |
| Confirming a replaced relay ledger | list `events` in `dra-voip-system`; get and patch `configmaps` and delete `relays` in the relays' namespaces; to make a missing ledger, what Upgrades needs |
| Upgrades | cluster-admin for `make apply-crds` and Helm; get `configmaps` in the managed namespaces for `voip-relays`; get and patch `namespaces`, in the `adminGroup`, to change a Pod Security label; get, list and watch `daemonsets` in `dra-voip-system` |

The guide follows the code on main at
`a60691dfc9d1a417505850ea5c8c82559665a34fc5c26fb2b70efe108b1b521b`. The dra-voip-plan
usage checks and the `jq` filters were run there, the filters on objects saved from a lab
cluster. The filters that read RelayDrains, RelayEpochs or Relays, or write
`spec.recovery`, were run on hand-written objects of the API types at
`401e11c031d427083d373b32a4bdc368ee7e178eb10250471e1704760b52596f`, but the RelayEpoch
filter of [Clearing a claim](#clearing-a-claim-that-kubelet-never-unprepares) on objects
saved from a kind cluster, and its ResourceClaim and Pod filters on hand-written objects.
The filter for `spec.available` was run on hand-written SetAuthorities.
Each step marked
*Not yet run from this guide* changes a cluster and has not been followed from this text.
A step marked *Followed on kind* was followed as written on the demo's kind cluster, with
`witness.source` none, at
`fa69ebf54fe14f726bd02b348e08e8a832831089d53d88aa75c9242328175b30`, but
[Moving media ports](#moving-media-ports-of-a-shared-public-address), step 3 of
[Stopping dra-voip-node](#stopping-dra-voip-node-on-a-node),
[Upgrading from voip-relays](#upgrading-from-voip-relays),
[Confirming a replaced relay ledger](#confirming-a-replaced-relay-ledger) and the steps of
[Upgrading and rolling back the chart](#upgrading-and-rolling-back-the-chart) marked
*at the later commit* at
`ad222229ea3a0bc2ff4e3a2dc47e870657ed77196fbd887085e5d21fd949b384`, or, where it says
`kamailio`, on the kind cluster of the path case, with that source, at
`ad222229ea3a0bc2ff4e3a2dc47e870657ed77196fbd887085e5d21fd949b384` for
[Reopening Kamailio](#reopening-kamailio-after-its-executor-closed-it),
[the access rules](#the-access-rules-of-the-relays), the RelayDrain requests, the
unregistered relay and the steps for Kamailio's Pod of
[Maintenance](#maintenance-of-a-node-with-relays),
[Replacing blocks](#replacing-blocks-after-a-restart-of-kamailio),
[After a restore](#after-a-restore-of-the-api-servers-data), step 3 of
[Retiring a block](#retiring-a-block), steps 6 and 7 of
[Transferring an address](#transferring-an-address-to-a-new-machine) and
[Upgrading and rolling back the chart](#upgrading-and-rolling-back-the-chart), but at
`40c02eefa74690a68ac78fb9c5f71e9c1d56462fbec0fbe11c9ca695bbba8795` for its steps on taking a
namespace out of `managedNamespaces` and on waiting for the DaemonSet's rollout, and at
`2c1546c47d7cd35328da66c749fcb1944235e09be6b60919dcf926a2b7617713` for
[Clearing a claim](#clearing-a-claim-that-kubelet-never-unprepares).
[Transferring an address](#transferring-an-address-to-a-new-machine)
was followed in the lab too, at
`4e183fbe9b90a5ddfc9c989a0db6cd9736e8dd1a330ea6814a95473186744e29`
([docs/baselines/g3.md](baselines/g3.md#the-transfer-as-the-guide-has-it)).
[Maintenance of a node with relays](#maintenance-of-a-node-with-relays), steps 1 to 6, and
[Retiring a block](#retiring-a-block), for a Quarantined block and for the block of a relay
that was not registered, were followed in the lab with `kamailio` at
`be99d6aaf3582b0ce33239d121f1168ae110d8f8a337512d0918c04172bab6fd`
([O01](baselines/g3.md#o01)).

## What to look at

A node's blocks and their states, from its ResourceSlices. dra-voip-node publishes each
block of its record as a device of the driver `dra.voip`, with a taint `dra.voip/state`
that names the state. An Available block has no taint, or `Frozen` while its record is
frozen, while its record does not list the block or retires it, while `state.db` marks the
block untrusted, while the node's port sysctls cannot be read or, after a start with
`node.addressPartitions=true`, until its AddressPartition is read. A Retired block is not
published. Nor is an Available one with a port in the node's `net.ipv4.ip_local_port_range`
or `net.ipv4.ip_local_reserved_ports`, or below its `net.ipv4.ip_unprivileged_port_start`,
where a relay may not be able to bind. A `BlockNotPublished` Event on the Node names the
block and the sysctl. dra-voip-node reads the sysctls in each round, so the block is
published once they leave its ports free. Do not reserve a block's ports in
`ip_local_reserved_ports`: that keeps the block out too.

```
kubectl get resourceslices --field-selector spec.nodeName=<node> -o json |
  jq -r '.items[] | select(.spec.driver == "dra.voip") | .spec.devices[]? |
    [.name, ([.taints[]? | select(.key == "dra.voip/state") | .value][0] // "Available")] | @tsv'
```

The node's record, named `<realm>.<localIP>`: its blocks, the current owner, the
conflicts and how many are acknowledged, and the blocks the node has retired, each with
`clean` true when its ports may be used again.

```
kubectl get endpointownerships -o json |
  jq '.items[] | select(.spec.owners[-1].nodeName == "<node>") |
    {name: .metadata.name, blocks: [.spec.blocks[] | {name, retired}], owner: .spec.owners[-1],
     conflicts: (.status.conflicts | length), conflictAck: (.spec.conflictAck // 0),
     retiredBlocks: .status.retiredBlocks}'
```

A `BlockNotInRecord` Event about a Node names a block that dra-voip-node has and its record
does not list. No new claim gets such a block until the record lists it. To see these Events:

```
kubectl get events -n default --field-selector reason=BlockNotInRecord
```

[After a restore of the API server's data](#after-a-restore-of-the-api-servers-data) says how
to list such a block again.

The quarantines on the node, one per block and reason, and the relay Pods on it:

```
kubectl get blockquarantines -o json |
  jq -r '.items[] | select(.spec.node == "<node>") | [.spec.block, .spec.reason, .spec.blockState, .spec.observedAt] | @tsv'
kubectl get pods -A --field-selector spec.nodeName=<node> -o json |
  jq -r '.items[] | select(any(.spec.resourceClaims[]?; .resourceClaimTemplateName == "relay-endpoint")) |
    "\(.metadata.namespace)/\(.metadata.name)"'
```

[Reasons of a quarantine](#reasons-of-a-quarantine) says what each reason means.
`.spec.openCallIDs` of a BlockQuarantine has the call-ids that the relay's journal left
open when the object was written, at most 256: RTPengine got an offer for them and
neither accepted their delete nor was found without them.
An empty list does not prove that no call was open. A relay of protocol 1 keeps no
journal, the journal of a relay from before this field was filled does not tell offers
from deletes, and dra-voip-node only logs a journal that it cannot read. A call-id of more
than 127 bytes is listed as `sha256:` and its hash.

Whether Kamailio admits new calls, from the executor's ControlTerm: `Open`, `Closed`,
`ClosedUnconfirmed` when the executor could not confirm that it closed Kamailio, or
`Unknown` when the last read of Kamailio's incarnation in a tick failed, three ticks in a
row or for 10 s, with the time of the first failed read and the error in the reason.
`Unknown` can stay after the reads succeed again, for example while the executor's
record of Kamailio is closed and `auth_ready` reads 1. To list each ControlTerm's
admission and reason:

```
kubectl get controlterms -o json |
  jq -r '.items[] | [.metadata.name, .status.admission, .status.admissionReason] | @tsv'
```

After a restart of Kamailio's container, its Pod can be Ready before the executor opens
Kamailio again, and new calls get 503 until then. The ControlTerm can meanwhile still say
`Open` from before the restart: Kamailio is open again once `Open` comes with a new
incarnation in the reason. Note the incarnation before a planned restart. After an
unplanned one, ask Kamailio itself: `auth_ready` is 0 from each start of Kamailio until
the executor opens it, and a `value` of 1 means that Kamailio admitted new calls at the
moment of the reading.

```
kubectl exec -n kamailio deploy/kamailio -c kamailio -- kamcmd pv.shvGet auth_ready
```

An error or no value tells neither, so run it again. If the value stays 0, read the
ControlTerm's reason and see
[Reopening Kamailio after its executor closed it](#reopening-kamailio-after-its-executor-closed-it).
Few should have the right to use `kubectl exec` in Kamailio's namespace
([known issues](known-issues.md#namespaces-exempt-from-pod-security)). Without it, go by
the ControlTerm and the Event below.

At each opening the executor also creates an Event with the reason `Opened` about the
Kamailio Pod, in the Pod's namespace, which names the incarnation. Only an Event later
than the start of Kamailio's container tells of the new incarnation. The executor does
not try a failed write of the Event again, so without the Event Kamailio can still be
open.

In six restarts on kind, the Pod was Ready 0.6 to 1.6 s before the admission was back at
`Open`. It can take longer.

With `relay.protocol` 2 a relay waits up to 30 seconds for its registration with Kamailio
before its Pod is Ready. A Ready relay is therefore not always registered. If it is,
`status.kamailio.registered` of its RelayEpoch is `true`.

`spec.available` of a SetAuthority says whether the set has a relay that Kamailio can reach.
It is true while the relay runs, also while it drains. It is false or missing before the
set's first relay, after the relay ended, and while the relay's Node is gone or has the
Ready condition `Unknown`. The executor then disables the set's member in Kamailio: a
re-INVITE of a call on that relay gets 500, and a BYE sends the relay nothing.
`spec.registered`, `claimUID` and `epoch` do not tell this: they stay as they are after the
relay ended, until the next relay of the set registers. To list each set with `available`,
`candidate` and `claimUID`:

```
kubectl get setauthorities -o json |
  jq -r '.items[].spec | [.setID, (.available // false), (.candidate // false), .claimUID] | @tsv'
```

dra-voip-node logs each change of a block's state as a line of JSON after
`dravoip-event `, with the block, the state it left and the state it entered:

```
kubectl logs -n dra-voip-system $(kubectl get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
  --field-selector spec.nodeName=<node> -o name) | grep '^dravoip-event ' | grep '"kind":"block-state"'
```

With `witness.source` kamailio, voip-controller does not become Ready until its ControlTerm
exists, and meanwhile logs once a minute that it waits for it:

```
kubectl logs -n dra-voip-system deploy/voip-controller | grep 'waiting for the ControlTerm'
```

Check first that the install has ended. The lines stay in the log after the wait. Then
list the ControlTerms with `kubectl get controlterms`. Look there for the name in the log
line, the chart's `kamailio.controlTerm`, `kamailio-0` by default. If it is missing, or the
server doesn't have that resource type, run step 1 of
[Upgrading and rolling back the chart](#upgrading-and-rolling-back-the-chart) with the
chart and the images of the installed release: it applies the CRDs, and Helm creates the
ControlTerm. *Not yet run from this guide.* If the upgrade fails at the end of its
`--wait`, the ControlTerm may be there all the same: check with
`kubectl get controlterms`. If Kamailio stays closed, see
[Reopening Kamailio after its executor closed it](#reopening-kamailio-after-its-executor-closed-it).
If the upgrade failed, run it again: at once when the ControlTerm is missing, otherwise once
Kamailio is open.

A RelayEpoch is valid only for a block that its node owns in the EndpointOwnership, at the
incarnation and with the Kamailio set of the record. After a transfer, the new owner must
have written the record too. No other RelayEpoch registers a set or makes it a candidate. If
the phase of such a RelayEpoch is `Registrable` or `Draining`, voip-controller logs the
reason and records a Warning Event `NotBlockOwner` about it, once while the reason stays the
same. After a transfer that is expected for a RelayEpoch of the old node. The Events are in
the namespace `default`:

```
kubectl get events -n default --field-selector reason=NotBlockOwner
```

## Prepare retries with a stale witness

dra-voip-node refuses a witness whose read time is too far from the `Date` of the API
server's answer to the read that follows it, and the kubelet retries Prepare. The read
time comes from the clock of the witness writer: voip-controller with `witness.source`
none, the Kamailio executor on Kamailio's node with kamailio. When that clock is ahead of
the API server's, even by part of a second, or more than about a second behind it,
witnesses that arrive in time can be refused, and the kubelet's Events name both times:

```
kubectl get events -A --field-selector reason=FailedPrepareDynamicResources -o json |
  jq -r '.items[] | select(.message | test("witness read at")) | .message'
```

A message that says the witness was read some time `after the base read` means the
writer's clock is ahead of the API server's.

The writer exports its clock's offset from the API server's, in whole seconds, as
`dra_voip_controller_clock_offset_seconds` or `dra_voip_executor_clock_offset_seconds`
([metrics.md](metrics.md); the chart values `controller.metricsPort` and
`kamailio.metricsPort` turn the listeners on, and `controller.metricsFrom` says who may
scrape voip-controller). A value of 1 already points at the clocks, as does -2 or less.
The writer's log then has a warning at most once a minute, also without a listener:

```
kubectl logs -n dra-voip-system deploy/voip-controller | grep 'differs from the API server'
kubectl logs -n kamailio deploy/kamailio -c executor | grep 'differs from the API server'
```

`kamailio` is the chart's default `kamailio.namespace`. Keep the writer's node
synchronized with the API server's node, from the same time source, and check that
node's time service.

## The access rules of the relays

With `witness.source` kamailio, rules in the nftables table `inet dravoip` of each node
with blocks say who may reach its relays' control ports:

- Only Kamailio's address may send to a block's `gateIngress` port, where the relay's gate
  takes requests. The counter `gate-<block>` counts the packets of others, which are
  dropped.
- Only the relays' user, 10001, may open a connection on the loopback to a block's
  `relayBackend` port, where RTPengine listens, or send TCP from that port. The counters
  `backend-syn` and `backend-listener` count what is dropped.
- A packet to `127.0.0.0/8` from another interface is dropped.

The chart does not load them. Load them on each node that has blocks, after the
[counters](../README.md#scope-and-assumptions) and before the first relay starts. Write the
batch with the address of `kamailio.listen`, without the port, and load it on the node with
`nft -f access.nft`. *Followed on kind with `kamailio`.*

```
kubectl get endpointownership <record> -o json |
  nftrules -node <node> -access <address> >access.nft
```

The batch puts the rules of all the node's blocks in place of those it loaded before, and
keeps the counters' values. It fails while the table is missing. Load the rules again after
a reboot of the node, after `add-block`, and when Kamailio's address changes.

dra-voip-node looks for the rules once a minute. While some are missing it sends an Event
about the Node that names their counters, when they change and then once an hour. It does
not see which address the rules admit: with a wrong one, Kamailio gets no reply from the
relays, and `gate-<block>` grows.

```
kubectl get events -n default --field-selector reason=AccessRulesMissing
```

The rules check an address and a user, no more. They guard against mistakes, not against a
hostile workload, which is [out of scope](../README.md#scope-and-assumptions). Filter forged
source addresses in the network.

## Warning Events of the Kamailio executor

voip-kamailio-executor creates its Events about the Kamailio Pod, in the Pod's namespace:

```
kubectl get events -n kamailio --field-selector type=Warning,involvedObject.kind=Pod
```

With `witness.source` kamailio, dra-voip-node starts no relay without a witness: while the
executor refuses to write one, new relays wait in Prepare. The calls of the relays that run
go on.

If the message of any of these Events says `auth_ready 0 is not confirmed`, Kamailio may
still admit new calls.

| Reason | When the executor creates it | What to do |
|---|---|---|
| `SetShared` | Two blocks have the same `kamailioSetID`, so it writes no witness. | Compare the blocks that the Event names with the plan. This cannot be undone: a record cannot be deleted, and its blocks keep their sets, also when retired. Write records only with `dra-voip-plan`, which gives each block a set of its own. |
| `SetMembers` | Kamailio has a set with more than one member, so it writes no witness. | The executor removes each member that the set's SetAuthority does not name. If relays still wait, look for `witness not written` in the executor's log: the Event is not repeated for a record while the cause stays. |
| `TooManyDialogs` | Kamailio has more than 12000 dialogs, or too many for one answer, so it writes no witness. After a restart of Kamailio the Event can also say that the executor has not read the relays of the calls that Kamailio restored. | Witnesses come again once enough calls have ended. Send fewer calls through this Kamailio. |
| `EvidenceCounters` | A counter with which Kamailio keeps the ends of calls cannot be right, so it writes no witness. | This is a bug. Report it with the Event's message and the logs of Kamailio and the executor. |
| `EvidenceBound` | More relays of a set, or more calls, still lack evidence of their end than there should be. Witnesses are still written. | Report it as for `EvidenceCounters`. |
| `EvidenceClock` | The executor read evidence for a block, and Kamailio had last written the time it is measured against more than 10 seconds before. Until Kamailio writes it again, a block whose calls ended shortly before that cannot leave Cleaning, and one that is there for more than 120 seconds is quarantined. Witnesses are still written. | Look for a stuck timer process or errors in Kamailio's log. |
| `MemberEnabled` | The member of a set that is not available was enabled in Kamailio. The executor disabled it again. Witnesses are still written. | Find what enabled it, for example a `kamcmd rtpengine.enable`. |
| `CallWithoutRelay` | Some live calls name no relay in their dialog variable `dra`. The executor looks after the loss of its local record, while the record cannot be read, and after a restart of Kamailio. | List the dialogs with `kamcmd dlg.list` in Kamailio's container to find them. |
| `UAListNotLoaded` | Kamailio refused its UA list, or the list could not be loaded for a minute; the message says which. Kamailio can still have the list from before, so an address removed since still counts. Witnesses are still written. | Correct a refused list before Kamailio starts again: it does not start with a list that it refuses. Otherwise repair what the message names. The executor tries again about every 5 seconds. |
| `CallsUnread` | After a restart of Kamailio the executor cannot read Kamailio's calls and evidence counters, so Kamailio stays closed to new calls and the executor writes no witness. | Repair what the Event's error names. The executor tries again every second. |
| `ClosedNotRecorded` | At its start the executor finds Kamailio closed to new calls, while its local record says that Kamailio is open. | If Kamailio stays closed, restart its container. See the same section as for `RecordLost`. |
| `RecordLost` | The executor's local record is missing or does not match Kamailio, so it closes Kamailio to new calls and writes no witness. | See [Reopening Kamailio after its executor closed it](#reopening-kamailio-after-its-executor-closed-it). |
| `RecordUnread` | The file of the local record cannot be read, so it closes Kamailio to new calls and writes no witness. | Repair what the Event's error names, and do not remove the file. The executor then opens Kamailio by itself; if not, see the same section. |
| `TermBehind` | The ControlTerm is behind the one that the executor committed to, so it closes Kamailio to new calls. Witnesses are still written. | As for `RecordLost`. |

## The disk of the relay journals

A relay's gate writes each request that can change RTPengine's state to its journal and
syncs it with `fdatasync` before it sends the request to RTPengine. The journals are in
`/var/lib/dra-voip/journal` on the relay's node. The gate must answer Kamailio within
500 ms of reading a request, and the sync counts toward that time. Past it, Kamailio gets
an error: it offers a new call to another relay set if one is left, and otherwise fails the
call or the re-INVITE. The gate still sends the request once the sync has ended. If the sync
fails, the relay ends. A rollback, which undoes a failed re-INVITE on RTPengine 26.3, gets no
error past the 500 ms, and the gate sends it to RTPengine even after that, unless the other
side has a re-INVITE that is not answered yet. If Kamailio has no result of it after 5 s, it
stops using the relay for 60 s.

Once RTPengine has replied, the gate writes the reply to the journal and then answers
Kamailio. That write does not count toward the 500 ms. While it lasts, the gate drops what
Kamailio sends again, and the reply answers that too if Kamailio still waits for it. If none
of Kamailio's five tries gets a reply, Kamailio answers a new call with 503 and stops using
the relay for 60 s.

That directory needs a disk whose `fdatasync` takes well under 500 ms, such as an SSD. A
tmpfs will not do: when a drained relay ends, also after a reboot, dra-voip-node reads its
journal, and without it the block goes to Quarantined.

dra-voip-node removes the journals of a block's earlier relays in a round after the block is
granted again, once their RelayEpochs are deleted, and tries again in the next round if that
fails. Copy a journal before then if you need it. If the block is quarantined before that
round, even if it is retired later, the journals stay until you delete them. So does a
journal whose claim is not in `state.db`, as after a new `state.db`. A journal whose removal
failed, or was cut short by a restart, also stays if the block is quarantined before the next
try. Its directory is then named `.removed-` and the claim's UID, and may not be complete.

On the disk of one lab host, a virtual machine, 500 small writes, each synced, took 80 ms
at the median and 1.6 s at the 99th percentile, and more than one in ten took over 500 ms.
Another 500 right after took 6 ms at the median and 134 ms at the 99th percentile: the same
disk can meet the deadline at one time and miss it at another.

The gate syncs one request at a time, and an answered call has three: its offer, answer and
delete. So a disk that takes 5 ms for a sync carries at most about 66 new calls a second on a
relay, and fewer with re-INVITEs. `BenchmarkEpochGate` measures the gate's replies on the disk
of `TMPDIR`, with an RTPengine that answers at once:

```
TMPDIR=<directory on the disk> go test ./internal/relay -run '^$' -bench EpochGate -benchtime 1000x
```

Two lab hosts ran it five times, with 1,000 calls at each rate, while other jobs used the
same disks. A request fails when the gate has no reply for it within 500 ms, or when 64
others wait before it. The table has the lowest and the highest value of the five runs.

| Disk | Calls a second | Mean time of a sync | 99th percentile of a reply | Failed requests in 1,000 calls |
|---|---|---|---|---|
| NVMe SSD | 10 | 4.4 to 8.0 ms | 16 to 153 ms | 0 |
| | 30 | 2.5 to 6.0 ms | 8 to 501 ms | 0 to 71 |
| | 100 | 2.4 to 5.8 ms | 8 to 501 ms | 0 to 854 |
| Virtual disk of a virtual machine | 10 | 11 to 36 ms | 501 ms | 54 to 327 |
| | 30 | 10 to 15 ms | 501 ms | 196 to 700 |
| | 100 | 5 to 30 ms | 501 to 502 ms | 619 to 1,870 |

On a tmpfs the 99th percentile was at most 2.5 ms and no request failed, so the time is the
disk's. Give the journals a disk that other work does not keep busy.

## The disk of Kamailio's database

With `witness.source` kamailio, Kamailio writes a new call to the PostgreSQL in its Pod
before it sends the callee's 200 to the caller, so a slow disk under PostgreSQL delays call
setup. The chart keeps that database in an `emptyDir`, on the disk with the kubelet's root
directory on the node that runs the Pod.

These writes come one after the other, and PostgreSQL syncs each to the disk, so the answer
waits for all of them. In a run on kind three writes of one call took 301, 302 and 1286 ms, and
the 200 reached the caller 1.95 s after the callee had sent it. A write that takes over 2 s can
fail the call. Before an install, measure that disk with the benchmark above: each write waits
for at least one sync. Give the database, too, a disk that other work does not keep busy.

On a running install, have PostgreSQL log how long each statement takes:

```
kubectl exec -n kamailio deploy/kamailio -c postgres -- psql -h /run/postgresql -U kamailio -d kamailio \
  -c 'ALTER SYSTEM SET log_duration = on' -c 'SELECT pg_reload_conf()'
```

After some calls, list the longest. The lines have the time and not the statement, which can hold
a call's SDP:

```
kubectl logs -n kamailio deploy/kamailio -c postgres | grep -o 'duration: .*' | sort -k2 -n | tail
```

Every statement adds a line, so turn it off again:

```
kubectl exec -n kamailio deploy/kamailio -c postgres -- psql -h /run/postgresql -U kamailio -d kamailio \
  -c 'ALTER SYSTEM RESET log_duration' -c 'SELECT pg_reload_conf()'
```

## Reasons of a quarantine

`.spec.reason` of a BlockQuarantine is one of the reasons below. The first five quarantine
every block of the record that is not Retired. Of these, `TransferInit` also gives a new
BlockQuarantine to a block that is Quarantined already, and so does `LocalStateUntrusted`
when `state.db` has no entry for the record. The other reasons quarantine one block. A
quarantined block does not come back: unless the table says otherwise, [retire
it](#retiring-a-block) and add a new one. The last column has what else to do.

| Reason | When dra-voip-node sets it | What to do |
|---|---|---|
| `ForeignMachine` | The node's `state.db` holds the record, and its current owner is another machine. | Retire nothing: the blocks belong to the other machine. Acknowledge the conflict as [Transferring an address to a new machine](#transferring-an-address-to-a-new-machine) says at its end. |
| `TransferInit` | A transfer made this machine the owner. | Go on with step 5 of [Transferring an address to a new machine](#transferring-an-address-to-a-new-machine): add no block before the two numbers there are the same. |
| `LocalStateUntrusted` | `state.db` has no entry for the record, or one from before its current owner, and neither a first start with free ports nor a transfer explains that. Also for one block whose address was retired while one of the first five reasons applied, and is not retired any more. | For one block, retire it. Otherwise, [transfer the record](#transferring-an-address-to-a-new-machine), to the same machine or another. |
| `DuplicateIdentity` | The record has a `bootNonce` or `writeID` that this node did not write. | If another copy of the machine exists, fence it. Then [transfer the record](#transferring-an-address-to-a-new-machine). |
| `LocalStateStale` | `state.db` is older than the record or than the node's last commit, or may have lost that commit. | [Transfer the record](#transferring-an-address-to-a-new-machine), to the same machine or another. |
| `StartingAcrossBoot` | The node rebooted while the block's relay was starting. A relay of protocol 1 counts as starting until it ends. | Before a reboot, drain the node as [Maintenance of a node with relays](#maintenance-of-a-node-with-relays) says. |
| `BootChange` | The node rebooted while a relay served or drained, before the relay reported that its drain was complete. | As for `StartingAcrossBoot`. |
| `UnplannedEnd` | A serving or draining relay ended, in the same boot, before it reported that its drain was complete. | Read the relay container's log, if its Pod is still there, for the cause. |
| `ForcedStop` | `dra-voip-plan force-stop` stopped the relay. | Read the relay's log, then delete its Pod. |
| `DrainReportConflict` | A draining relay sent a second, different report that its drain was complete, or its journal does not match the report. | Read the logs of the relay and dra-voip-node. |
| `SharedClaim` | The block's claim is reserved for more than one consumer. | Give each relay Pod a claim of its own. |
| `ForeignSocket` | A socket that is not the relay's holds a port of the block, in any state from Prepared to Draining, or in Cooling. | Find the process on the node, with `ss -uanp` or `ss -tanp`, and keep it off the ports of blocks. |
| `CleaningEvidenceConflict` | In Cleaning, a socket held a port of the block, or its media counter moved while it had to stay still, which is 10 seconds or more. | Look for the process as for `ForeignSocket`, or for the sender of the packets. |
| `CleaningDeadline` | The block was in Cleaning for more than 120 seconds. | See [Replacing blocks after a restart of Kamailio](#replacing-blocks-after-a-restart-of-kamailio) for the evidence that a registered relay's block waits for. |
| `CoolingInbound` | The media ports got packets while the block cooled. | Look for the sender, which may be a user agent that never got its BYE. |
| `CounterReset` | While the block cooled, its media counter went back, or the counter or its nftables table was made again. | Find what did it, such as `nft reset counters` or `nft flush ruleset`. |
| `WitnessDialog` | A read of Kamailio's dialogs showed one on the block that was about to be granted, started, added or put back in service. | List the dialogs with `kamcmd dlg.list` in Kamailio's container, and find the call. |
| `WitnessMismatch` | Such a read, for another block, showed a dialog on this one that is not a call of the relay that holds it. | As for `WitnessDialog`. |
| `KamailioDistrusted` | The relay ended, and Kamailio's evidence that its calls ended cannot be used. | See [Replacing blocks after a restart of Kamailio](#replacing-blocks-after-a-restart-of-kamailio). |
| `EpochRollback` | Never: the schema takes this reason, but no code sets it. | Nothing. |

## Retiring a block

Retirement is the only way out of Quarantined: DRA VoIP never puts a Quarantined block
back in service. It also takes an Available block out of service for good. A block the
record marks retired moves to Retired from Available, from Cooling once it has cooled,
and from Quarantined once its relay has ended. One that dra-voip-node has not added yet
moves there too, clean, once no socket holds its ports. If the witness shows a call on its
set, it is quarantined first and retires not clean. It also retires not clean if its address
is retired while dra-voip-node has a reason to quarantine every block of the record, such as
`DuplicateIdentity`. While it has the gate port or the set ID
of a block that is not retired, or its gate port is one of that block's ports, it stays as it
is, and `status.retiredBlocks` does not name it. So does a block that joins the record after a
transfer or a `reenroll`, and is retired before dra-voip-node adds it. One that was in the
record then is quarantined and retires not clean. A Retired block is never published again.
Its ports may go to a new block only when it was retired clean, from Available or
Cooling. A cooled block whose relay was ready to register, but was not registered, stays
Cooling while its RelayEpoch does not exist. Marked retired, it moves to Retired once the
kubelet has unprepared the ended relay's claim, and is then not retired clean.
dra-voip-node does not create that RelayEpoch again once the relay reported that its
drain is complete, or ended. A block still in Cleaning then goes to Quarantined with the
reason `CleaningDeadline`, unless dra-voip-node has read there since its start that the
relay ended with neither a registration nor a mark.

1. Mark the block retired in its record, with the chart's `witness.source`, `kamailio` or
   `none`, as `<source>`. *Followed on kind with `none`.*

   ```
   dra-voip-plan retire -record <record> -block <block> -witness-source <source>
   ```

   It prints `retired block <block> of <record>`, or
   `was retired already: block <block> of <record>`. Check with
   `kubectl get endpointownership <record> -o json | jq '.spec.blocks[] | select(.name == "<block>")'`
   that `retired` is true. `<record> has no block <block>` means a wrong name: the record's
   blocks are listed above.

2. Wait until the block leaves the node's ResourceSlice and `status.retiredBlocks` of the
   record names it. The record must have no unacknowledged conflict: with one, an
   Available block can wait, and no block is named. dra-voip-node retires an Available or
   Quarantined block in its next round, every 5 seconds. With `kamailio`, run `retire`
   again then: it disables the block's set once the node reports the block Retired, and
   until then the set stays enabled for the calls still on it. `add-block`, run again
   with a plan that marks the block retired and adds no block, disables it as well.
   *Followed on kind with `none`.*

   A Quarantined block whose relay still runs stays Quarantined: the relay Pods list
   above shows it, and deleting the Pod ends the relay. A block in another state goes on
   through its cycle and retires when its cooling ends. With `kamailio`,
   `relay.image` and `relay.protocol` 2 set, voip-controller drains the relay of such a
   block, without a [drain request](#maintenance-of-a-node-with-relays): it gets no new
   call, and its calls go on until they end. The relay then ends too, and voip-controller
   never creates its name again.

3. To give the node the capacity back, add a block on ports no block has used, or on
   another address. Write an inventory such as
   [internal/plan/testdata/base-lab.json](../internal/plan/testdata/base-lab.json) that has
   every block of the record, in the record's order, and the new blocks after them. Give
   each block its `retired` value, `false` where the record shows none. `retiredStatus`
   gets the name and the `clean` value of each block in the record's
   `status.retiredBlocks`. Leave out the `name` that a block has in the record: `plan`
   refuses it. Add to each block the `schemaVersion` of the file above, the record's
   `realm`, `localIP` and `ipFamily`, and the `nodeName` of the last of its `owners`.

   Under `nodes` the inventory needs that node, with the values its host has now. Read
   them on the host:

   ```
   ip -4 -o addr show
   cat /proc/sys/net/ipv4/ip_local_port_range
   cat /proc/sys/net/ipv4/ip_local_reserved_ports
   cat /proc/sys/net/ipv4/ip_unprivileged_port_start
   ```

   The first gives `addresses`: leave out the loopback and the prefix lengths. The second
   gives `ipLocalPortRange`, and the last `ipUnprivilegedPortStart`. The third gives
   `ipLocalReservedPorts`, a list that is `[]` when no port is reserved. Each range in it
   has a `first` and a `last`, which are the same for a single port.

   `metrics` lists dra-voip-node's listener if [`node.metricsPort`](metrics.md) is set and,
   on Kamailio's node, the executor's if `kamailio.metricsPort` is set. With neither, it is
   `[]`. `serviceNodePortRange` is the `--service-node-port-range` of the API server, 30000
   to 32767 by default.

   `dra-voip-plan plan` checks the inventory and writes a plan, and `add-block` appends the
   plan's new blocks:

   ```
   dra-voip-plan plan -inventory <inventory> -o <plan>
   dra-voip-plan add-block -plan <plan> -record <record> -witness-source <source>
   ```

   With the chart's `node.addressPartitions=true`, add `-address-partitions` to
   `add-block`. With witness source `kamailio`, repair or retire every relay that does not
   answer before `add-block`: with one, calls may wait several seconds for their media until
   `add-block` ends, about 10 seconds for each new block. `add-block` cannot finish until
   Kamailio's node has a route to the address of every relay and new block. Then load the
   counters of the new blocks on the node, as `add-block` says: write the batch, and load it
   there with `nft -f counters.nft`. A counter that is there keeps its value. With
   `witness.source` kamailio, load [the access rules](#the-access-rules-of-the-relays) again
   after them. *Followed on kind with `kamailio`.*

   ```
   kubectl get endpointownership <record> -o json | nftrules -node <node> >counters.nft
   ```

   Run one `add-block` at a time in a cluster, whatever record it is for, and start the next
   when it has ended. It looks for collisions with the blocks of every record before it
   writes and once more after. When it fails with
   `the check for collisions after the write failed: ...`, the new blocks are in the record.
   If the message names two blocks, retire one of them as in steps 1 and 2 before you go on.
   If it names none, run `add-block` again. Run again on a record that has every block of its
   plan, `add-block` fails if a block that is not retired collides, and names the collisions.
   At the same times it looks for relays on blocks that neither a record nor the plan has.
   When it fails with `the check for relays after the write failed: ...`, the new blocks are
   in the record too. If the message names a relay, do as step 4 of
   [After a restore of the API server's data](#after-a-restore-of-the-api-servers-data) says
   for it. If it names none, run `add-block` again.

   When `add-block` refuses after it created the new blocks' SetAuthorities, after its wait
   for them for example, those sets stay behind, with no block and no candidate. For
   now, do not use the set id of one for another member, not even after a delete. To delete
   one, disable the set first, and delete it once its status has the new revision and
   `Matched`. *Followed on kind with `kamailio`, for an `add-block` interrupted in its wait.*

   ```
   kubectl get setauthority set-<id> -o json |
     jq '.spec.disabled = true | .spec.revision += 1' | kubectl replace -f -
   kubectl get setauthority set-<id> -o json | jq -c '[.spec.revision, .status.revision, .status.readBack]'
   kubectl delete setauthority set-<id>
   ```

   Keep the SetAuthority of every other set, also once its block is retired: `retire` and
   `add-block` read it. The API server refuses to delete one once the set had a relay. To
   take a set out of use while it has one, find its block and its relay Pod:

   ```
   kubectl get relayepochs -o json |
     jq -r '.items[] | select(.spec.setID == <id>) | [.spec.node, .spec.block, .spec.podUID, .status.node.phase] | @tsv'
   kubectl get pods -A -o json |
     jq -r '.items[] | select(.metadata.uid == "<podUID>") | [.metadata.namespace, .metadata.name] | @tsv'
   ```

   The first command also lists relays that ended: the set's present one has the phase
   `Registrable` or `Draining`. Mark its block retired as in step 1, then delete its Pod. A
   relay of protocol 2 drains for up to 570 seconds by default, then ends the calls that
   are left. Once its phase is another, voip-controller clears both fields, and this prints
   `false` or `null` for each:

   ```
   kubectl get setauthority set-<id> -o json | jq '.spec | {available, candidate}'
   ```

   If a field stays `true`, check that voip-controller runs and read its log. Once both are
   `false` or `null`, and the node reports the block Retired, run `retire` again as in
   step 2. *Followed on kind with `kamailio`, for a relay without calls.*

If the API server goes away while `retire` runs, the command fails and the write may or
may not have taken effect. Run it again once the API server answers: it prints that the
block was retired already when the first write took effect. While the API server is away,
dra-voip-node cannot read the record, logs `periodic round failed` each round and changes
no block for the retirement; its relays keep running.

## Moving media ports of a shared public address

When an ingress forwards port ranges of one public address to relays on several nodes, an
AddressPartition named `<realm>.<public address>` says which record has which range. With
the chart's `node.addressPartitions=true`, dra-voip-node publishes an Available block only
while a range gives its media ports to the node's record. To turn it on, run
`make apply-crds` in the chart's source tree, as a Helm upgrade adds no CRD, and upgrade to
this chart with the value off. Then run `add-block` as below for every record with the plan
it has, which only writes its ranges, and upgrade again with the value on. If another record
has a block on some of its ports, `add-block` fails until that block is retired clean, and
then asks for `-revocation-ref`: do step 2 for those ports first. A block without a range
gets a `BlockNotPublished` Event, is not published and takes no claim; a relay that has one
keeps it. After a start of dra-voip-node, an Available block is tainted `Frozen`, and
`/readyz` answers 503, until the AddressPartition of its address is read. An
AddressPartition holds at most 256 ranges, and retired ones stay in it.

To move a range from record A to record B, in this order. *Followed on kind for a block
without a relay, with an nftables DNAT rule on another node as the ingress, but without
the 30 s wait in step 4.*

1. Retire A's block on the range, as in [Retiring a block](#retiring-a-block), and wait
   until `status.retiredBlocks` of A names it with `clean` true. Then release the range:

   ```
   dra-voip-plan release-range -record <A> -advertised-ip <public address> -first <first port>
   ```

   Go on only when it prints `released the range of <A> ...` or
   `was released already: the range of <A> ...`. When A has a range in effect on some of
   these ports, also one that it claimed again while the command ran, the command fails and
   names them: leave their forwarding as it is.

2. This step is for an ingress that only rewrites the destination address (DNAT). Make its
   rule of the range count and drop the packets, then delete the connections that still
   forward to A's local address, as a new rule does not reach a connection the kernel tracks
   already:

   ```
   for p in $(seq <first port> <last port>); do
     conntrack -D -p udp --orig-dst <public address> --reply-src <A's local address> --reply-port-src "$p"
   done
   ```

   Run it again with `-L` instead of `-D`: it must list no connection. Keep the output and
   the time.

3. Add the block to B, naming where you kept them. It fails while the range is not released:

   ```
   dra-voip-plan add-block -plan <plan> -record <B> -witness-source <source> -address-partitions -revocation-ref <reference>
   ```

   Then load the counters of the new block on B's node, as in step 3 of
   [Retiring a block](#retiring-a-block).

4. Wait until B's block is in its node's ResourceSlice and, if step 2 applied, the counter
   of its drop rule has not changed for 30 s. Then forward the range to B's local address.

## Changing the UA address list

A `helm upgrade` that changes only `kamailio.uaList` does not restart Kamailio. The kubelet
updates the file in the Pod, which can take more than a minute, and the executor then has
Kamailio load it. Calls that are up go on. The Event `UAListLoaded` has the SHA-256 of the
list that Kamailio loaded. Compare it with that of the ConfigMap:

```
kubectl get events -n kamailio --field-selector reason=UAListLoaded
kubectl get configmap -n kamailio kamailio-cfg -o jsonpath='{.data.ua\.list}' | sha256sum
```

Kamailio refuses a list with a line that has no address, or a mask above 32 after an IPv4
address. The chart refuses such lines, but it does not see an edit of the ConfigMap, nor a
mask above 128 after an IPv6 address. While Kamailio runs, it keeps the list it had, so an
address that you removed still counts. The executor creates the Warning Event
`UAListNotLoaded` and tries again about every 5 seconds. Correct the list before Kamailio
starts again: it does not start with a list that it refuses, and then no call can be set up.
The same Event comes once when the list could not be loaded for a minute for another reason,
which its message names.
A mistyped address may not be refused: Kamailio takes 192.0.2.256 for 192.0.2.0, and what is
not an IP address for a host name.

Kamailio keeps the first 512 networks of the list, both groups together; it skips the rest,
logs `subnet table is full` for each, and still takes the list.

Before you give a removed address to another device, wait for the Event and for the end of
the calls that the address has.

With `kamailio.intermediaries` on, the executor does not have a changed list loaded. Restart
Kamailio instead, as
[Replacing blocks after a restart of Kamailio](#replacing-blocks-after-a-restart-of-kamailio)
says.

## Declaring a SIP proxy in the UA list

By default every address in `kamailio.uaList` is taken for a user agent, and a call that
needs evidence from a side with a proxy in between leaves its block in Quarantined
([known issues](known-issues.md#a-sip-proxy-next-to-kamailio-gives-no-evidence)). With
`kamailio.intermediaries`, off by default, a line of the list may end in the tag `proxy`:

```
1 192.0.2.10 32 5060 proxy
```

The tag says that the address is a proxy as in RFC 3261, section 16, which

- adds itself to the Record-Route,
- serves user agents on its own side of Kamailio only,
- sends a call to one user agent only,
- never sends a BYE of its own, and never answers one before the user agent does.

All four points must hold for every other proxy on that side too. Kamailio cannot check
which user agents the proxy serves, nor who answered a BYE. It then counts a 2xx to a
BYE that comes through the proxy, and a BYE whose lowest Via is not the proxy's. It does
not count a 481 or a final failure of an INVITE, which a proxy may send by itself. So
when a callee behind a proxy refuses a call or does not answer, or the call is canceled,
the block still goes to Quarantined. In a call that `kamailio.fork` sends to two
callees, such a failure is enough if it comes before the other callee answers.

Every line then has the form `<group> <IPv4> [<mask> [<port>]] [<tag>]`, with group 1 or 2,
a mask from 1 to 32, the tag `ua` or `proxy`, and no leading zeros. A line without a mask has
mask 32. Port 0, or none, is every port. A line of group 2 for one port without the tag does
not count below: Kamailio does not use it.

Give the tag `proxy` to

- each line of the proxy's address for its port or for every port, also in group 2,
- each line of group 2 for every port inside a network that has the tag for one port in
  group 1,
- one more line, `<group> <address> 32 0 proxy`, in each group with a network line that has
  the address and not the tag.

The chart refuses a list without them and names the line. A user agent may have a line of
its own for another port of the address.

If proxies are listed as a network, no other network line may share an address with it without
the tag. A user agent inside it needs a line in the same group, with mask 32; Kamailio may
not reach any other.

Kamailio does not tell the ports of an address apart if a line of group 2 for every port has
it. The chart then refuses a user agent on another port of a proxy's address. On such an
address, a user agent's own line inside a group 1 network with the tag needs port 0, or the
network's port.

Restart Kamailio after each change of such a list.

## Clearing a claim that kubelet never unprepares

A claim holds its block until kubelet unprepares the claim. A kubelet that started
without its checkpoint file, `/var/lib/kubelet/dra_manager_state`, does not know the
claims it prepared before and does not unprepare them, so the block does not become
Available again. For a block in Prepared, Cleaning or Cooling, an administrator can ask
the node's dra-voip-node to clear the claim. This lists the relays that the block had, each
with the UIDs of its claim and its Pod:

```
kubectl get relayepochs -o json |
  jq -r '.items[] | select(.spec.block == "<block>") | [.metadata.name, .spec.claimUID, .spec.podUID, .status.node.phase] | @tsv'
```

A claim whose relay never started is not in this list. dra-voip-node logs a `pod-gone`
event with the block and the UIDs of the claim and its Pod two to three minutes after the
claim is gone or no longer names that Pod, if the block is still held. For this event it
looks for claims only in the managed namespaces. So after a `helm rollback` that takes a namespace out of
`managedNamespaces`, it also logs the event for a relay that still runs there: do not clear
that relay's claim.

A claim can also stop in the middle of its Prepare, before it holds the block, when the
API server did not answer the write that grants it. Until kubelet tries again, the node
prepares no other claim, and the Prepare of each fails with an error that names this block
and claim:

```
intent <ID> is open: Grant of block "<block>" for claim "<claim UID>"
```

The steps below clear that claim too. Its block was never held, so it is Available at once.

1. Check that the claim and its relay Pod are gone from the API: these print the namespace
   and the name of each that is still there.

   ```
   kubectl get resourceclaims -A -o json |
     jq -r '.items[].metadata | select(.uid == "<claim UID>") | [.namespace, .name] | @tsv'
   kubectl get pods -A -o json |
     jq -r '.items[].metadata | select(.uid == "<Pod UID>") | [.namespace, .name] | @tsv'
   ```

   For a claim that stopped in its Prepare, take the Pod UID from the claim, while it exists:

   ```
   kubectl get resourceclaims -A -o json |
     jq -r '.items[].metadata | select(.uid == "<claim UID>") | .ownerReferences[]?.uid'
   ```

   Delete what the first two print, the Pod first. Deleting the Pod of a relay that still
   runs ends its calls, with `relay.protocol` 2 after a drain of up to 570 seconds by
   default. kubelet must have its checkpoint file again: a restart of kubelet writes one.
   *Not yet run from this guide.*

2. Ask for the claim to be cleared, and run the same command again while it prints
   `no result yet`.
   *Followed on kind with `kamailio`, for a block in Cooling; the refused HolderReleases
   were deleted with `--all`.*

   ```
   dra-voip-plan clear-holder -node <node> -block <block> -claim-uid <claim UID>
   ```

   It prints that dra-voip-node `cleared claim <claim UID> from block <block>`, or
   `Refused` with the reason: `the claim is still in the API`, for example, or that the
   checkpoint file does not exist. After a refusal, remove its cause, delete the
   HolderRelease that the command names with `kubectl delete holderrelease <name>`, and
   ask again.

If the API server goes away, `clear-holder` fails. Run it again once the API server answers.

The block then goes on through its cycle, and becomes Available once it has cooled,
unless it is quarantined on the way or its record retires it.

## Transferring an address to a new machine

A record names the machine that may serve its address. Hand it to another machine when
the old one is replaced, and to the same machine when its dra-voip-node no longer trusts
its local state. That shows as a quarantine of every block with the reason
`LocalStateUntrusted` or `LocalStateStale`, or `DuplicateIdentity` when another copy of
the machine wrote the record. After a transfer the new owner starts with every block
Quarantined, so the old blocks are retired and new ones added.

1. Fence the old machine: stop it outside the machine, through the hypervisor or the
   BMC, and keep the record of that stop, such as the hypervisor's log line of the
   destroy, as the fencing reference. A reboot does not fence. Make sure that no copy of
   the machine can come back from a snapshot or a backup: DRA VoIP cannot detect a copy
   that never reaches the API server. For `DuplicateIdentity`, fence the other copy. For a
   transfer to the same machine with no other copy, the statement of step 4 is enough.
   *Followed on kind, with a stop of the old node's container as the fencing.*

2. Wait until no relay Pod of the record's blocks on the old node is left in the API,
   whatever its phase; the transfer refuses until then. On a node that cannot be reached,
   the relay Pods stay bound to it until their toleration of an unreachable node ends, after
   the seconds in the Pod's `spec.tolerations`, 300 by default, and then stay there Terminating.
   A relay Pod can also be left Failed. Delete them only after the fencing, with
   `kubectl delete pod -n <namespace> <pod> --force --grace-period=0`.
   *Followed on kind for Terminating Pods.*

3. Join the new machine to the cluster, and read the machine UUID of its Node, which the
   transfer must name. The new machine must not own a record yet: dra-voip-node serves
   one record. *Followed on kind, with a worker that owned no record.*

   ```
   kubectl get node <new node> -o jsonpath='{.status.nodeInfo.systemUUID}'
   ```

   The address must move to the new machine too, outside DRA VoIP: dra-voip-node skips a
   block whose `localIP` is on none of the node's interfaces, with a `LocalIPAbsent`
   Event.

4. Transfer the record. *Followed on kind.*

   ```
   dra-voip-plan transfer -realm <realm> -ip <localIP> -node <new node> -machine-uuid <UUID> \
     -fencing-ref '<fencing reference>' -statement '<the old machine has no other copy>'
   ```

   It prints `transferred <realm>.<localIP> to node <new node>; conflictAck <from> to <to>
   (<n> conflicts acknowledged)`. The record's last owner now names the new node with the
   next incarnation, the reason `transfer`, the fencing reference and in
   `retiredClaimUIDs` the claims the old node's relays held, which no Prepare accepts
   again. For the same machine, `-fencing-ref` may be left out, and the statement stands
   for it; a further transfer to it needs a new `-fencing-ref`.

5. Wait for a quarantine with the reason `TransferInit` for each block of the record, from
   the new owner's dra-voip-node. On a new machine that joined under the old machine's Node
   name, that dra-voip-node exits at each start until the transfer, and kubelet waits longer
   before each restart. It takes the transfer at its next start. If no quarantine comes
   within a minute, delete that dra-voip-node Pod; the DaemonSet starts another, which takes
   the transfer as it starts. *Followed on kind; the quarantines came about a second after
   the transfer. In the lab, on a new machine with the old machine's Node name, they came
   after about 2, 6 and 26 seconds.*

   Then wait until these two numbers are the same. dra-voip-node has then finished the
   transfer; a block added before that can be Quarantined with the others.

   ```
   kubectl get endpointownership <realm>.<localIP> \
     -o jsonpath='{.status.writerIncarnation} {.spec.owners[-1:].incarnation}'
   ```

6. Retire each block of the record, as [Retiring a block](#retiring-a-block) says; a block
   Quarantined by the transfer has no relay and retires in the next round. Then add new
   blocks, load their counters on the new node and ask for relays under new names with
   `Relay` objects. *Followed on kind: a call through a relay on the new block passed the
   checks of g0run m01.*

   With `witness.source` kamailio, load [the access rules](#the-access-rules-of-the-relays)
   on the new node too, after the counters and before you ask for relays. *Followed on kind
   with `kamailio`, up to a call through the new relay.*
7. After a transfer to another machine, remove `/var/lib/dra-voip` from the old machine's
   disk before that machine starts again, or reinstall it. If it is to run dra-voip-node
   again, create the directory empty, owned by root with mode 0700. *Followed on kind with
   `kamailio`: dra-voip-node ran there without blocks, and the record got no conflict.*

The transfer refuses with a message that names the fix:

| Message | What to do |
|---|---|
| `Pods still use the claims of node <node>: ...` | Step 2. |
| `node <node> owns 2 records; one is supported` | Transfer to a machine that owns no record. |
| `machine UUID <UUID> is not node <node>'s systemUUID ...` | Use the UUID of step 3. |
| `a transfer to another machine needs the reference of the old machine's fencing` | Give `-fencing-ref`. |
| `a node reported "record <record> ... incarnation <n>"; settle that first` | Run the `enroll` or `reenroll` that it names, as step 1 of [After a restore](#after-a-restore-of-the-api-servers-data) says, then the transfer, from the machine in the message. If that machine is fenced and its Node is gone, or now belongs to another machine, delete its `ReenrollNeeded` Event in namespace `default` instead, as cluster-admin. When `<n>` is the incarnation of the last owner, fence the machine that must not serve the address, then delete the Event. |
| `<record> has an OlderOwner conflict of node <node>: ...` | Reenroll the record on that node, as step 1 of [After a restore](#after-a-restore-of-the-api-servers-data) says, then transfer it from there. If the machine of that node is fenced and cannot come back, run `dra-voip-plan ack-conflicts -record <record>`, then the transfer. |
| `<record> got <n> more conflicts while it was being written; ...` | Look at `status.conflicts` of the record, then run the transfer again. |
| `<record> was transferred to node <node> with this fencing reference, and has <n> conflicts since; ...` | Look at the conflicts, then run `dra-voip-plan ack-conflicts -record <record>`, or transfer again with a new `-fencing-ref`. |

If the API server goes away while `transfer` runs, run the same command again once it
answers. When the first write took effect, it prints
`was transferred already: <realm>.<localIP> to node <new node>; ...` and writes nothing.

When the `state.db` of a node holds a record that the node served and that another
machine now owns on another node, dra-voip-node on that node quarantines the record's
blocks with the reason `ForeignMachine` at each start. It adds a conflict to the record at
the first such start after the node boots, and again when the record's last owner
changes, when the record no longer holds a `ForeignMachine` conflict of this machine from
this boot, or when a start does not complete the quarantine. Unless it also has a record
of its own to serve, it then stops. When it has one, it serves that record only once
these steps succeed, and tries them again at each round until then, with a Warning Event
`RecordNotRefused` on the node at most once a minute for each such record. The other
machine's record stays frozen until its conflicts are acknowledged:

1. Find the conflict in `status.conflicts` of the record. It names the node and the
   machine that added it.
2. If dra-voip-node stopped, change `node.nodeSelector` so that it no longer selects that
   node.
3. Run `dra-voip-plan ack-conflicts -record <record>`.

## Maintenance of a node with relays

A reboot that cuts a relay's start, or ends a relay of an earlier boot, quarantines its
block, and each quarantine costs a block for good. So a node's relays are drained before
the node is drained or rebooted, and its blocks are back in Cooling, Available or Retired
first; on the node of Kamailio's Pod, in Available or Retired. A block that is cooling at
the reboot starts cooling again in the new boot.

A RelayDrain request drains relays so that each call can end. voip-controller carries it
out when it runs with `witness.source` kamailio and `relay.image` set. The request names
one relay Pod by namespace, name and UID, or a node in `spec.target.node`, and then every
relay on the node is drained, including relays that start there later. For each relay,
voip-controller takes its set out of Kamailio's candidates, waits until the executor has
applied that, and then asks the relay to drain within 14,734 seconds by default. The
relay drains only with `relay.protocol` 2: a relay of protocol 1 is never registered with
Kamailio, so voip-controller does not ask it to drain.
An administrator creates the request with `dra-voip-plan drain`, which sets
`spec.requester` to their own user name. For a node, or for one relay Pod:

```
dra-voip-plan drain -node <node>
dra-voip-plan drain -relay <namespace>/<pod>
```

*Followed on kind with `kamailio`, for relays without a call.*

Run again with the same target, it prints the request's conditions, which show how far it
got. For one relay Pod it does so only while the Pod still exists, since it looks up the
Pod's UID first; once the Pod is gone, `kubectl get relaydrain <request> -o yaml`, with
the name that `dra-voip-plan drain` printed, shows them.
A request for one relay looks only at the RelayEpoch on the node of the relay's Pod. The Pod
has to be there when voip-controller accepts the request: if it is gone by then, the request
is refused with the reason `TargetGone`. While the relay has no RelayEpoch yet, `Accepted` is
`False` with the reason `NoRelayEpoch`, and the drain begins once there is one. A refused
request stays refused: delete it with `kubectl delete relaydrain <request>` before you ask
again. To drain a relay whose Pod is gone, ask to drain its node, which drains every relay on
it. An accepted request goes on after its Pod is gone, once the node is recorded.
While `Draining` is `False` with the reason `StillCandidate`, the node does not own the
relay's block, and the drain begins once the relay's set is no candidate.
The relay drained only when `Completed` is `True`. If `Completed` is `Unknown` with the reason
`RelayNodeUnknown`, the Pod went before its node was recorded: check the calls on the node it
ran on, then ask to drain that node, which drains every relay on it.
`dra-voip-plan end-calls` with the same target asks to end the calls still on the
draining relays, once more each time it runs, and `dra-voip-plan force-stop` stops them.
For a node, both are for the relays there when they run. A relay that has no RelayEpoch yet
counts as one that starts later. Such a relay is only drained: run `end-calls` again to end its
calls, or `drain` and `force-stop` with `-relay` to stop it.
The condition `CallsEnded` says how the end of calls went. For a node it sums up the relays,
and `status.relays` of the request has the report of each. For one relay it is `Unknown` with
the reason `NotReported` until the executor reports, also after the relay ended. It is `False`
with that reason once no report can come: the relay ended before the executor was asked, or its
set has another relay now. If it is still `Unknown` after the relay ended, it also turns
`False` with that reason when the set is gone or the relay's node no longer owns the block.
`end-calls` does nothing for a relay whose node does not own its block, and a request for such
a relay gets no `CallsEnded` condition if it has none yet.
If Kamailio restarted after the relay was registered, `end-calls` is `Done` only once the
relay has drained too. The relay keeps a call that was not answered before the restart until
its own timeout, an hour after the call's last packet. While only the drain is missing, the
`CallsEnded` condition of a request for one relay has the reason `RelayNotDrained`. After
150 seconds it turns from `Unknown` to `False` with the same reason, and the end of the
drain does not change it: `Completed` shows that. To stop the relay sooner, use
`force-stop`.
voip-controller leaves the Pod of a relay that `force-stop` stopped: read its log, then delete it
with `kubectl delete pod -n <namespace> <pod>`.

A forced stop does not wait for the calls or for the executor. voip-controller takes the
relay's set out of the candidates and at once asks the relay's node to stop the relay. A
relay that is still Starting is stopped once it is Serving, so one of protocol 1 is never
stopped this way. dra-voip-node moves the block to Quarantined, with the reason
`ForcedStop`, before it kills the relay, so each forced stop costs a block. While the
executor is down, Kamailio can still pick that relay for new calls, and they can fail
until the executor runs again and has applied the change. For a relay whose node
does not own its block, voip-controller changes no set and asks once the set is no
candidate for that relay.

The deadline of 14,734 seconds is longer than the 14,400 seconds after its ACK at which
Kamailio ends a call. With `kamailio.callLimitSeconds` set, Kamailio ends a call after
that many seconds, and the deadline is 334 seconds more than that. When a relay has not
drained by the deadline, voip-controller records a Warning Event `DrainDeadlineReached`
about its RelayEpoch, in the namespace `default`, also for a drain without a request, such
as a retired block's. It can record it again after a restart. It does not stop the relay.
A relay Pod of protocol 2 has a grace period of
`relay.terminationGracePeriodSeconds`, 600 seconds by default, and the relay keeps the
last 30 of them to stop. The 570 seconds in the steps below are what the default leaves.

A node that shuts down without the steps below can give its relays less than that. The
kubelet's `shutdownGracePeriod` is 0 and its `shutdownGracePeriodByPodPriority` empty by
default
([`types.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/kubelet/config/v1beta1/types.go)
L875 to L919). With neither set, the kubelet does not hold the shutdown for the Pods, and the
calls are cut off. With one of them set, a relay gets its own grace period or the time that the
setting gives a Pod of its priority, whichever is shorter. For `shutdownGracePeriod` that time
is `shutdownGracePeriod` less `shutdownGracePeriodCriticalPods`.

A node with a taint of its own runs relays only when the chart's `node.tolerations` and
`relay.tolerations` both tolerate the taint. A NoExecute taint evicts at once each Pod that
does not tolerate it. dra-voip-node then stops while the relays of protocol 2 still drain.
So put such a taint on a node only after step 3 below, or let both values tolerate it.

The steps below drain the relays with a RelayDrain request, or, where there can be none,
end them by deleting their Pods. With `relay.protocol` 1, a relay ends its calls at once,
and without demo media voip-relay does not start RTPengine, so it carries none. A relay of
protocol 2 drains on SIGTERM for up to 570 seconds, then ends the calls that are left.
voip-controller never creates a relay name again, so the relays come back only under new
names.

1. Cordon the node, so that no new Pod is scheduled to it. *Followed on kind.*

   ```
   kubectl cordon <node>
   ```

   `kubectl get node <node> -o jsonpath='{.spec.unschedulable}'` prints `true`. A call in
   progress goes on. A relay that asks for the node stays Pending until the uncordon of
   step 5, with the reason `Unschedulable`: kube-scheduler leaves an unschedulable node out
   before it allocates a claim.

2. End the node's relays. With `relay.protocol` 2, `witness.source` kamailio and
   `relay.image` set, ask to drain the node, so that each call can end first. *Followed on
   kind with `kamailio`, for relays without a call.*

   ```
   dra-voip-plan drain -node <node>
   ```

   Then wait until each RelayEpoch of the node has the phase `Ended` or `Quarantined`. Step 3
   retires the block of a Quarantined one. A relay ends after its last call. Until then the
   log of its container says each minute how many calls are left, and how many of them wait
   for the answer to an offer, as a call that rings does. At the deadline
   above the request only gets the condition `DeadlineReached`. To end the calls earlier, or
   those that are left then, use `dra-voip-plan end-calls -node <node>`.
   `dra-voip-plan force-stop -node <node>` stops every relay then on the node that has not
   ended, also one with calls, and each costs its block.

   ```
   kubectl get relayepochs -o json |
     jq -r '.items[] | select(.spec.node == "<node>") | [.metadata.name, .status.node.phase] | @tsv'
   ```

   The executor counts the dialogs of each relay every 10 seconds: `status.kamailio` of its
   RelayEpoch has the count in `dialogs`, which is left out at 0, and the time of the read in
   `snapshotTime`. Without a `snapshotTime` the relay has not been counted, and one much older
   than 10 seconds says that the executor is down, or cannot list the SetAuthorities, read
   Kamailio or write the RelayEpoch in time. A Quarantined or Ended relay keeps its last count.

   ```
   kubectl get relayepochs -o json |
     jq -r '.items[] | select(.spec.node == "<node>") | .status.kamailio as $k |
       [.metadata.name, $k.dialogs // 0, $k.snapshotTime // "not counted"] | @tsv'
   ```

   With `witness.source` kamailio and `relay.image` set, voip-controller deletes the Pod of
   a relay whose `status.node.endReason` is `PlannedEnd`; otherwise it deletes none of these.
   Delete each other relay Pod that the relay Pods list above still shows. If one of protocol 2
   still has calls, they get the 570 seconds above. Without a request, as with
   `relay.protocol` 1, that is every relay Pod on the node.
   *Followed on kind.*

   ```
   kubectl delete pod -n <namespace> <pod>
   ```

3. Wait until no relay Pod is left on the node and each of its blocks is Cooling,
   Available or Retired, as the blocks list above shows. A block goes from Cleaning to
   Cooling once no socket is left on its ports and, for a relay registered with Kamailio,
   once the evidence shows that its calls have ended. It goes to Available after 30 seconds
   of cooling. A block quarantined here has its reason in the quarantines list; retire it as
   [Retiring a block](#retiring-a-block) says. *Followed on kind.*

   A block whose relay was ready to register but was not registered stays Cooling while its
   RelayEpoch does not exist: retire it too. After the 30 seconds the log of dra-voip-node
   says `cooled block <block>: its RelayEpoch does not exist` for it. *Followed on kind and in
   the lab with `kamailio`. In the lab the RelayEpoch was deleted by hand, in place of a lost
   one.*

   When Kamailio's Pod runs on the node, step 4 starts Kamailio again. Then wait until each
   block is Available or Retired, and before step 4 do step 1 of
   [Replacing blocks after a restart of Kamailio](#replacing-blocks-after-a-restart-of-kamailio)
   for the relays on the other nodes. Step 4 here is the restart that it names, and this
   node stays cordoned until step 5. *Followed on kind and in the lab with `kamailio`, for
   relays without a call on the other nodes.*

4. Drain the node or reboot it. dra-voip-node is a DaemonSet Pod, which `kubectl drain`
   leaves running with `--ignore-daemonsets`. A relay Pod still on the node stops the
   drain, since it has no controller and an `emptyDir`; do not force it, go back to
   step 2. When voip-controller runs on the node, the drain evicts it and its Deployment
   starts it on another node. *Followed on kind with the drain, and in the lab
   with a reboot after it.*

   ```
   kubectl drain <node> --ignore-daemonsets
   ```

   Kamailio's Pod stops the drain too, since it has `emptyDir` volumes: delete it first. The
   new Pod does not have Kamailio's dialogs
   ([known issues](known-issues.md#kamailios-dialogs-live-in-one-pods-emptydir)). It stays
   Pending until step 5 when `kamailio.nodeSelector` selects no other node. *Followed on kind
   and in the lab with `kamailio`, with such a selector.*

5. After a reboot, load the counters of the node's blocks again: the table `inet dravoip`
   went with it, and without it no block that cools returns to Available and no relay
   starts. Write the batch, and load it on the node with `nft -f counters.nft`. With
   `witness.source` kamailio, load [the access rules](#the-access-rules-of-the-relays) after
   it. *Followed in the lab with `kamailio`.*

   ```
   kubectl get endpointownership <record> -o json | nftrules -node <node> >counters.nft
   ```

   After the maintenance, check that dra-voip-node runs on the node again, that every
   block is back to Available once cooled, and that the quarantines list has nothing new.

   ```
   kubectl get pods -n dra-voip-system -o wide --field-selector spec.nodeName=<node>
   ```

   If a RelayDrain request named the node, delete it before the uncordon: while it exists,
   a relay that starts on the node is drained too. Deleting it does not cancel a drain that
   began. Then uncordon the node. *Followed on kind without a request, and with `kamailio`
   with one.*

   ```
   kubectl get relaydrains -o json |
     jq -r '.items[] | select(.spec.target.node == "<node>") | .metadata.name'
   kubectl delete relaydrain <request>
   kubectl uncordon <node>
   ```

6. Ask for the relays again under new names with `Relay` objects. On the node of Kamailio's
   Pod, wait first until Kamailio is open again. *Followed on kind, and in the lab on the
   node of Kamailio's Pod.*

If the API server goes away halfway, the relays keep running, and dra-voip-node logs
`periodic round failed` each round. A relay that is ending then can lose its block: when
the relay was registered with Kamailio, its block in Cleaning needs the executor's
evidence, which comes through the API server. When the relay was ready to register but
never was registered, dra-voip-node has to read that in its RelayEpoch, through the API
server too. Without the one or the other for 120 seconds, the block goes to Quarantined
with the reason `CleaningDeadline`. A block that cools stays in
Cooling, since its return to Available is written to the record first. `kubectl` steps
fail and are run again once the API server answers. Wait for it before the reboot of step
4: after a boot, dra-voip-node registers with the kubelet only once it has read the
records, and retries each round until then.

## Stopping dra-voip-node on a node

The kubelet unprepares a relay's claim through dra-voip-node after the relay's Pod has
stopped. While dra-voip-node is down, that waits: the Pod is not marked as terminated, and
its block stays held until dra-voip-node runs again
([`doc.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/staging/src/k8s.io/dynamic-resource-allocation/kubeletplugin/doc.go)
L39 to L51). So dra-voip-node stops last on a node. `kubectl drain --ignore-daemonsets`
keeps this order by itself, since it leaves dra-voip-node running. An upgrade or a
rollback of the chart stops dra-voip-node one node at a time by default while its new Pod
starts; on kind, with `witness.source` none, it left the relays running, as
[Upgrading and rolling back the chart](#upgrading-and-rolling-back-the-chart) says.
`helm uninstall`, or a `node.nodeSelector` that no longer selects a node, stops it for good.
A new `node.nodeSelector` changes the DaemonSet's Pod template, so it also replaces
dra-voip-node on each node it keeps, as an upgrade does.
Before `helm uninstall`, or a `node.nodeSelector` that drops a node:

1. End the relays of each node it leaves, as steps 1 to 3 of
   [Maintenance of a node with relays](#maintenance-of-a-node-with-relays) say.
2. On each of those nodes, check that the kubelet holds no prepared claim of `dra.voip`.

   ```
   kubectl get --raw /api/v1/nodes/<node>/proxy/metrics |
     grep '^dra_resource_claims_in_use{driver_name="dra.voip"}'
   ```

   The kubelet prints the metric `dra_resource_claims_in_use` for a driver only while it
   has a prepared claim of that driver, never with a count of 0
   ([`claiminfo.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/kubelet/cm/dra/claiminfo.go)
   L368 to L383 and L459 to L469). Go on once the command prints nothing. If a line
   stays after the relay Pods are gone, wait a minute: while dra-voip-node runs, the
   kubelet unprepares the claims of Pods that are gone every 60 seconds
   (`defaultReconcilePeriod` in
   [`manager.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/kubelet/cm/dra/manager.go)).
   The command needs `get` on `nodes/proxy`, and fails while the API server is away; run
   it again once it answers.
3. Before `helm uninstall`, save the values of the release:

   ```
   helm get values dra-voip -n dra-voip-system -o yaml >values.yaml
   ```

   Run `helm uninstall`, or upgrade with the new `node.nodeSelector` as step 1 of
   [Upgrading and rolling back the chart](#upgrading-and-rolling-back-the-chart) does;
   that section also says what to do when the API server goes away during an upgrade.
   Check that no dra-voip-node Pod is left on each of those nodes and, 30 seconds later,
   that the blocks list above shows nothing for it. If a RelayDrain request named the node,
   delete it, then uncordon the node, as step 5 of
   [Maintenance of a node with relays](#maintenance-of-a-node-with-relays) shows.
   *Followed on kind without a request.*

   If the API server goes away during `helm uninstall` and the command fails, run it again
   once the API server answers. The dra-voip-node Pods can then stay for more than a minute.
   Helm 4 can also report success and remove the release although it left objects. It lists
   them after `resource(s) were not deleted because their ownership could not be verified`,
   and a second `helm uninstall` fails with `release: not found`. Install the same chart
   again with the saved values, so that Helm has the objects in a release, and uninstall
   that. *Followed on kind with Helm v4.3.3.*

   ```
   helm install dra-voip <chart> -n dra-voip-system -f values.yaml --wait
   helm uninstall dra-voip -n dra-voip-system
   ```

Once no dra-voip-node of a node is connected to the kubelet, the kubelet deletes the
node's `dra.voip` ResourceSlices 30 seconds later (`defaultWipingDelay` in
[`manager.go`](https://github.com/kubernetes/kubernetes/blob/v1.38.0/pkg/kubelet/cm/dra/manager.go)).
From then on no relay can get one of the node's blocks, and the blocks' `dra.voip/state`
taints are gone with the slices, until dra-voip-node runs again and publishes them. An
upgrade keeps the slices only when the new Pod registers within those 30 seconds, which
is one reason to pull its image first.

`helm uninstall` leaves the chart's CRDs in place. Before you install a newer chart whose
CRDs differ, run `make apply-crds` in that chart's source tree. Without it, Helm 3 installs
the chart and keeps the old CRDs. Helm 4 stops with `conflict with "dra-voip-crds"` if
`make apply-crds` was run for the chart you uninstalled. *Followed with Helm v4.3.3 and
v3.22.2 on an API server without nodes. The second chart was a copy of the first with one
enum value taken out of its ControlTerm CRD, not a newer release.*

## Reopening Kamailio after its executor closed it

The Kamailio executor keeps Kamailio closed to new calls when its local record is lost,
when the ControlTerm's term went below the term it committed to, as after a restore of
the API server's data from an old snapshot, and when the ControlTerm is not the one it
committed to and its term is not higher. It does the same as for a lower term when the
ControlTerm is at the committed term but its `status.fenceAck` is of an older one, though
the executor wrote that term's. The ControlTerm's `status.admissionReason` then
starts with `the local record is lost`,
`the ControlTerm's term went below the committed` or
`the ControlTerm is not the one of the committed term`, and except in the first case
`status.committedTerm` names that term. An administrator's recovery request ends the
closed state or, when the admission stays `Closed` after steps 1 and 2, a restart of
Kamailio's container. In the first case a restart of the container can take the place of
step 1. The reason then starts with `Kamailio started incarnation`, and step 2 is needed
after the restart. A restart costs the blocks of the relays registered before it. The
loss of the record can cost those of relays that are not registered, also without a
restart. See
[Replacing blocks after a restart of Kamailio](#replacing-blocks-after-a-restart-of-kamailio).
The ControlTerm is the chart's `kamailio.controlTerm`, `kamailio-0` by default.

Keep that name after the install. The chart creates the ControlTerm of another name at
term 0, below the committed term, and the executor then closes Kamailio to new calls. To
reopen it, set the old name again, whose ControlTerm the upgrade did not delete, and do
steps 1 and 2 below. *Not yet run from this guide.*

The executor also closes Kamailio when it cannot read the file of its local record. The
reason then starts with `the local record cannot be read`, and the `RecordUnread` Event and
the executor's log have the error. The executor tries the file again every second and opens
Kamailio once it can read it, without a recovery request. If the ControlTerm's term went
below the committed one in that time, the reason then says so, and the steps below apply.
If the file can be read and Kamailio stays closed, also with a reason that starts with
`auth_ready is 0, but the local record says`, restart Kamailio's container. Do not
remove the file: the record is lost then.

After the loss of the record, Kamailio stays closed until the executor can list Kamailio's
calls, also after a recovery request or a restart of its container. If the record is lost
at that time, Kamailio also stays closed until the executor can list the SetAuthorities
and the RelayEpochs. The executor cannot list more than 12,000 calls. A Warning Event
`CallWithoutRelay` about the Kamailio Pod says that some live calls name no relay in their
dialog variable `dra`. List the dialogs with `kamcmd dlg.list` in Kamailio's container to
find them.

After a restart of Kamailio in the first case, restart voip-controller too, as in step 2:
the executor waits for a higher term, and voip-controller raises the term only when it
becomes leader. The sets are back once the admission is `Open` and each SetAuthority with
a `spec.claimUID` shows the ControlTerm's `spec.term` and `Matched` in its status. Until
then the members of all sets can be disabled: a re-INVITE of a running call to such a
member gets 500, and a BYE sends the relay nothing. The executor also removes the members
of the sets that have no SetAuthority. To leave the members as they are, use the recovery
request instead. *Followed on kind with `kamailio`, without a running call.*

```
kubectl get controlterm kamailio-0 -o jsonpath='{.spec.term} {.status.admission}{"\n"}'
kubectl get setauthorities -o jsonpath='{range .items[*]}{.metadata.name} {.status.term} {.status.readBack} {.spec.claimUID}{"\n"}{end}'
```

1. Write the request in `spec.recovery`, with the ControlTerm's UID, the term it has now
   and a nonce not used before. The executor refuses a request with another UID, or with
   the nonce that `spec.recovery` had when the executor closed Kamailio.
   *Followed on kind with `kamailio`, for a lost record and for a term below the committed
   one.*

   ```
   kubectl get controlterm kamailio-0 -o json |
     jq --arg nonce "$(date -u +%Y%m%dT%H%M%SZ)" '.spec.recovery = {uid: .metadata.uid, term: .spec.term, nonce: $nonce}' |
     kubectl replace -f -
   ```

   `kubectl replace` sends the object with the version it read, so it fails with a
   conflict when the object changed in between, for example by a status write of the
   executor. Run it again then.

2. Read the highest `spec.term` of the SetAuthorities, then restart voip-controller:
   each time it becomes leader, it raises the term. The executor ends the closed state only
   once the term is above the request's and, when the term went below the committed one,
   also above `status.committedTerm`. Restart it until the term is also above the
   highest one read: voip-controller leaves a SetAuthority of a higher term as it is.
   Then check the admission as [What to look at](#what-to-look-at) shows. *Followed on
   kind with `kamailio`, for a lost record and for a term below the committed one.*

   ```
   kubectl get setauthorities -o jsonpath='{range .items[*]}{.spec.term}{"\n"}{end}' | sort -n | tail -n 1
   kubectl delete pod -n dra-voip-system -l app.kubernetes.io/name=voip-controller
   kubectl get controlterm kamailio-0 -o jsonpath='{.spec.term} {.status.committedTerm}{"\n"}'
   ```

   The last command can still print the old term. Run it again then: on kind Kamailio was
   open at the new term about 20 seconds after the delete.

3. When the admission stays `Closed` at such a term, restart Kamailio's container. A new
   Pod would lose Kamailio's dialogs ([known issues](known-issues.md#kamailios-dialogs-live-in-one-pods-emptydir)).
   Kamailio is open again once the admission is `Open`. When the reason keeps starting
   with `Kamailio started incarnation`, do step 2 again. *Followed on kind with `kamailio`,
   for a lost record and a request that the executor refused.* On the node of Kamailio's Pod:

   ```
   crictl stop --timeout 10 "$(crictl ps -q --name '^kamailio$')"
   ```

## After a restore of the API server's data

A restore costs the blocks of the relays registered since the snapshot: each goes to
Quarantined when its relay ends, as
[Replacing blocks](#replacing-blocks-after-a-restart-of-kamailio) says. The restored data
has no Pod for a relay whose Pod was created since the snapshot, so the kubelet stops that
relay soon after the restore. A relay of protocol 2 that still has calls then drains for up
to 570 seconds, as after a delete of its Pod.

When the ControlTerm's admission is `Closed`, first do
[Reopening Kamailio](#reopening-kamailio-after-its-executor-closed-it). A restore can also
keep the ControlTerm's term and take single SetAuthorities back. The executor refuses a
SetAuthority whose `spec.revision` is below the one it applied, and Kamailio keeps the
newer state. voip-controller adds 1 for each change, so the set can stay refused for
good. The executor logs both revisions, again once a minute, and changes the set's
`status.readBack` to `Mismatched` if it was `Matched`:

```
kubectl logs -n kamailio deploy/kamailio -c executor --since=2m |
  grep -oE 'set [0-9]+: refused revision [^\\"]*' | sort -u
```

A line reads `set 7: refused revision 5, older than the applied 9`, or
`set 7: refused revision 9: its content differs from the applied one`. Once voip-controller
and dra-voip-node run again, print the relay that each of these sets names, and the set's
RelayEpochs with the UIDs of their relay Pods:

```
kubectl get setauthority set-<id> -o json | jq -c '.spec | [.claimUID, .epoch, .candidate]'
kubectl get relayepochs -o json |
  jq -r '.items[] | select(.spec.setID == <id>) | [.spec.claimUID, .spec.epoch, .spec.podUID, .status.node.phase] | @tsv'
kubectl get pods -A -o json | jq -r '.items[] | select(.metadata.uid == "<podUID>") | .status.phase'
```

Raise the revision only in one of these cases:

- the set names no relay (`null` for the claim UID and the epoch);
- it names the relay whose Pod is `Running`;
- no relay of the set runs; then first wait until `candidate` is not `true`.

If it names another relay while one runs, wait until voip-controller has written the
running one, and print the set again. The new revision must be above the applied one, here
10. For a set whose block its node has retired, also set `.spec.disabled = true` in the same
write:

```
kubectl get setauthority set-<id> -o json |
  jq '.spec.revision = <applied revision> + 1' | kubectl replace -f -
kubectl get setauthority set-<id> -o json | jq -c '[.spec.revision, .status.revision, .status.readBack]'
```

If `kubectl replace` fails with a conflict, print the set's relay again, then run the
command with `kubectl replace` again. The set is applied once its status has the new
revision and `Matched`. *Followed on kind with `kamailio`, for a set whose relay runs and one
whose relay ended.*

A dra-voip-node whose own state is newer than its record writes the record's generation in
its next round, after any reenroll of step 1, and sends a `RecordWrittenBack` Event. Until
then it grants no block. A node whose disk or memory also went back to an earlier state, or
that lost its `state.db`, needs a [transfer](#transferring-an-address-to-a-new-machine).

Then bring the records back to what they were, before you add any new block. *Followed on
kind with `kamailio`, without the port ranges of an AddressPartition and with a transfer
to the same machine.*

1. Create each record that the snapshot does not have with `dra-voip-plan enroll`, with the
   incarnation that its node reports in a `ReenrollNeeded` Event. Enroll a record on another
   machine only once the one that served its address is fenced, as step 1 of
   [Transferring an address](#transferring-an-address-to-a-new-machine) says. That enroll has
   no `-incarnation`, and needs the fencing in `-statement`. It fails while a relay runs on a
   block that no record has. Put right the record of that relay's address first: create it if
   it is missing, and add its blocks with steps 3 and 4. If the relay's machine is fenced,
   delete its RelayEpoch as cluster-admin instead. *Not yet run from this guide.*

   When the Event says that a record has an older owner than the node, the node has added an
   `OlderOwner` conflict to the record, which freezes it. Keep a machine that a transfer
   replaced stopped until its record is reenrolled, and do not restart dra-voip-node on the
   new machine before that. Run this with the values of the Event; it also acknowledges the
   record's conflicts:

   ```
   dra-voip-plan reenroll -realm <realm> -ip <localIP> -node <node> -machine-uuid <UUID> -incarnation <n>
   ```

   If the record's last owner is another machine, that machine must be fenced: add
   `-fencing-ref` with the reference of its fencing, the one given to the transfer that
   replaced it. *Not yet run from this guide.*

   `a node reported "record <record> ... incarnation <n>"; settle that first` means that the
   machine in the message had the record later, or at the same incarnation. Enroll or reenroll
   the record there, with the values of the message. If that machine is fenced and its Node is
   gone, or now belongs to another machine, delete its `ReenrollNeeded` Event in namespace
   `default` instead, as cluster-admin. Of two machines at the same incarnation, fence the one
   that must not serve the address, and delete its Event. *Not yet run from this guide.*

   `<record> has an OlderOwner conflict of another machine, ...` means that a second machine
   says that it had the record later than the last owner. Reenroll the one with the later
   incarnation. When both have such a conflict, fence the other one, run
   `dra-voip-plan ack-conflicts -record <record>`, and then the `reenroll`. If the record's
   last owner is a third machine, keep that one stopped from before the `ack-conflicts` until
   the `reenroll` is done. *Not yet run from this guide.*

   Run again with the same values, `reenroll` writes nothing. When the record got conflicts
   since, it fails with `<record> was reenrolled on node <node> at incarnation <n>, and has
   <m> conflicts since`: look at `status.conflicts` of the record, and then run
   `dra-voip-plan ack-conflicts -record <record>`. With `and has an OlderOwner conflict of
   node <node> since`, reenroll the record with the values that this node reports. If its
   machine is fenced and cannot come back, run `ack-conflicts` instead. *Not yet run from this
   guide.*

2. Repeat each retirement since the snapshot of a block that the record lists, as in
   [Retiring a block](#retiring-a-block). Then repeat each `release-range` since the snapshot,
   as in [Moving media ports](#moving-media-ports-of-a-shared-public-address), once
   `status.retiredBlocks` names its block with `clean` true.

3. Set `retired` to true in the inventory for every retired block, and run
   `dra-voip-plan plan`. For every record the plan must start with all blocks that the
   record has, in the same order and with the same `retired`. Compare them:

   ```
   kubectl get endpointownership <record> -o json |
     jq -r '.spec.blocks[] | [.name, .retired // false] | @tsv'
   jq -r '.records[] | select(.name == "<record>") | .blocks[] | [.name, .retired // false] | @tsv' <plan>
   ```

4. Run `add-block` with this plan for every record, one after the other. It puts back the
   blocks, SetAuthorities and port ranges that the API server does not have. Add
   `-address-partitions` when the chart has `node.addressPartitions=true`, and
   `-revocation-ref <reference>` for a record that ports were moved to:

   ```
   dra-voip-plan add-block -plan <plan> -record <record> -witness-source <source>
   ```

   Start with the records that ports were moved from. Before you run it for the record that
   has the ports now, wait until `status.retiredBlocks` of the earlier one names the retired
   block with `clean` true. In the other order `add-block` refuses to put the retired block
   back, with `publicTuple`. When the record lacks both a retired block and a later one on its
   ports, `add-block` puts back the blocks before the later one and fails: wait as above and
   run it again.

   `its <n> blocks are not the first of the <m> the plan has` means that the plan and the
   record differ: go back to step 3.

   `node <node> has a relay on block <block>, which neither a record nor the plan has` means that
   the plan lacks a block that is in use: add it to the inventory and go back to step 3.

   `node <node>, which does not own the record, has a relay on its block <block>` means that
   the block is in use on another node. For a relay of an earlier machine under the owner's
   node name, it starts with `machine <UUID> of node <node>`. Wait until the relay has ended.
   If that machine is not coming back, fence it as step 1 of
   [Transferring an address](#transferring-an-address-to-a-new-machine) says, and then delete
   the RelayEpoch that the message names, as cluster-admin. Do this for every relay that the
   message names, also when it says that the new blocks are in the record: `add-block` run
   again does not report a relay of an earlier owner. *Not yet run from this guide.*

   `node <node> has a relay on block <block> at incarnation <n>, later than the last owner's`
   means that the record still has an older owner: reenroll it as step 1 says, and run
   `add-block` again. If the relay's machine is fenced, or if the relay has ended and its node
   no longer reports that incarnation, delete the RelayEpoch as cluster-admin instead. *Not yet
   run from this guide.*

Add a new block only once `add-block` has succeeded for every record.

## Replacing blocks after a restart of Kamailio

When the executor registers a relay, it writes Kamailio's incarnation to
`status.kamailio.token` of the relay's RelayEpoch, and that value never changes. Each start
of Kamailio is a new incarnation. After a registered relay ends, dra-voip-node puts its
block back in service only with evidence from the same incarnation that the relay's calls
have ended. So a relay registered before a restart of Kamailio keeps running, but once
it ends, after a drain or a delete of its Pod, its block goes to Quarantined with the
reason `KamailioDistrusted`. So does the block of a relay that was ready to
register and whose RelayEpoch has `status.kamailio.candidate`, registered or not: its set
may have had calls that the executor's record does not have, so there is no evidence that
they ended.

Do not delete the RelayEpoch of a running relay. Until the relay has reported that its
drain is complete, dra-voip-node creates it again, but when the relay was ready to
register, its block goes to Quarantined once the relay ends, with the same reason. A
restore of the API server's data from a snapshot without the RelayEpoch has the same
effect. For a deletion after that report, see [Retiring a block](#retiring-a-block).

Kamailio and its executor share one Pod. Kamailio starts again when its container
restarts, as after a crash, and in each new Pod: after a delete or an eviction of the Pod,
an upgrade or a rollback that changes one of its images, the chart's `g2.cfg` or anything
else in its template. A restart of the executor's container alone does not restart Kamailio.

Kamailio's container has no liveness probe, so the kubelet restarts it only when
Kamailio exits. A probe that failed by mistake would cost the blocks above, and one on
the ctl socket could: a call there can wait for each relay that does not answer. Whether
to restart a Kamailio that hangs is the administrator's decision. The container turns not
Ready about a minute after the last call of the executor on the ctl socket that succeeded.
When only the SIP workers hang, the ctl socket may still answer, and then nothing in this
release shows it.

1. Before a planned restart, end the relays whose blocks you want to keep, as steps 1 to 3
   of [Maintenance of a node with relays](#maintenance-of-a-node-with-relays) say. But wait
   until each block of the node is Available or Retired: Cooling is not enough here. A
   block that stays Cooling because its RelayEpoch does not exist becomes neither until
   you [retire it](#retiring-a-block). While
   the executor's local record is lost, it gives no evidence, and the block of a registered
   relay that ends then goes to Quarantined too. To keep blocks in that case, first end the
   closed state with the recovery request of
   [Reopening Kamailio](#reopening-kamailio-after-its-executor-closed-it). Once Kamailio is
   open again, as step 2 says, go on with steps 5 and 6 there: the node stays cordoned
   until then. The node of Kamailio's Pod is the exception, since no new Pod is scheduled to
   a cordoned node. Once each of its blocks is Available or Retired, delete any RelayDrain
   request that names it and restart Kamailio. If the new Pod stays Pending, uncordon the
   node then. A `helm upgrade --wait` waits for that Pod, so uncordon from a second shell.
   Step 6 still waits until Kamailio is open again. *Followed on kind with `kamailio`, for
   a node without Kamailio's Pod, with the executor's local record in place and with another
   block of the node left Quarantined.*

2. After a restart, once the ControlTerm's admission is `Open` with the new incarnation in
   the reason, print the incarnation, and with it as `<incarnation>` list the blocks that
   can go to Quarantined when their relays end, each with its node, its set and the phase of
   its relay. If the admission stays `Closed`, go on as
   [Reopening Kamailio](#reopening-kamailio-after-its-executor-closed-it) says.

   ```
   kubectl get controlterm kamailio-0 -o jsonpath='{.status.fenceAck.incarnation}{"\n"}'
   kubectl get relayepochs -o json |
     jq -r --arg now "<incarnation>" '.items[] |
       select((.status.kamailio.candidate or .status.kamailio.registered and .status.kamailio.token != $now) and
         (.status.node.phase | IN("Registrable", "Draining", "DrainComplete"))) |
       [.spec.node, .spec.block, .spec.setID, .status.node.phase] | @tsv'
   ```

   The list can also have a relay that was never ready to register. The mark alone does not
   send its block to Quarantined.

3. Drain and end these relays when it suits their calls. Each block that goes to
   Quarantined then shows in the quarantines list of [What to look at](#what-to-look-at).
   *Followed on kind with `kamailio`, for relays without a call.*

4. Retire each of these blocks, then add a new block in its place, as
   [Retiring a block](#retiring-a-block) says. Give the new block a `kamailioSetID` that no
   block has had, on ports that no block has used or on another address. *Followed on kind
   with `kamailio`, with a block on other ports.*

The executor's answer to dra-voip-node is in `status.kamailio.evidence` of the RelayEpoch:

```
kubectl get relayepochs -o json |
  jq '.items[] | select(.spec.node == "<node>" and .spec.block == "<block>") |
    {name: .metadata.name, evidence: .status.kamailio.evidence}'
```

`untrusted` is `true` when Kamailio's incarnation is not the relay's. A block whose
evidence is not complete within 120 seconds goes to Quarantined with the reason
`CleaningDeadline`. Then `profiles` above 0 means dialogs that Kamailio still had,
`unterminated` above 0 calls without evidence of their end, and `outOfCandidates` `false`
that the relay's set was still a candidate, that Kamailio's counts of the set's admissions
did not match, or that the set's member was not disabled yet in Kamailio and in the set
database, which needs voip-controller and that database. Without `evidence`, the executor
did not answer: read its log. Replace such a block as in step 4.

If the API server goes away halfway, wait until it answers before you end more relays,
then run the `kubectl` step again: a block in Cleaning needs the evidence within the 120
seconds.

## Upgrading and rolling back the chart

An upgrade or a rollback replaces voip-controller and dra-voip-node, the latter one node
at a time. With `witness.source` none, neither ended a relay on kind: the relay Pods kept
running with the image and the command they were created with, and their calls kept their
media. With `kamailio`, the executor and Kamailio share one Pod of a `Recreate` Deployment,
so a new executor image, a new default of `images.kamailio` or `images.postgres`, or any
other change to that Pod's template ends the Pod and starts Kamailio again; the
[known issues](known-issues.md#kamailios-dialogs-live-in-one-pods-emptydir) say what that
did to the calls on kind. The template's annotation `dra.voip/g2-cfg` is the SHA-256 of the
chart's `files/g2.cfg`, so a chart with another `g2.cfg` starts Kamailio again even if no
image changes. That costs the calls that still ring and the blocks of the relays registered
before it. The new Pod's set database is empty: the executor writes the rows
of all sets whose relay Kamailio's node has a route to and reloads Kamailio once, at the
earliest 10 seconds after its start. New calls get 503 until Kamailio has these sets, which
takes longer with a relay that does not answer.
A relay that was registered before such a restart, or that was ready to register and whose
RelayEpoch has `status.kamailio.candidate` after it, keeps running, but its block goes to
Quarantined when it ends and never comes back. Read
[Replacing blocks after a restart of Kamailio](#replacing-blocks-after-a-restart-of-kamailio)
first. Its step 1, before the upgrade, ends the relays whose blocks you want to keep. Its
steps 2 to 4, after the upgrade, list the relays above, end them, retire their blocks and
add new ones. `<chart>` is the chart's directory in the new release's source tree.

1. Apply the CRDs of the new release, since Helm does not upgrade them, then upgrade the
   release with its values and the new images. *Followed on kind with `witness.source`
   none, without `images.executor`.* Without the new CRDs, the API server refuses
   the executor's write of `Unknown` with 422, and the ControlTerm keeps its last
   admission. The executor tries that write at each tick once the last read of
   Kamailio's incarnation in a tick has failed three ticks in a row or for 10 s. After it
   leaves `Closed` or `ClosedUnconfirmed` on the ControlTerm, it waits until that read
   answers again or it tries to set `auth_ready` to 1.

   The chart rolls dra-voip-node with `maxSurge: 0`: a node's old Pod stops before the new
   one's image is pulled, and the node has no plugin until the new Pod has registered.
   Pull the new node image on every node first, for example with `crictl pull <image>`.
   *Followed on kind at the later commit, on nodes that had the image already.*

   With `node.handover=true`, `node.updateStrategy.maxSurge=1` and
   `node.updateStrategy.maxUnavailable=0` the new Pod starts beside the old one and asks it
   to yield the node. The old Pod then stands by, still Ready, and is deleted once the new
   one is ready. If the new one fails first, or is not ready within 5 minutes, the old one
   takes the node back, and the rollout stops at that node for as long as the old Pod there
   is Ready. A Ready Pod there serves its node or stands by for it. A Pod that took the node
   back and does not serve it within 5 minutes is not Ready. The DaemonSet controller then
   deletes it and goes on to the next node, even if the new Pod is not Ready
   ([known issues](known-issues.md#a-node-handover-needs-the-api-server)). Another node whose
   old Pod is not Ready gets a new one without waiting for this node.
   The log of the Pod that stands by ends with `waiting for the lock`
   and `standby=true`, and the `Dra-Voip-Pod` header of `/readyz` names the one that serves.
   The old Pod yields to each new Pod only once. After a new Pod failed, also for a cause
   that is gone since, delete it, and the next one asks again. When the new release has
   changed the schema of `state.db`, the old one may not start again, and that node has no
   plugin until a release that reads it runs there. A Pod without `node.handover` never
   yields, and the rollout then waits at the first node. So set `node.handover=true` in one
   upgrade with `maxSurge` 0, and
   `maxSurge` 1 in a later one. Set `maxSurge` back to 0 before a downgrade to a release
   without `node.handover`. It needs `node.metricsPort` 0. *Followed on kind at the later
   commit, for an upgrade in which each new Pod became ready.*

   Outside the relay namespaces the chart's policies refuse a new Pod on the host network
   whose spec sets user 10001, the relays' user, for a container. Pods that already run
   stay, but their workload gets no new ones. This lists them; put the namespaces of
   `managedNamespaces` in the first line. A workload that has no Pod at that time, such as
   a CronJob between runs, is not listed. Give each workload another user before the
   upgrade. *Run against an API server without nodes.*

   ```
   kubectl get pods -A -o json | jq -r --argjson relay '["<namespace>"]' '.items[] |
     select(.spec.hostNetwork and (.metadata.namespace | IN($relay[]) | not)) |
     .spec.securityContext.runAsUser as $user |
     select(any(.spec.containers[], .spec.initContainers[]?;
       (.securityContext.runAsUser // $user) == 10001)) |
     "\(.metadata.namespace)/\(.metadata.name)"'
   ```

   The command reads the Pods' specs only. For a workload whose spec sets no user, see
   [Namespaces exempt from Pod Security](known-issues.md#namespaces-exempt-from-pod-security).

   To take a namespace out of `managedNamespaces`, create no more `Relay` there, drain its
   relays, as [Maintenance of a node with relays](#maintenance-of-a-node-with-relays) says
   for one relay Pod, and wait until each has ended. Then add
   `--set 'managedNamespaces={<namespace>,<namespace>}'` to the command below. That replaces
   the whole list, so name every namespace that stays. dra-voip-node, voip-controller and the
   chart's policies for relay Pods cover the managed namespaces only, but to check a
   HolderRelease dra-voip-node also lists the ResourceClaims of every namespace.
   `helm upgrade` stops at a Pod in a namespace taken out that has not ended and names it. To
   see that before `make apply-crds`, run the `helm upgrade` below with `--dry-run=server`
   first. If the upgrade itself stops there, put the namespace back in the list, finish the
   upgrade and take the namespace out in a later one. `helm rollback`, and a
   tool that renders the chart without a cluster, do not look: check it by hand. *Followed on
   kind with `kamailio`, with `helm upgrade` and for a relay without a call.*

   After that upgrade, set the namespace's Pod Security label to the level of the cluster's
   other workload namespaces, for example with
   `kubectl label namespace <namespace> pod-security.kubernetes.io/enforce=baseline --overwrite`.
   Where the API server's admission configuration sets that level as the default, removing
   the label with `pod-security.kubernetes.io/enforce-` is enough; without a default there, a
   namespace without the label is `privileged`. If the namespace is exempt in that
   configuration, take it out of the exemptions and restart the API server. Leave both as
   they are if other Pods there need them. Put the label or the exemption back before the
   namespace is managed again. *Removing the label was followed on kind with `kamailio`,
   where the default is `baseline`. The rest is not yet run from this guide.*

   Before it changes anything, `helm upgrade` stops at a DeviceClass other than
   `dra.voip` that the chart's policy would refuse, and names that one class. To find
   such classes before `make apply-crds`, run the `helm upgrade` below with
   `--dry-run=server` first, and again until it names none. Add to the class it names a
   selector that is only `device.driver ==` and the quoted driver, and keep the selectors
   it has; a device must match them all. Or list the class with
   `--set 'uncheckedDeviceClasses={<class>,<class>}'`. That replaces the whole list, so
   name every class to be listed, in each run and in the upgrade itself. Until the
   upgrade, the policy of a release without `uncheckedDeviceClasses` refuses a change that
   leaves the class without such a selector. With `witness.source` kamailio and no
   ControlTerm CRD in the cluster, the last run still fails, with
   `ensure CRDs are installed first`: go on with `make apply-crds`. *Run against an API
   server without nodes.*

   With `witness.source` kamailio, the chart refuses a `kamailio.listen` whose port is
   below 1024, since Kamailio no longer runs as root. Before `make apply-crds`, choose
   another port and change it at the UAs too, then add
   `--set kamailio.listen=<address>:<port>` to the command below. *Followed on kind with
   `kamailio`.*

   With `relay.image` set, each relay Pod created after the upgrade requests 100m of CPU and
   128Mi of memory by default, and stays Pending while no node it may run on has that much
   left; `--set relay.resources=null` in the command below leaves the requests out.
   *Followed on kind at the later commit.*

   If the release sets `controller.metricsPort`, also pass `controller.metricsFrom` in the
   command below, with `--set-json` or a values file. Where the network plugin enforces
   NetworkPolicy, the new chart's policy otherwise stops the scrapes, also from a Prometheus
   Pod on voip-controller's node unless that Pod uses `hostNetwork`. A NetworkPolicy
   `voip-controller-metrics` made by hand must be deleted right before the command; see
   [Access](metrics.md#access). *Followed on kind with `kamailio`, for a scraper without
   `hostNetwork`.*

   With `witness.source` kamailio, start no drain and delete no relay Pod from here on until
   the upgrade is done. With `relay.protocol` 2, the new voip-controller drains the relay
   of each block that is marked retired, as [Retiring a block](#retiring-a-block) says. It
   can begin before the upgrade is done.

   The CRD EndpointOwnership takes no new owner in a record that has an owner with an empty
   `nodeName` or `machineUUID`. In a record with two blocks of the same `kamailioSetID` or
   gate port, no block can be added or retired alone; the whole address can still be
   retired. dra-voip-plan writes no such record, but another client could have. This lists
   them, before or after `make apply-crds`. *Run on example records, not on a cluster.*

   ```
   kubectl get endpointownerships -o json | jq -r '.items[] |
     select(any(.spec.owners[]; .nodeName == "" or .machineUUID == "") or
       (.spec.blocks | (map(.kamailioSetID) | length != (unique | length)) or
         (map(.gateIngress.port) | length != (unique | length)))) |
     .metadata.name'
   ```

   Then apply the CRDs and upgrade:

   ```
   make apply-crds
   helm upgrade dra-voip <chart> -n dra-voip-system --reset-then-reuse-values --wait \
     --set images.node=<image> --set images.controller=<image> \
     --set relay.image=<image> --set relay.rtpengineImage=<image> \
     --set images.executor=<image>
   ```

   Each image is pinned by digest. `--reset-then-reuse-values` keeps the values that the
   install and earlier upgrades set, and takes the new chart's defaults for the rest, so
   set each image the new release changes that the install set. Set `relay.image` and
   `relay.rtpengineImage` only when the install set them: with `relay.image` empty,
   voip-controller creates no relay Pods. `relay.image` needs `relay.protocol`, which has
   no default: if the install left it at 1, the default of earlier charts, add
   `--set relay.protocol=1`. With `--reuse-values` instead, an install without
   `relay.image` keeps that 1 and needs `--set relay.protocol=null`. Set `images.executor` only with
   `witness.source` kamailio. `images.kamailio` and `images.postgres`, when the install
   left them at their defaults, take the new chart's.

   A relay that runs RTPengine, with `relay.protocol` 2 or `relay.demoMedia`, first reads
   `rtpengine --version`. It ends, and its termination message names the version, unless
   the release is mr13.4.1.1 or later, the first with the whole fix for
   [CVE-2025-53399](https://www.cve.org/CVERecord?id=CVE-2025-53399). Sipwise's backports
   to older release lines, such as mr12.5.1.35, fix the heuristic learning mode. None of
   those lines has the change that applies `strict-source` while RTPengine learns an
   endpoint, and only the 12.5 line got the `recrypt` flag, from mr12.5.1.46 on. The
   chart's Kamailio sends `strict-source` by default (`kamailio.strictSource`), and
   `g2.cfg` with `WITH_SRTP` sends `recrypt`, so here a backport is a partial fix. To run
   a build that you have checked for both changes, such as a distribution's patched
   package, set `relay.acceptRTPengineVersion` to the first word its `rtpengine --version`
   prints after `Version:`. The relays then accept that version as well as mr13.4.1.1 and
   later.

   The DaemonSet moves on to the next node once the new Pod has been ready for 15
   seconds (`minReadySeconds`). A dra-voip-node that exits within that time stops the
   rollout at its node. One whose `/readyz` fails is marked not ready only 10 to 15
   seconds later, so the rollout may reach another node first. A reconcile round that
   fails without ending the process (`periodic round failed` in its log) does not stop
   the rollout. *Followed on kind at the later commit, for a process that exits at once.*

   A dra-voip-node that has published its ResourceSlices is not Ready once it has heard
   nothing of them for 2 minutes and 10 seconds while an API server answers. Each request
   for them that gets no HTTP response, or a 5xx, starts that time again. There is no
   response when the API server's name does not resolve, or when the connection or the TLS
   handshake fails or times out. So a node whose DNS or TLS setting is wrong stays Ready
   too, and its log has `periodic round failed` with the error. A 4xx, 429 included, does
   not start the time again. A dra-voip-node that starts while no API server answers is not
   Ready until it has published.

2. Wait for the DaemonSet's rollout: with Helm 3, `--wait` can return before the last
   node's new Pod is Ready. Then check that each dra-voip-node Pod runs the new image and
   has not restarted, and that the blocks and relays are as before, as
   [What to look at](#what-to-look-at) shows. *Followed on kind; the wait with `kamailio`.*

   ```
   kubectl rollout status daemonset/dra-voip-node -n dra-voip-system --timeout=5m
   kubectl get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node -o json |
     jq -r '.items[] | [.spec.nodeName, .spec.containers[0].image,
       (.status.containerStatuses[0].restartCount // "not started")] | @tsv'
   ```

3. To go back, roll back to the revision before the upgrade, which
   `helm history dra-voip -n dra-voip-system` lists. The CRDs stay those of the newer
   release. *Followed on kind.* An executor of a release without `Unknown` leaves a
   ControlTerm's `Unknown` in place until one of its steps writes another admission.
   Before a rollback to a release without `spec.recovery.uid`, remove `spec.recovery`
   from a ControlTerm that has it: the older voip-controller cannot raise the term of one
   that keeps it. *Followed on kind with `kamailio`.*

   ```
   kubectl get controlterm kamailio-0 -o json | jq 'del(.spec.recovery)' | kubectl replace -f -
   ```

   With `witness.source` kamailio, first look for the ControlTerm in that revision. The
   install's revision has it, unless the cluster already had one:

   ```
   helm get manifest dra-voip -n dra-voip-system --revision <revision> |
     grep 'kind: ControlTerm'
   ```

   If this prints a line, do not use `helm rollback`: it fails with Helm 3, and with Helm 4
   once voip-controller has raised the term. Upgrade to the older release's chart with that
   revision's values instead. *Run with Helm v3.22.2 and v4.3.3 against an API server
   without nodes, for a change of values and without `--wait`.*

   ```
   helm get values dra-voip -n dra-voip-system --revision <revision> -o yaml >old-values.yaml
   helm upgrade dra-voip <older chart> -n dra-voip-system --reset-values \
     -f old-values.yaml --wait
   ```

   Otherwise roll back:

   ```
   helm rollback dra-voip <revision> -n dra-voip-system --wait
   ```

   After either way back, do step 2 again, now for the older image. With Helm 3 both
   commands can return before the last node's new Pod is Ready. *Followed on kind with
   `kamailio` and Helm v3.22.2.*

   The policy of a release without `uncheckedDeviceClasses` wants a selector that is only
   `device.driver ==` and the quoted driver. After going back to one, either way, it
   refuses to create or update a class without such a selector, for example NVIDIA's
   classes, until the next upgrade.

   A rollback that failed at the ControlTerm changed other objects, but neither the
   ControlTerm nor its term, and it did not remove the objects that only the newer release
   has. Helm 3 reports success when the same rollback runs again, and still leaves them.
   Roll back to the last revision of the newer release, then upgrade to the older chart as
   above.

   `helm upgrade` with `--atomic`, or `--rollback-on-failure` in Helm 4, rolls back by
   itself when the upgrade fails, and that fails the same way when the revision it returns
   to has the ControlTerm. *The way out above was not tried after that.*

A rollback does not finish when the older dra-voip-node does not read the schema of the
state database that the newer one wrote, as for a release before schema 3. On the first
node it restarts, it exits with a termination message that starts with
`/var/lib/dra-voip/state.db: state database unreadable` and names both schemas, and it
restarts in a loop; the DaemonSet stops there, and `helm rollback --wait` fails when its
timeout ends. That node's blocks are not published while its dra-voip-node is down. Its
relay Pods keep running; a call through one of them was not checked on kind, where the
call ran through a relay on the other node and lost no packet. Upgrade again to the
release that wrote the database, as in step 1, whatever way out the older binary's
message names: releases before schema 3 name `helm rollback first`, which does not
apply here. On kind that took 7 seconds, and the node published its blocks in their
states as before.

A rollback also stops this way when the older release does not know a field that the newer
dra-voip-node wrote under the same schema, as `journalSeq`, a relay's last journal sequence
number. The newer dra-voip-node writes that field with every record of a relay's epoch, so
the rollback stops at a node where a relay started, began to drain or ended since the
upgrade. Any write of a block since the upgrade stops it too, as each writes the field
`untrusted`. The older dra-voip-node then exits with status 82, and its message names the
unknown field. Upgrade again here too. Do not run
`dra-voip-node state archive-unreadable`, the way out that the message names: the node
would lose its record of its blocks and relays. *Followed on kind with `kamailio`, back
to a release that does not know `journalSeq` and `recreated`.*

After a rollback, the block of a relay that the newer dra-voip-node recorded as a candidate
without a registration still goes to Quarantined once the relay ends. *Followed on kind with
`kamailio`, by the upgrade to the older chart, of a release that knows `untrusted`.*

From this release on, a voip-controller that stops after the API server refused a relay's
Create writes `create-refused` for that relay into the ledger, and creates the relay
again when it runs next. An older voip-controller, after a rollback, reads that value as
not a UUID: it logs `relay's ledger value is not a UUID; it is not created again`,
creates no Pod for the relay, and sets its Relay's `Stopped` condition with the reason
`PodGone`. Once the newer release runs again and the relay's new Pod exists, it removes
that condition. *Followed on kind at the later commit.*

A relay whose Create was refused stays without a Pod when no `create-refused` was
written for it: the voip-controller that sent the Create was from an older release, was
killed before it wrote the value, or could not write to the ledger. The ledger then has
the relay's name with no Pod UID, and the next voip-controller creates no Pod for it,
because one may have been created and deleted. It records the Warning Event
`RelayNotCreated` on its own Pod, and sets the Relay's `Stopped` condition with the
reason `NotCreated`; the last command of
[Upgrading from voip-relays](#upgrading-from-voip-relays) shows each Relay's reason.
Create a Relay with a new name and the same `nodeNames` in its place. The old Relay may
stay or be deleted: the ledger keeps its name either way, so a Relay of that name gets no
Pod. *Followed on kind at the later commit, for a voip-controller that was killed.*

If the API server goes away during `helm upgrade` or `helm rollback`, the command fails
and the release may be left half applied. Run the same command again once the API
server answers. *Followed on kind at the later commit, for a `helm rollback` of Helm
v4.3.3.*

The same `helm upgrade` can fail then with
`another operation (install/upgrade/rollback) is in progress`: Helm could not record that
the first one failed, and `helm history` shows its revision, the last one, as
`pending-upgrade`. While no Helm command runs for the release, delete the Secret of that
revision, and of no other, then run the same upgrade again. *Run with Helm v3.22.2 and
v4.3.3 against an API server without nodes, with `witness.source` kamailio.*

```
helm history dra-voip -n dra-voip-system
kubectl delete secret -n dra-voip-system sh.helm.release.v1.dra-voip.v<pending revision>
```

With `witness.source` kamailio, do not roll back to the deployed revision instead. When that
revision has the ControlTerm, the rollback fails, as step 3 says, after it has put Kamailio's
older Pod template back, and each change of the template restarts Kamailio.

With `witness.source` kamailio, the chart renders the ControlTerm only while the cluster
has none, which Helm's `lookup` tells it. `helm template` has no cluster to look in, so it
renders the ControlTerm with term 0 every time, and so does a tool that renders the chart
that way, such as Argo CD. Once voip-controller has raised the term, applying that object
fails: only voip-controller may change `spec.term`, and only by adding 1. Leave the
ControlTerm out of such a tool's syncs after the first one. *Followed on kind with
`kamailio`, with `kubectl apply` in place of such a tool.*

With `witness.source` kamailio, Kamailio sets the flags `strict-source` and
`port-latching` in every offer and answer when `kamailio.strictSource` and
`kamailio.portLatching` are true, the default of both. A relay whose gate predates a flag
refuses each request that has it, and a relay Pod keeps the image it was created with. So
when the release before the upgrade has such relays, an upgrade that restarts Kamailio
fails every call through them from its first offer: a caller for whom no other relay is
left gets 503 `No Relay`, and the relay logs
`flags [strict-source port-latching] not allowed`. A release whose chart has the value
has relays that take its flag. For the flags the older release lacks, upgrade in three
steps; `test/e2e/g2/strictupgrade.sh` follows them on kind with both flags, and checks
that a relay of the older release refuses a request with both:

1. Upgrade as in step 1 above, with `--set kamailio.strictSource=false` and
   `--set kamailio.portLatching=false` added, or only the second if the older release has
   `kamailio.strictSource`, so that Kamailio starts again without them.
   *Followed on kind.*
2. Replace each relay created before the upgrade: end it as step 2 of
   [Maintenance of a node with relays](#maintenance-of-a-node-with-relays) says, and ask
   for a new one, which runs the new `relay.image`. *Followed on kind.*
3. Once no relay of the old release is left, upgrade again with
   `--set kamailio.strictSource=true` and `--set kamailio.portLatching=true`, which starts
   Kamailio again with the flags. *Followed on kind.*

A call recorded before a flag was on keeps the flags it had: its restore does not send the
new one, so its exchange, up to the older bound (717 bytes without `strict-source`, 701
with it), takes the room at the gate that it took before the upgrade.

## Upgrading from voip-relays

Releases before the `Relay` object take their relays from the ConfigMap `voip-relays` of
each managed namespace; later ones take them from `Relay` objects only. Helm does not
upgrade the chart's CRDs, so the upgrade starts with them.

1. Apply the CRDs from the new chart's source tree, then upgrade the chart.
   *Followed on kind.*

   ```
   make apply-crds
   ```

2. The relays that `voip-relays` listed keep their Pods. Create a `Relay` of the same name
   and nodes for each, so that each shows its status; the ledger holds the name, so no
   second Pod is made. `nodeNames` takes Node names. *Followed on kind.*

   ```
   kubectl get configmap voip-relays -n <namespace> -o json |
     jq -c '.data | to_entries[] | {apiVersion: "dra.voip/v1alpha1", kind: "Relay",
       metadata: {name: .key, namespace: "<namespace>"},
       spec: (if .value == "" then {} else {nodeNames: (.value | split(","))} end)}' |
     kubectl create -f -
   ```

   Each Relay's status names its Pod's UID and claim, and the reason of its condition
   `Stopped` once the relay stopped or was not created:

   ```
   kubectl get relays -n <namespace> -o json |
     jq -r '.items[] | [.metadata.name, .status.podUID, .status.claimName,
       ([.status.conditions[]? | select(.type == "Stopped") | .reason][0] // "")] | @tsv'
   ```

A name added to `voip-relays` after the upgrade gets no Pod. voip-controller records one
Warning Event `VoipRelaysIgnored` that lists such names; ask for each with a `Relay`.
`voip-relays` can stay: a rollback reads it again.

## Confirming a replaced relay ledger

voip-controller writes each relay it admits into the ConfigMap `voip-relays-ledger` of the
relay's namespace, and never creates a Pod again for a name in it. It creates no new relay
in a namespace whose ledger was deleted and made again, was emptied, or lacks a name that
it held or that a Pod there has. It then records the Warning Event `LedgerReplaced` on its
own Pod, which names the namespace and a value to confirm. Relays that run are left alone.

While the ledger is missing, voip-controller creates no new relay in the namespace either,
and records the Warning Event `LedgerMissing`. To make the ledger again, run step 1 of
[Upgrading and rolling back the chart](#upgrading-and-rolling-back-the-chart) with the chart
and the images of the installed release. The new ledger counts as replaced while the
namespace still has the claim template `relay-endpoint`: go on with the steps below.
*Followed on kind, with the claim template in place.*

If `kubectl get resourceclaimtemplate relay-endpoint -n <namespace>` finds none,
voip-controller can take the new ledger for the first one. It then asks for no confirmation
and gives each Relay without a Pod a new one. So do step 1 below before the upgrade then.

1. Compare the Relays of the namespace with its Pods. After the confirmation, a Relay whose
   name is neither in the ledger nor the name of a Pod gets a new Pod, also if it had one
   that ended. Delete each Relay that is not to come back. *Followed on kind.*

   ```
   kubectl get relays -n <namespace>
   kubectl get pods -n <namespace>
   ```

2. Read the newest `LedgerReplaced` Event of the namespace. A voip-controller that starts
   again writes a new value, and only the newest one counts.

   ```
   kubectl get events -n dra-voip-system --field-selector reason=LedgerReplaced \
     --sort-by=.lastTimestamp
   ```

   The API server keeps an Event for an hour by default, and voip-controller does not
   repeat this one. After that, read the value from the ledger:

   ```
   kubectl get configmap voip-relays-ledger -n <namespace> \
     -o jsonpath='{.data.ledger_replaced_token}'
   ```

3. Annotate the ledger with that value.

   ```
   kubectl annotate --overwrite=true configmap voip-relays-ledger -n <namespace> \
     dra.voip/replaces-ledger=<value>
   ```

   voip-controller removes the annotation, writes the names and UIDs of the namespace's
   Pods that the ledger lacks into it, and creates relays again. *Followed on kind.*

If the ledger holds another UID for the name of a Pod, voip-controller leaves it as it is
and asks again each time it starts, until that Pod is deleted.
