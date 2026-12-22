# Known issues

These are limits of DRA VoIP that the design accepts for the first release, and what
each means for an administrator. Bugs are tracked as GitHub issues instead. The list
follows the code on main at
`5ef16407fdb54198c00f849e539761a01baf919d2ddd22641b4c36f680e4aa2b`.

## Kubernetes 1.38 or later

The chart's `kubeVersion` is `>= 1.38.0-0`
([Chart.yaml](../deployments/helm/dra-voip/Chart.yaml)), so Helm refuses to install it on
an older cluster. The kind tests in CI run Kubernetes v1.38.0.

## A call ends with its relay

Nothing takes over a call when its relay Pod ends or its node fails. RTPengine's call
state is not copied anywhere, so no other relay can carry the call on
([ARCHITECTURE.md](../ARCHITECTURE.md), "Not in this design"). For node maintenance, a
[RelayDrain request](operations.md#maintenance-of-a-node-with-relays) lets the calls end
before the relays go, with `relay.protocol` 2 and `relay.image` set. A relay of protocol 1
starts no RTPengine unless `relay.demoMedia` is set and is never registered with Kamailio,
so Kamailio sends it no calls.

## Kamailio's dialogs live in one Pod's emptyDir

With `witness.source` kamailio, the chart's default, Kamailio, its PostgreSQL and the
executor run in one Pod of a Deployment with `replicas: 1` and the `Recreate` strategy.
PostgreSQL keeps its data, Kamailio's dialogs among them, in an `emptyDir`
([kamailio.yaml](../deployments/helm/dra-voip/templates/kamailio.yaml)). The dialogs
survive a restart of Kamailio's container, but not a new Pod: a node failure, an
eviction, or an upgrade that changes the Pod's template. While no such Pod runs, no new
call can start. What a new Pod does to the calls in progress has not been tested.

## Media is plain RTP

Kamailio answers 488 to an offer with SDES, ICE or rtcp-mux, and the relays carry RTP/AVP
only ([README.md](../README.md#scope-and-assumptions)). An offer must carry one IPv4 audio
stream with PCMU, PCMA or both, and at most one telephone-event format for DTMF; any other
format gets 488 too. Audio and DTMF digits cross the network without encryption or
integrity protection, so the media network has to be one the administrator trusts.

## No NAT traversal

A block has a `localIP` and the `advertisedIP` that goes into SDP. They may differ only
behind a 1:1 NAT that keeps port numbers, which the administrator sets up. Offers with
ICE get 488 ([README.md](../README.md#scope-and-assumptions)). The chart's Kamailio does
not handle user agents behind NAT either: [g2.cfg](../config/kamailio/g2.cfg) does so only
with `WITH_NAT_ALIAS`, which the chart does not define and has no value for.

## No call quality figures

dra-voip-node and voip-controller export the metrics in [metrics.md](metrics.md) once
`node.metricsPort` and `controller.metricsPort` are set. They cover blocks and relays,
not calls. No metric reports loss, jitter or a MOS for a call. RTPengine logs each call's
packet counts when the call ends, to the relay container's log; anything more has to come
from the endpoints.

## RTPengine forwards in user space

voip-relay starts RTPengine with `--table=-1` ([demo.go](../internal/relay/demo.go),
`rtpengineArgs`), so RTPengine handles every packet in user space. Its kernel forwarding
would also need RTPengine's kernel module on the node, and a relay Pod's containers may
not add capabilities
([vap-relay-pods.yaml](../deployments/helm/dra-voip/templates/vap-relay-pods.yaml)). No
measurement in this repository gives a node's call capacity yet.

## A quarantined block does not come back

DRA VoIP never puts a block that dra-voip-node quarantines back in service; an
administrator can only retire it, as [Retiring a block](operations.md#retiring-a-block)
says. Each quarantine costs the node a block for good.

## The SIP proxy is not an edge proxy

[g2.cfg](../config/kamailio/g2.cfg) is the Kamailio configuration that records which
relays a call uses. It takes SIP only over UDP, and a new call only from the addresses in
`kamailio.uaList`. It loads no flood protection, rate limit or TLS module. It does not
stand in for a session border controller: put one in front of it when calls come from
outside the cluster.

## dra-voip-node has no liveness probe

dra-voip-node has a readiness probe but no liveness or startup probe
([daemonset.yaml](../deployments/helm/dra-voip/templates/daemonset.yaml)). A restart would
cut a long start-up check short, or end the node's authority over its blocks during a
network partition. So the kubelet does not restart a dra-voip-node that hangs; its Pod
only turns not ready. Alert on a dra-voip-node Pod that stays not ready, and look at its
log before you delete it.

## Namespaces exempt from Pod Security

dra-voip-node runs as root with `hostNetwork`, `hostPID`, host paths, eight added
capabilities and AppArmor `Unconfined`. Relay Pods and the Kamailio Pod use `hostNetwork`,
and the Kamailio Pod a host path. None of them passes the `baseline` Pod Security
Standard. The chart's namespace, Kamailio's namespace and each namespace in
`managedNamespaces` must be exempt from Pod Security Admission or labeled `privileged`
before the install; [the kind setup](../hack/kind/pod-security.yaml) shows the exemption.
Only an administrator can change those namespaces' `pod-security.kubernetes.io` labels
afterwards
([vap-namespaces.yaml](../deployments/helm/dra-voip/templates/vap-namespaces.yaml)).

## CNTi has not been run

The [CNTi test suite](https://github.com/lfn-cnti/testsuite) has not been run on this
chart. Its certification asks for 15 of its 19 Essential tests to pass, and the chart
conflicts with at least eight of them: `non_root_containers` (dra-voip-node, Kamailio and
the executor run as root), `hostpath_mounts` (dra-voip-node and the executor), `liveness`
(dra-voip-node and voip-controller have none), `readiness` (voip-controller has none),
`cpu_limits` and `memory_limits` (the Kamailio Pod's containers set no limits),
`specialized_init_system` (each container runs its program as PID 1), and
`hardcoded_ip_addresses_in_k8s_runtime_configuration` (`kamailio.listen` and
`kamailio.uaList` hold IPv4 addresses).

## Vulnerabilities in the images

A release publishes four images: dra-voip-node, voip-controller, voip-relay and
voip-kamailio-executor. The release workflow scans them with Trivy before it pushes them,
and stops on a HIGH or CRITICAL vulnerability that has a fixed version, unless
`.trivyignore.yaml` accepts it. Trivy 0.77.0, with its database of 2026-12-22, found none
in them, of any severity.

The other images under `images/` install their Debian 13 packages from a pinned snapshot,
and no release publishes them. pjsua, sipp and nft-helper are test-only: tests run them,
the demo also runs pjsua, and no chart value points at them. The RTPengine image is not
published either; an administrator who builds it for `relay.rtpengineImage` takes on its
findings. Trivy reports vulnerabilities in the Debian packages of all four, and none had a
fixed version in Debian with its database of 2026-12-22. The images use the Debian
snapshot of 2026-11-30 and the Debian security snapshot of 2026-12-21, and a later fix
reaches them only when those snapshots move. Trivy does not see the programs that pjsua,
sipp and RTPengine build from source. Each release attaches Trivy's full report of all
eight images as `image-vulnerabilities.json`.

The chart's default Kamailio and PostgreSQL images, `images.kamailio` and
`images.postgres`, are not built here. This repository does not scan them, and an
administrator who keeps the defaults takes on their findings.
