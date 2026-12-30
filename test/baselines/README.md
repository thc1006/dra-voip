# Comparison baselines

G3 compares this project's relays with three other ways to run them. B01 and B02 measure
what happens when one more relay of capacity is added; B03 runs KubeVoIP's relays on the
same host as ours. Their verdicts go to [docs/acceptance.md](../../docs/acceptance.md).
The manifests live in [deployments/baselines](../../deployments/baselines).

## The workload

Unless its section says otherwise, a baseline carries the same call as the DRA path: the
G0a call of `g0run m01 -network`, the one that `call` of `hack/demo/demo.sh` places. ua-a calls
ua-b through our Kamailio for 20 seconds in PCMU at 8 kHz, each UA plays its own test tone, and g0run
checks the packet capture and that each UA recorded the other's tone. The relay runs
outside g0run, so only the relay changes between the DRA path and a baseline: where it
runs, how it got its ports and which address and ports the UAs send media to. Each relay
gets one block of 256 media ports, the size of the demo's blocks.

## B01: blocks from an ordinary controller

What runs: the chart with dra-voip-node and voip-relay built for the baseline authority.
The relays keep the gate, the epoch and the drain barrier, and dra-voip-node keeps its
socket scan and pidfd tracking; only the block comes from an ordinary controller instead
of a ResourceClaim. The relay's Pod names its block and a grant, and waits at a scheduling
gate until dra-voip-node has granted the block. Baseline blocks carry `authority: baseline`.
The lab is reverted to its base snapshot before each group's run, so the groups never share a
block. In one attempt, both draw the same ports from the same seed. The two groups run in AB
and BA pairs.

Calls: one scripted call that runs on while the relay is added, and scripted probe calls of
2 seconds beside it, over our Kamailio.

Measured, from the moment the test asks for one more relay: when the request is accepted,
when the block is given (the DRA group's claim allocation, the controller's assignment in
B01), when the Pod is Ready, whether probe calls keep connecting meanwhile, and when the
new relay carries its first call with media in both directions.

In the lab, `hack/lab/g2stage.sh -baseline` builds the images and the G3 runner's case B01
runs both groups. [docs/cases/g3.md](../../docs/cases/g3.md) describes the runs. On kind there
is no driver.

## B02: KubeVoIP replica change

What runs: KubeVoIP v0.6.8 the way its README installs it, the chart 0.6.8 with its
operator image, in its own namespace. One `MediaRelay` in `Service` mode with two
replicas of 256 ports, 22000 to 22511, which no DRA or B01 block uses. Each replica has
a `LoadBalancer` Service, whose address MetalLB gives from the kind network. KubeVoIP's
own RTPengine image runs each replica; it listens for NG on 0.0.0.0:2223 in its Pod and
advertises its Service's address in its SDP. A `MediaRelay` range stays under
KubeVoIP's limit of 2,000 ports, so at most seven replicas of this size.

Calls: on kind, the workload through replica 0, with our Kamailio sending NG to its
Service address on port 2223 and the UAs sending media to that address on the
replica's ports. In the lab, KubeVoIP's own gateway and PostgreSQL carry the calls too,
between UAs registered as its SIP users.

On kind each replica has 8 ports, not 256: KubeVoIP gives every media port a port of the
replica's Service, and kube-proxy on rootless kind fails to sync a Service of 257 ports,
and sometimes two Services of 17. The kind call passes when g0run wrote `run.json` and
its `smoke.txt` has the run and both tones ok and no failed check but the two rtp legs
of one UA. g0run exits with 1 for those legs, which run through the node's address: the
replica's first packets to a UA leave the Pod as a new flow, which the node masquerades.
A call whose evidence is missing, cut or cannot be used is void, unless another check
shows that it failed.

Measured: as in B01, with one more replica as the request, in two ways: the range
widened by 256 ports, so the old replicas keep their ports, and the replicas raised
alone, so KubeVoIP splits the same range again. The test records each replica's range,
Service and Pod before and after, and the media of a call placed before the change.

## B03: KubeVoIP beside the DRA path on the same workers

What runs: the DRA demo cluster with KubeVoIP's relays of B02 on the same workers, once
in KubeVoIP's `Service` mode and once in its `HostNetwork` mode. In `Service` mode a
relay listens in its own Pod network namespace. In `HostNetwork` mode it listens on the
node, and a second KubeVoIP relay there asks for host port 2223 again.

Calls: the workload through a DRA relay and through KubeVoIP's, each while the other
system adds and removes a relay on the same worker.

Measured: the sockets each relay holds on the host, the scheduling events of a second
`HostNetwork` relay on one node, the network path of each side (Service and kube-proxy,
or the host network), the RTPengine and Kamailio versions and options of each side,
and each call's oracle result and media gaps.
