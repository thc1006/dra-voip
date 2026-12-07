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

There is no DRA code yet. The repository holds a [media test](test/media)
without DRA: a call between two SIP user agents (pjsua) through Kamailio and
RTPengine, in rootless podman containers. `make smoke-g0a` makes that call, then
checks the packet capture and that each side recorded the other's tone. Every
case in the [acceptance table](docs/acceptance.md) is still pending, and
[#36](https://github.com/thc1006/dra-voip/issues/36) tracks the media baseline.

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

To drain a relay, Kamailio stops sending it new calls. The Pod is deleted after
its last call ends, and the block can be reused once cleanup is confirmed.

## Plan

The first target is a lab on one server: IPv4 only, with Kamailio, RTPengine and
SIP user agents that record each other's audio. The media path comes first, on
fixed endpoints and without DRA, so that later failures can be compared against
a path known to work. Then come the DRA parts: the DRA driver publishes the
blocks, and each relay Pod gets a claim of its own. With two blocks and three
relays, two should run and one should stay Pending. Calls then go through
DRA-allocated relays, and the same stage covers draining them; faults, such as a
driver restart during calls, come in the stage after that. The first version
will not try to keep a call alive when its relay Pod is killed.

## Running the media test

Build the pjsua and RTPengine images with
`hack/build-images.sh pjsua rtpengine`, then run `make smoke-g0a`, which builds
and runs `g0run m01`. The test needs rootless podman and tcpdump on the host, and it does
not start unless more than 4 GiB of memory is available. It builds and pulls
nothing. For any missing image, including the pinned Kamailio image, it names
the command to run.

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
