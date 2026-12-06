# DRA VoIP

Kubernetes Dynamic Resource Allocation for VoIP RTP endpoints.

[繁體中文](README.zh-TW.md)

DRA VoIP is a design in which each RTP relay in a Kubernetes cluster gets a
fixed IP address and UDP port block from
[Dynamic Resource Allocation](https://kubernetes.io/docs/concepts/resource-management/dynamic-resource-allocation/)
(DRA). The relays are [RTPengine](https://github.com/sipwise/rtpengine)
instances, and the SIP proxy [Kamailio](https://github.com/kamailio/kamailio)
controls them. In telecom, DRA often means the Diameter Routing Agent. Here it
means the Kubernetes feature.

There is no DRA code yet. The repository includes the CI setup and the
acceptance status table in [`docs/acceptance.md`](docs/acceptance.md).
[`test/media`](test/media) holds the code for the first media test, a call
between two pjsua user agents through Kamailio and RTPengine in rootless podman
containers. `make smoke-g0a` runs that call and checks the packet capture and
the recorded audio. There are also Containerfiles for pjsua, SIPp, RTPengine
and nftables helper images.

The test needs rootless podman and tcpdump on the host, and it stops unless
more than 4 GiB of memory is available. `SMOKE_MIN_AVAILABLE_GIB` or
`DRAVOIP_MIN_AVAILABLE_GIB` sets another number of GiB. It does not build or
pull images. It uses a pinned Kamailio image and the pjsua and RTPengine
images that `hack/build-images.sh pjsua rtpengine` builds, and when one is
missing it prints the command that provides it.

## Design

A media relay writes its IP address and ports into the SDP of a call, and the
two sides of the call send RTP there. A call in progress therefore depends on
that address and those ports staying the same. Kamailio also has to send every
control command for a call to the relay that handles it.

In this design, an endpoint block holds the IP address RTPengine binds to on one
node, the IP address written into SDP, a UDP port range for media and one UDP
port for RTPengine's NG control protocol. The blocks are published as devices in
ResourceSlices, and each relay Pod claims one. Kubernetes picks a free block and
runs the Pod on that block's node. If no block is free, the Pod waits in
Pending. On the node, a DRA driver passes the block to RTPengine as its
configuration. A running relay keeps its block, so adding a relay does not move
an existing block.

To take a relay out of service, Kamailio stops sending it new calls. The Pod is
deleted after its last call ends, and the block can be reused once cleanup is
confirmed.

## Plan

The first target is a lab on one server: IPv4 only, with Kamailio, RTPengine and
two SIP user agents that record each other's audio. The media path comes first,
on fixed endpoints and without DRA, so that later failures can be compared
against a path known to work. Then come the DRA parts: publishing the blocks,
the node driver and one claim per relay. With two blocks and three relays, two
should run and one should stay Pending. Calls then go through DRA-allocated
relays, and the stage after that handles driver restarts and planned drain
while calls are up. The first version will not try to keep a call alive when
its relay Pod is killed.

## Related projects

This design drew on [gke-labs/dravip](https://github.com/gke-labs/dravip), a
DRA driver that manages floating IP addresses for live Pod migration.
[KubeVoIP](https://github.com/kubevoip/kubevoip) is a Kubernetes operator for
SIP platforms that runs Kamailio gateways and RTPengine media relays.

## License

DRA VoIP is licensed under the [Apache License 2.0](LICENSE).
