# DRA VoIP

[繁體中文](README.zh-TW.md)

DRA VoIP is a Kubernetes
[Dynamic Resource Allocation](https://kubernetes.io/docs/concepts/resource-management/dynamic-resource-allocation/)
(DRA) driver for VoIP. Each [RTPengine](https://github.com/sipwise/rtpengine)
relay Pod claims a fixed IP address and UDP port block, and the SIP proxy
[Kamailio](https://github.com/kamailio/kamailio) keeps each call on its relay.
In telecom, DRA often means the Diameter Routing Agent. Here it means the
Kubernetes feature.

The DRA driver is [dra-voip-node](cmd/dra-voip-node). It publishes the blocks
of a node and prepares them for relay Pods.
[voip-controller](cmd/voip-controller) answers the witness requests of the
nodes, and [voip-relay](cmd/voip-relay) runs in each relay Pod and asks
dra-voip-node to authorize the relay's start. A
[Helm chart](deployments/helm/dra-voip) installs dra-voip-node and
voip-controller. `make demo` runs them on a kind cluster and places a call
through a relay that got its block from DRA.

The repository also holds a [media test](test/media) without DRA: a call
between two SIP user agents (pjsua) through Kamailio and RTPengine, in
rootless podman containers. The [acceptance table](docs/acceptance.md) holds
the verdict of every acceptance case.

## Design

A media relay writes its IP address and ports into the SDP of a call, and the
two sides of the call send RTP there. A call in progress therefore depends on
that address and those ports staying the same. Kamailio also has to send every
control command for a call to the relay that handles it.

An endpoint block holds the IP address RTPengine binds to on one node, the IP
address written into SDP, a UDP port range for media and one UDP port for the
control commands from Kamailio. The blocks are published as devices in
ResourceSlices, and each relay Pod claims one. Kubernetes picks a free block
and runs the Pod on that block's node, or leaves the Pod Pending if no block is
free. On the node, a DRA driver passes the block to RTPengine as its
configuration. A running relay keeps its block, so adding a relay does not
change the address or ports of one that is already serving calls.

The figures show the steps by which a relay Pod gets its block: steps 1 to 3
allocate the block, and steps 4 to 7 start the relay on the block's node.

<img src="docs/diagrams/block-path.svg" width="782" alt="dra-voip-node publishes its node's blocks and voip-controller creates a relay Pod; kube-scheduler allocates one of the blocks to the Pod's claim and binds the Pod to that block's node.">

[Mermaid source](docs/diagrams/block-path.mmd)

<img src="docs/diagrams/block-path-node.svg" width="835" alt="The kubelet calls NodePrepareResources on dra-voip-node and starts the relay Pod; voip-relay sends AuthorizeStart to dra-voip-node, and in the demo the SIP user agents send RTP to the relay.">

[Mermaid source](docs/diagrams/block-path-node.mmd)

Drawn from main at 680a25387. Solid arrows are requests, marked with how they
are sent: [API] for the Kubernetes API, [gRPC], [CRI] for the container runtime
interface, and [unix socket]. The dotted arrow is RTP media. Steps 1 and 2
happen in either order. kube-controller-manager is left out, and so are the
records each program writes, listed in the table below.

1. dra-voip-node, a DaemonSet, publishes the blocks of its node as devices in
   ResourceSlices. A block that is not free carries a taint that the claim does
   not tolerate.
2. voip-controller, a Deployment, creates the relay Pod that each `Relay`
   object of a managed namespace asks for. kube-controller-manager makes
   the Pod's ResourceClaim from the template `relay-endpoint`, which asks for
   one block.
3. kube-scheduler reads the ResourceSlices, allocates a free block to the claim
   and binds the Pod to that block's node. If no block is free, the Pod stays
   Pending.
4. The kubelet on that node calls Prepare, the gRPC call NodePrepareResources,
   on dra-voip-node, which grants the block, writes `endpoint.json` and opens
   `node.sock` in a directory that the Pod sees read-only at `/etc/dra-voip`.
5. The kubelet starts the Pod through the container runtime.
6. voip-relay sends AuthorizeStart through the unix socket `node.sock` and keeps
   the connection open while it runs.
7. In the demo, voip-relay starts RTPengine and forwards NG commands to it, and
   the SIP user agents (pjsua) send RTP to the block's address.

| Record | Written by |
|---|---|
| EndpointOwnership | dra-voip-plan creates it and writes its spec. dra-voip-node writes its status and asks for a witness; with the witness source `none`, as in `make demo-handover`, voip-controller answers. |
| RelayEpoch | dra-voip-node creates one for each authorized start, writes its phase and deletes old ones. |
| BlockQuarantine | dra-voip-node creates one for each quarantine. |

To drain a relay, Kamailio stops sending it new calls. The Pod is deleted after
its last call ends, and the block can be reused once cleanup is confirmed.

The figures show the states a block goes through on main: its cycle, how it is
quarantined, and how it is retired.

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
quarantined when the record names another machine, when the local state cannot be
trusted, when a witness shows a Kamailio dialog that the state does not expect,
when a foreign socket holds a port of the block, and when one claim is used by
two Pods.

[Mermaid source](docs/diagrams/block-states-quarantine-held.mmd)

<img src="docs/diagrams/block-states-quarantine-unheld.svg" width="480" alt="A transfer or lost local state starts a block Quarantined; a Cleaning block is quarantined after 120 s, when a socket appears (on its gate port only once it was authorized) or its counter moves, or when Kamailio's evidence is distrusted, and a Cooling block when packets arrive, its counter resets, a socket appears or Kamailio is distrusted. The caption lists the causes that hold in Available too.">

Quarantine when no relay holds the block. A block starts as Quarantined after a
transfer to this machine, or when the local state lost its record. A Cleaning
block is quarantined after 120 seconds, when a socket is found on its ports (a
block never authorized may still have one on its gate port), when its media
counter moves in the quiet window, or when Kamailio's cleaning evidence cannot
be trusted. A Cooling block is quarantined when packets arrive, its counter
resets, a socket is found on its ports, or its relay was ready to register and
has `status.kamailio.candidate` in its RelayEpoch. An Available block is
quarantined when the record names another machine, when the local state cannot
be trusted or when a witness shows a Kamailio dialog that the state does not
expect. So are Cleaning and Cooling blocks, which are also quarantined when one
claim is used by two Pods.

[Mermaid source](docs/diagrams/block-states-quarantine-unheld.mmd)

<img src="docs/diagrams/block-states-retirement.svg" width="674" alt="The spec retires a block from Available, from Cooling once it has cooled for 30 s, and from Quarantined once no relay runs for it; a block whose add finished after the spec retired it starts Retired.">

Retirement. A block the spec marks retired goes to Retired from Available, from
Cooling after it has cooled for 30 seconds, and from Quarantined once no relay
runs for it. In each case it waits while an intent for the block is open: a
state change the node has started and not finished. A block is stored as
Retired from the start in one rare case: the record took its add but the node
missed the reply, and the spec had retired the block by the time the node
completed the add.

[Mermaid source](docs/diagrams/block-states-retirement.mmd)

Each block moves on its own, and dra-voip-node takes every arrow. Each figure
shows the causes that belong to its states, and the captions name the ones that
hold in several. Only a relay on protocol 2,
started with `voip-relay run --protocol=2`, sends ConfirmStart, ReportDraining
and ReportDrainComplete. voip-controller creates its relay Pods on protocol 1
unless it runs with `--relay-protocol=2`, and the block of a protocol 1 relay
stays Starting until the relay ends. Retired is the only end state.

## Scope and assumptions

DRA VoIP hands out UDP port blocks on IPv4 addresses that are already on the
nodes. Each block in the inventory names the `localIP` that RTPengine binds to
and the `advertisedIP` that goes into SDP. The two may differ behind a 1:1 NAT
that keeps port numbers; setting up the NAT is outside the project.
[dra-voip-plan](cmd/dra-voip-plan) refuses IPv6 addresses, and dra-voip-node
skips a block whose `localIP` is on none of the node's interfaces.

Kamailio answers 400 to a request whose From or To tag is not an RFC 3261
token, or whose Call-ID holds white space, "=" or a NUL byte. A 2xx to an
INVITE that breaks the same rule gets 500.

By default, Kamailio answers 488 to a call whose offer is outside the v0.1
profile. The offer must have one IPv4 audio stream over RTP/AVP with PCMU,
PCMA or both, optionally followed by one telephone-event/8000 format for
RFC 4733 DTMF, which the relay forwards unchanged. Any other format, a
second telephone-event, one at another rate, ICE (a candidate or any
`a=ice-` attribute: a UA must have ICE off), SDES and rtcp-mux get
488. So does an offer whose SDP, Call-ID and From tag come to more than 685
bytes, or in a re-INVITE, with the To tag, to more than 676: the relay's
gate takes NG requests of up to 1117 bytes, and Kamailio's keys and flags,
`strict-source` and `port-latching` among them, and a restore's record
version take the rest. Before `strict-source` the bound was 717 bytes, and
before `port-latching` 701. A call's first 2xx gets 500 when its offer or
answer, with the Call-ID and both tags, comes to more than 684 bytes, since
a restore sends them, or its answer, Call-ID, From tag and the To tag twice
to more than 688, as the answer's own request does. The media is plain RTP,
so DTMF digits, like the audio, lack the integrity protection that
[RFC 4733 section 6](https://www.rfc-editor.org/rfc/rfc4733#section-6)
requires.

With the chart's `kamailio.srtp`, Kamailio also takes an offer over
RTP/SAVP with no DTLS fingerprint whose SDES keys are all of
AES_CM_128_HMAC_SHA1_80 with no session parameter, and the relay checks
the authentication of every SRTP packet. The NG flags it adds to every
call, RTP/AVP ones too, take 48 more bytes of the gate's 1117, so the
bounds of 685, 676, 684 and 688 bytes become 637, 628, 636 and 640.
`kamailio.fork` takes 63 more bytes off both offer bounds and off a
forked call's 688, and `kamailio.rollback` takes 5 off the re-INVITE's
676.

With `kamailio.dtls` instead, Kamailio also takes a DTLS-SRTP offer ([RFC
5763](https://www.rfc-editor.org/rfc/rfc5763)) over UDP/TLS/RTP/SAVP with
one SHA-256 fingerprint, one `a=setup` and no SDES key, and a 2xx to it
needs the same, with a setup of active or passive. The relay ends DTLS on
each side with a certificate of its own, checks each user agent's
certificate against its fingerprint, and offers the callee no SDES key. The
bounds above are then 13 bytes lower. `kamailio.rollback` has no effect
beside it: Kamailio restores the last offer and answer after a rejected
re-INVITE. Upgrade every relay to a gate that takes `SDES-off` before you
set it: an older gate refuses all calls then, RTP/AVP ones too. On the lab,
M01's call over DTLS-SRTP has passed between two pjsuas
([G4 baseline](docs/baselines/g4.md)).

The gate journals a DTLS-SRTP call as it does an RTP/AVP one. An offer, an
answer, a rollback and a delete each get a record, synced before the gate
sends them to RTPengine, and so do the offer and answer of a re-INVITE. The
record has the request ID, the Call-ID, the tags, the command and the
SHA-256 of the NG request. RTPengine's reply gets a record with the same ID,
Call-ID and tags, its result and the SHA-256 of the reply without its
cookie. The SDP is in the journal only through these hashes, so no
fingerprint or `a=setup` can be read from it. Nor does it say whether the
DTLS handshake succeeded, since the handshake does not pass the gate.
[record.go](internal/journal/record.go) lists all kinds of records.

Relay Pods and dra-voip-node use `hostNetwork: true`. Whether a NetworkPolicy
applies to such Pods
[depends on the network plugin](https://kubernetes.io/docs/concepts/services-networking/network-policies/#networkpolicy-and-hostnetwork-pods),
so the project does not rely on one.

No Service may have a block's address, or the address of `kamailio.listen`, in
`externalIPs`. Enable the API server's admission plugin
[DenyServiceExternalIPs](https://kubernetes.io/docs/reference/access-authn-authz/admission-controllers/#denyserviceexternalips),
which is off by default. It lets the `externalIPs` of existing Services stay, so
check those Services once after you enable it. No load balancer may give a
Service one of these addresses either: disable k3s's
[ServiceLB](https://docs.k3s.io/networking/networking-services#service-load-balancer)
or keep it off the nodes with blocks and Kamailio's node. Then check that no
Service's status still holds one of these addresses. Do both checks again before
a block or Kamailio gets a new address.

The chart assumes that the cluster's default Pod Security level is
`baseline` or stricter, set in the API server's admission configuration,
which a Helm chart cannot change. `kube-system`, the network plugin's
namespace, the release's namespace, Kamailio's namespace and the relay
namespaces must be exempt or labeled `privileged`. Other components may need
the same, such as NVIDIA's GPU Operator; the cluster's administrator decides
on each of their namespaces.
[hack/kind/pod-security.yaml](hack/kind/pod-security.yaml)
is the configuration of the kind cluster. Outside the relay namespaces the
chart's policies refuse a new Pod on the host network whose spec sets user
10001, the relays' user, for a container.

Each node with blocks needs the nftables table `inet dravoip`, which counts the
packets sent to each block. [hack/kind/nft.sh](hack/kind/nft.sh) creates it on
kind nodes; the Helm chart does not. These counters drop nothing. dra-voip-node
does not prepare a block whose counter it cannot read there, and the kubelet
reports the error in a `FailedPrepareDynamicResources` Event on the relay Pod.

With `witness.source` kamailio, load the access rules into the same table before
the first relay starts. They let only Kamailio's address send to a relay's gate
and only the relays' user connect to RTPengine's control port. Neither the chart
nor `nft.sh` loads them:
[docs/operations.md](docs/operations.md#the-access-rules-of-the-relays) shows
how.

Nodes, `hostNetwork` workloads and cluster administrators are trusted. Hostile
tenants are out of scope. [docs/known-issues.md](docs/known-issues.md) lists the
limits of the first release and what they mean for an administrator.

The Prometheus metrics of the components are off by default.
[docs/metrics.md](docs/metrics.md) says how to turn them on and lists each
metric with the alert or rollback signal it supports.

The Helm chart installs on Kubernetes 1.37 and later. On 1.37 the
`DRADeviceTaints` feature gate must stay on, as it is by default, because the
taints of blocks that are not free depend on it; 1.38 locks it on. The kind
tests in CI run on Kubernetes v1.38.0. [K02](docs/cases/g1.md#k02),
[K03](docs/cases/g1.md#k03) and G2's [path](docs/cases/g2.md#path) also run on
v1.37.0. The admission tests and the lab use v1.38.0.

A cluster should run Kubernetes 1.37.4 or later. Its nodes should run
containerd 2.3.9 or a later 2.3 release, or 2.4.4 or later, and runc 1.5.4 or a
later 1.5 release, or 1.6.1 or later. The release notes of
[Kubernetes](https://github.com/kubernetes/kubernetes/blob/master/CHANGELOG/CHANGELOG-1.37.md),
[containerd](https://github.com/containerd/containerd/releases) and
[runc](https://github.com/opencontainers/runc/releases) list the fixes in these
versions. The lab installs containerd 2.3.9 and runc 1.5.4 on its Kubernetes
nodes with [hack/lab/vm/install.sh](hack/lab/vm/install.sh), and the kind nodes
of the tests have containerd 2.3.4 and runc 1.4.3 from kindest/base v20260820.

## Plan

The first target is a lab on one server: IPv4 only, with Kamailio, RTPengine and
SIP user agents that record each other's audio. The media path was built first,
on fixed endpoints and without DRA, so that later failures can be compared
against a path known to work. The DRA parts came next and are on main:
dra-voip-node publishes the blocks, and each relay Pod gets a claim of its own.
The [G1 baseline](docs/baselines/g1.md) records passing runs for all 13 G1
cases. G2 covers calls through DRA-allocated relays and draining them. Faults,
such as a driver restart during calls, come in the stage after that. The first
version will not try to keep a call alive when its relay Pod is killed.

## Running the demo

`make demo` runs [hack/demo/demo.sh](hack/demo/demo.sh) with a new run directory
under `_output/demo/`. Besides kind v0.33.0, kubectl and jq, it needs what the
media test below needs. The demo builds the images it uses, except Kamailio's
and PostgreSQL's: pull the two images that the chart's
[values.yaml](deployments/helm/dra-voip/values.yaml) pins before you start, or
the demo stops and prints the `podman pull` command. It downloads Helm and what
it needs to build a kind node image for Kubernetes v1.38.0, so the first run
needs network access. The images of the DRA VoIP programs are built from HEAD,
and the demo does not start while the work tree has uncommitted changes.

The demo creates the kind cluster `dravoip-g1-demo` on podman with one block
on each of its two workers, and installs the chart, which runs Kamailio, its
PostgreSQL and the Kamailio executor on the control plane node. It asks for
three relays with `Relay` objects, and voip-controller creates their Pods. Once
relay-1 is Ready and a candidate in Kamailio, one SIP user agent calls another
through Kamailio for 20 seconds, with relay-1 as the only relay. relay-2 then
gets the other block, and relay-3 stays Pending because no block is free. A
`RelayDrain` object drains relay-1, voip-controller deletes its Pod, and relay-3
runs on the block that relay-1 held. At the end the demo checks that each side
heard the other, that the media went through relay-1's block, and that the block
was drained and not quarantined, and writes the result to `verdict.txt` in the
run directory. Each step is logged in `steps.txt` there, and
`summary/summary.txt` says what most files in `summary/` show.

At the end, even after a failure, the demo deletes the cluster with its local
registry and podman network. With `DEMO_KEEP=1` they stay: use
`kubectl --kubeconfig RUN_DIR/cluster/kubeconfig` to look at the cluster, and
`hack/kind/cluster.sh delete dravoip-g1-demo RUN_DIR/cluster` to delete it.
The run directory and the images the demo built are kept.

`make demo-handover` runs [hack/demo/handover.sh](hack/demo/handover.sh), which
sets up the cluster `dravoip-g1-handover` as the demo does, but without Kamailio
in it: g0run places the media test's calls. relay-a in `voip-ns1` holds the
first worker's block, and relay-b in `voip-ns2`, which only that worker may run,
waits Pending for it. During a call through relay-a, the script deletes the
worker's dra-voip-node Pod. The call must keep its media both ways, and relay-a
its epoch, its processes and its gate socket. Then relay-a is deleted, relay-b
gets the block, and a second call goes through relay-b. `timeline.tsv` in the
run directory gives the time of each step and the clock it was read from.
nightly-kind.yml runs this script every night.

`make demo-sharedip` runs [hack/demo/sharedip.sh](hack/demo/sharedip.sh), which
sets up the cluster `dravoip-g1-sharedip` as `make demo-handover` does, with two
blocks on each worker. relay-a in `voip-ns1` and relay-b in `voip-ns2` may run
only on the first worker, and DRA gives each of them one of its blocks, so both
relays listen on the worker's one IPv4 address. Two calls then run at the same
time, one through each relay. Each side must hear its peer and neither tone of
the other call. A capture in the worker must show no packet of either call on
the other relay's ports, and each relay may hold sockets only on its own block's
ports. The capture runs through `podman unshare`, so the script needs podman.
nightly-kind.yml runs this script too.

voip-relay starts RTPengine in two ways. With `--demo-media`, which only `make
demo-handover`, `make demo-sharedip` and test clusters use, it starts RTPengine
without ConfirmStart. With `--protocol=2`, which the chart value
`relay.protocol=2` sets, it sends ConfirmStart first and starts RTPengine once
dra-voip-node answers OK; this needs the witness source `kamailio`. With that
source, the chart's default, the chart runs Kamailio, its PostgreSQL and the
Kamailio executor, which writes the witnesses, in one Pod on a control plane
node, and gives voip-controller `--control-term`; it needs `kamailio.listen` and
`kamailio.uaList`. The two demos with `--demo-media` install the chart with
`witness.source=none`, whose witnesses cover no Kamailio dialogs. The chart's
RBAC rules let dra-voip-node write the ResourceSlices of any node; its admission
policies limit it to the `dra.voip` slices of its own node. Every DeviceClass
other than `dra.voip` needs a selector that starts with `device.driver ==` and
the quoted name of another driver and adds only `&&` terms. Such a selector has
no `//`, backslash or triple quote, not even inside a string, no `?` outside
parentheses, and no parentheses more than four deep. While the policy and its
binding exist, they check a class when it is written. Before `helm upgrade`
changes anything, and before `helm install` creates anything but the chart's
CRDs, both commands check the classes that exist; a client-side dry run, which
is what `helm template` does by default, checks none. Classes listed in the
value `uncheckedDeviceClasses` are not checked, so list only classes that select
no `dra.voip` device.

## Running the media test

Build the pjsua, RTPengine and nft-helper images with
`hack/build-images.sh pjsua rtpengine nft-helper`, then run `make smoke-g0a`.
It runs `g0run m01` first. That makes the call, then checks the packet capture
and that each side recorded the other's tone. Then it runs `g0run portblock`,
the same call with one side's media to the relay dropped 8 seconds after the
call connects. The target fails if either run fails. The test needs rootless
podman and tcpdump on the host, and it does not start unless more than 4 GiB
of memory is available. It builds and pulls no images. For a missing pjsua,
RTPengine or Kamailio image, it names the command to run.

The test keeps each run in a directory under `_output/g0a/`. To list the NG
requests that Kamailio sent to the relays in a run, with the size of each in
bytes, run `go run ./test/media/cmd/g0run ng-sizes -dir DIR` on that directory.
It reads only the run's `capture` directory and prints JSON. If tcpdump
reported dropped packets or the capture is incomplete, it prints an error
instead. With libpcap 1.11.1 or later, tcpdump's count of packets dropped by
the interface also includes drops for other reasons, so the command can
refuse a complete capture.

## Related projects

This design drew on [gke-labs/dravip](https://github.com/gke-labs/dravip), a
DRA driver that manages floating IP addresses for live Pod migration.
[KubeVoIP](https://github.com/kubevoip/kubevoip) is a Kubernetes operator for
SIP platforms that runs Kamailio gateways and RTPengine media relays.

## License

DRA VoIP is licensed under the [Apache License 2.0](LICENSE).
