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

To drain a relay, Kamailio stops sending it new calls. The Pod is deleted after
its last call ends, and the block can be reused once cleanup is confirmed.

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

`make demo` runs [hack/demo/demo.sh](hack/demo/demo.sh) with a new run
directory under `_output/demo/`. Besides kind v0.33.0, kubectl and jq, it
needs what the media test below needs. The demo builds the images it uses,
except Kamailio's: pull the pinned Kamailio image before you start, or the
demo stops and prints the `podman pull` command. It downloads Helm and what it
needs to build a kind node image for Kubernetes v1.37.4, so the first run needs
network access. The images of the DRA VoIP programs are built from HEAD, and
the demo does not start while the work tree has uncommitted changes.

The demo creates the kind cluster `dravoip-g1-demo` on podman with one block
on each of its two workers, and installs the chart. It lists three relays
in the `voip-relays` ConfigMaps, and voip-controller creates their Pods:
relay-1 and relay-2 get the two blocks, and relay-3 stays Pending because no
block is free. The demo places the media test's call through
relay-1 with g0run. It then deletes relay-1 and waits until relay-3 runs on
the block that relay-1 held. Each step is logged in `steps.txt` in the run
directory, and `summary/summary.txt` says what the other files in `summary/`
show.

At the end, even after a failure, the demo deletes the cluster with its local
registry and podman network. With `DEMO_KEEP=1` they stay: use
`kubectl --kubeconfig RUN_DIR/cluster/kubeconfig` to look at the cluster, and
`hack/kind/cluster.sh delete dravoip-g1-demo RUN_DIR/cluster` to delete it.
The run directory and the images the demo built are kept.

Only the demo has voip-relay start RTPengine, with its `--demo-media` flag.
Outside the demo, voip-relay does not start RTPengine yet. The chart's default
witness source, `kamailio`, is not implemented, and voip-controller exits at
start with it. The demo installs the chart with `witness.source=none`, whose
witnesses cover no Kamailio dialogs. The chart installs only some of its
admission policies yet. Its RBAC rules let dra-voip-node write the
ResourceSlices of any node; the policies limit its `dra.voip` slices to those
of its own node, but not the slices of other drivers.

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
