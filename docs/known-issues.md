# Known issues

These are limits of DRA VoIP that the design accepts for the first release, and what
each means for an administrator. Bugs are tracked as GitHub issues instead. The list
follows the code on main at
`803d8bf9ff343e7eac38cb552a5c07f06446536f8a6b1dedad7f376ea7c6979e`.

## Kubernetes 1.37 or later

The chart's `kubeVersion` is `>= 1.37.0-0`
([Chart.yaml](../deployments/helm/dra-voip/Chart.yaml)), so Helm refuses to install it on
an older cluster. On 1.37 the `DRADeviceTaints` feature gate must stay on, as it is by
default ([README.md](../README.md#scope-and-assumptions)). The kind tests in CI run
Kubernetes v1.38.0, and three of them, [K02](cases/g1.md#k02), [K03](cases/g1.md#k03)
and G2's [path](cases/g2.md#path), also run on v1.37.0.

## A call ends with its relay

Nothing takes over a call when its relay Pod ends or its node fails. RTPengine's call
state is not copied anywhere, so no other relay can carry the call on
([ARCHITECTURE.md](../ARCHITECTURE.md), "Not in this design"). For node maintenance, a
[RelayDrain request](operations.md#maintenance-of-a-node-with-relays) lets the calls end
before the relays go, with `relay.protocol` 2 and `relay.image` set. A relay of protocol 1
starts no RTPengine unless `relay.demoMedia` is set and is never registered with Kamailio,
so Kamailio sends it no calls.

Keep relays off spot and preemptible nodes. The provider takes such a node back at a time of
its own choice and with short notice, and the calls on it end.

## A call lasts at most four hours

Four hours (14,400 seconds) after a call's ACK, Kamailio sends a BYE to each side.
Re-INVITEs and session refreshes do not extend this. The chart's
`kamailio.callLimitSeconds` makes the limit shorter, not longer. A call whose dialog is
lost with the Kamailio Pod gets no such BYE.

## An answer after 408 is dropped

A callee can answer after Kamailio has already answered the caller's first INVITE with 408
(Request Timeout). Kamailio then drops the callee's 2xx, and the caller never gets it. By
the time the 2xx arrives, Kamailio has already queued the delete of the call's session on
the relay. Dropping the 2xx departs from
[RFC 3261 section 16.7](https://www.rfc-editor.org/rfc/rfc3261#section-16.7), which has a
proxy forward such a 2xx.

## A retry after 401, 407 or 422 needs another relay

When a callee answers an INVITE with 401, 407 or 422, Kamailio deletes the call's session on the
relay, as after any other failure. The caller then sends the INVITE again, with credentials
([RFC 3261 section 8.1.3.5](https://www.rfc-editor.org/rfc/rfc3261#section-8.1.3.5)) or, after
422, with a longer session interval
([RFC 4028 section 7.3](https://www.rfc-editor.org/rfc/rfc4028#section-7.3)). It usually keeps the
Call-ID. A relay takes no offer for a Call-ID after its delete, so the new INVITE goes to another
relay. With one relay it gets 503. With two, a second such answer, as for a stale nonce, leads to
503.

## A re-INVITE cannot move the media

A re-INVITE must keep the media address and port that its side used before, and the
transport of the call, such as RTP/AVP. Its list of formats must be the one in that side's
last SDP or in the answer to it. With `kamailio.codecChange`, off by default, it may be any
list that Kamailio takes in the offer of a new call. Kamailio answers 488 to a re-INVITE that
breaks one of these rules, and accepts a hold to the address 0.0.0.0.
The 2xx to a re-INVITE must keep its side's port too, and its address or 0.0.0.0. One that
moves the media, which RFC 3264 allows, ends the call.

## A full journal drains the relay

A relay records the requests of its calls in a journal of 64 MiB, allocated when the relay
starts. An answered call takes 1,832 bytes of it, and each re-INVITE that is answered 864
more, when the Call-ID and the tags have 32 characters each. That is room for about 36,600
answered calls in the relay's life, or about 24,900 with one re-INVITE each. A call that is
not answered takes less. Longer Call-IDs or tags, and failed re-INVITEs, take more. While a
call is up, each of its answered re-INVITEs takes 5,040 bytes; all but the 864 are free
again when the call ends. These sizes come from a test of the gate, not from real traffic.

To estimate how many days a relay lasts, divide 67,108,864 by the bytes that its own calls
take in a day: 1,832 for each answered call and 864 for each answered re-INVITE. With 10,000
answered calls a day on one relay, one re-INVITE in each, and a Call-ID and tags of 32
characters, that is about two and a half days. The journal is full somewhat sooner than
that, since the calls that are up hold more: 6,368 bytes each, and 5,040 for each of their
re-INVITEs.

When a new call no longer fits, the relay stops taking calls and drains. voip-controller
starts no other relay in its place: create a `Relay` object with a new name. New calls get
503 while no other relay can take them. A re-INVITE that finds no room left can fail:
Kamailio answers 500, and the call keeps the media it had, so a call on hold stays on hold.
Under [RFC 5057](https://www.rfc-editor.org/rfc/rfc5057) such a 500 affects only that
request; the user agent may try again later or end the call.

The journal stays in `/var/lib/dra-voip/journal` on the relay's node after the relay ends.
dra-voip-node removes it once the relay's block is granted again, so each block takes at
most 64 MiB of that disk between relays and 128 MiB for a moment after a grant. The last
journal of a block that is not granted again, such as a quarantined one, stays. So does
a journal whose claim is not in `state.db`, as after a new `state.db`, until you delete it.
A block quarantined before dra-voip-node starts to remove the earlier journal keeps both.

## One Kamailio carries at most 12,000 calls

The executor reads all of Kamailio's dialogs at once, with `dlg.list`, and takes at most
12,000 of them ([witness_linux.go](../internal/executor/witness_linux.go), `maxDialogs`).
Kamailio does not refuse calls above that. While there are more, the executor gives
dra-voip-node no witness and no evidence, and records a Warning Event about its Pod with the
reason `TooManyDialogs`: no new relay can start, and a block in Cleaning goes to
Quarantined after 120 seconds. `dra-voip-plan end-calls` then does not end the calls that
are up.

The figures below come from a Kamailio 6.1.6 in a container on a virtual machine, with the
chart's `g2.cfg` and `-m 512`, real calls whose SDP had 382 bytes on each side, and the
executor's own code. With 6,400 calls, new calls were answered as fast during the reads as
without them.

| | 6,400 calls | 12,000 calls |
|---|---|---|
| One read by the executor, median and longest of 20 | 465 ms, 512 ms | 859 ms, 1,073 ms |
| Size of the `dlg.list` reply | 13.6 MB | 25.5 MB |
| Most memory of Kamailio's container, during a read | 593 MB | 979 MB |

The chart requests 128 MiB for that container and sets no limit. A read with 1,000 calls
already took it to 116 MB. For more calls than that, raise
`kamailio.resources.kamailio.requests.memory` to what the table shows: on a node short of
memory, the kubelet evicts first the Pods that use more than they request. The executor's
container, for which the chart requests 64 MiB, needs more too: the test process that ran its
code took up to 198 MB with 6,400 calls and 311 MB with 12,000.

## Kamailio's dialogs live in one Pod's emptyDir

With `witness.source` kamailio, the chart's default, Kamailio, its PostgreSQL and the
executor run in one Pod of a Deployment with `replicas: 1` and the `Recreate` strategy.
PostgreSQL keeps its data, Kamailio's dialogs among them, in an `emptyDir`
([kamailio.yaml](../deployments/helm/dra-voip/templates/kamailio.yaml)). The dialogs
survive a restart of Kamailio's container, but not a new Pod: a node failure, an
eviction, or an upgrade that changes the Pod's template. While no such Pod runs, no new
call can start.

On kind, `test/e2e/g2/newpod.sh` replaced the Pod while one call was answered and another
was ringing, both on one relay on another node: once with a `helm upgrade`, and once by
stopping the Pod's node until the Pod was evicted and then starting the node again. In both
runs:

- The answered call kept its audio until it hung up. Its BYE, sent once the ControlTerm's
  admission was `Open` again, reached the other side and got its 200. The relay got no
  delete, and closed the call by its own timeout about 60 seconds after the BYE.
- The ringing call could not be answered: the caller never got the 200 OK, and the callee's
  BYE got 408. The relay got no delete for this call either. It closed the call one hour
  after the last RTP packet from the callee, which had sent audio since its 200 OK. That was
  62 minutes after the offer with the upgrade and 68 minutes with the stopped node. An hour
  is RTPengine's default for a call whose answer it never got (`--offer-timeout`), and the
  relay does not set another time.
- A drain of the relay that began as the callee stopped sending ended an hour later, once
  the relay had closed the call. The RelayEpoch was then `Ended`, and the block went through
  `Cleaning` to `Quarantined`, with reason `KamailioDistrusted`. This happens to the block
  of every relay that was registered before
  [Kamailio started again](operations.md#replacing-blocks-after-a-restart-of-kamailio) and
  ends after that, and
  [a quarantined block does not come back](#a-quarantined-block-does-not-come-back).

With the upgrade, the first new call was answered 12 seconds after the old Pod was gone.
With the stopped node, it was answered 6 minutes 17 seconds after the node stopped; the
node was started again once the Pod was evicted, after 5 minutes 52 seconds.

## A Kamailio restart cuts off a re-INVITE

When Kamailio's container restarts between a re-INVITE and its final reply, the side that sent
the re-INVITE never gets that reply. If the other side rejected it, the relay goes back to the
call's last exchange, except on a 408 or 481, which leaves the new offer there. If the other
side accepted it, Kamailio drops the 200 OK, and the relay keeps the new offer without its
answer until the call's next re-INVITE or its end. The relay also keeps the new offer when
Kamailio is away for longer than the other side repeats its rejection, 32 seconds at most.

## A Kamailio restart ends the ringing calls

A call that rings while Kamailio's container restarts cannot be answered. Kamailio stores a
dialog in PostgreSQL once the call is answered. Of a ringing call the new process knows
nothing, so it drops the callee's 200 OK ([M07](cases/g3.md#m07)). The relay gets no delete
for the call and can keep its session and ports. New calls get 503 until the executor has
opened Kamailio again.

## New calls can fail for a minute after the API server is back

If Kamailio's container restarts while the API server is down, new calls get 503 until the
executor has reached the API server again and has opened Kamailio ([M07](cases/g3.md#m07)).
The executor uses the API server's Service address, and kube-proxy on Kamailio's node can take
about a minute to put the API server back behind it. In six lab runs the API server was down
for 27 seconds. The first new call completed 59 and 61 seconds after its start in two of them,
and after 12 to 17 seconds in the other four. In the two slow runs kube-proxy's watch of
EndpointSlices had ended with `too old resource version`, and client-go, whose wait between
retries had grown during the outage, listed them again about 50 seconds later. After a longer
outage the delay can be longer: that wait can grow to almost 60 seconds, and it can come
twice, before kube-proxy reconnects and before it lists again.

## Kamailio has no liveness probe

Kamailio's container has a readiness probe but no liveness probe
([kamailio.yaml](../deployments/helm/dra-voip/templates/kamailio.yaml)), so the kubelet
restarts it only when Kamailio exits. A probe that failed by mistake would end the ringing
calls, and each relay registered before the restart would
[lose its block](operations.md#replacing-blocks-after-a-restart-of-kamailio) when it ends.

The container of a Kamailio that hangs turns not Ready about a minute after the last call of
the executor that it answered. When only the SIP workers hang, it may stay Ready, and nothing
in this release shows it. Whether to restart Kamailio is then the administrator's decision.

## A relay that does not answer can delay other calls

When voip-kamailio-executor enables a relay, Kamailio pings the relay first. If the relay
does not answer, an offer for a call on another set waits until the ping has failed; in the
runs of `TestSequenceRPCDelay` in `test/media/kamailiocfg` on 6.1.6 it waited 1.9 to 4.9 s
([its runs](baselines/g3.md#x03s-handover-sequences)). After the executor has Kamailio reload
its sets, Kamailio pings the enabled relays one by one, so the waits for several relays that
do not answer add up, as the upstream issue reports; no test here measures that. This is
[kamailio/kamailio#5237](https://github.com/kamailio/kamailio/issues/5237) in Kamailio 6.1.6,
the version in the chart's default image. Kamailio's master has a commit,
[458445f4b514](https://github.com/kamailio/kamailio/commit/458445f4b514189d13f8f0cb7f515c8379cd68a8),
that releases the lock such an offer waits for before the ping of an enable. 6.1.6 does not
have that commit, and no test here has run a Kamailio build with it.

## Media is plain RTP by default

Kamailio answers 488 to an offer with ICE or rtcp-mux
([README.md](../README.md#scope-and-assumptions)). An offer must carry one IPv4 audio
stream with PCMU, PCMA or both, and at most one telephone-event format for DTMF; any other
format gets 488 too. Over RTP/AVP, audio and DTMF digits cross the network without
encryption or integrity protection, so the media network has to be one the administrator
trusts. Kamailio answers 488 to SDES as well, unless `kamailio.srtp` is set: then it also
takes an RTP/SAVP offer with one or more SDES keys, all of AES_CM_128_HMAC_SHA1_80 with
no session parameter, and no DTLS fingerprint, and the relay checks the authentication of
every SRTP packet ([g2.cfg](../config/kamailio/g2.cfg), `WITH_SRTP`). The relay passes a
replayed SRTP packet on, so the user agent that gets it has to refuse it ([F05](cases/g4.md#f05)).
Each key has to be one RTPengine takes: 40 base64 characters, then a lifetime, an MKI of up to 128
bytes, both or neither. The 2xx to such an offer needs such a key too, over RTP/SAVP and in its
only media section: without one the call is not set up, and a re-INVITE's 2xx without one ends it.
Kamailio takes SIP only over UDP, so the keys cross the network in clear: whoever can read the SIP
traffic and capture the media can decrypt it. With `kamailio.dtls` in place of `kamailio.srtp` it
takes DTLS-SRTP offers over UDP/TLS/RTP/SAVP, whose fingerprints cross the network the same way:
whoever can change the SIP traffic can put themselves in between. With either setting or none, a
2xx needs the transport of its offer and one media section, for one port: with another transport,
or more sections or ports, the call is not set up, and a re-INVITE's 2xx ends it.

## SIP that Kamailio does not take

- An INVITE or a re-INVITE without an SDP offer gets 488.
- An UPDATE within a call gets 488. With `kamailio.updateRefresh`, off by default, Kamailio
  relays one without a body, as a session refresh can be; one with SDP still gets 488.
- INFO, REFER, PRACK and any other request within a call, apart from ACK, BYE, CANCEL, INVITE
  and UPDATE, get 503, so DTMF over SIP INFO and a transfer with REFER do not work.
- Early media is not supported. Kamailio removes the SDP of a provisional reply, and drops a
  reliable one ([RFC 3262](https://www.rfc-editor.org/rfc/rfc3262)) that has SDP. It passes on
  a reliable one without SDP, but the PRACK for it gets 503.
- An offer whose SDP, Call-ID and From tag come to more than 685 bytes gets 488.
  [README.md](../README.md#scope-and-assumptions) has the bounds for re-INVITEs and answers,
  and says which chart values lower them.

## Limited NAT traversal

A block has a `localIP` and the `advertisedIP` that goes into SDP. They may differ only
behind a 1:1 NAT that keeps port numbers, which the administrator sets up. Offers with
ICE get 488 ([README.md](../README.md#scope-and-assumptions)). The chart's Kamailio
sends a request within a dialog, such as a BYE, to the address in the user agent's
Contact, which behind a NAT may be a private one. With `kamailio.natAlias`, off by
default, [g2.cfg](../config/kamailio/g2.cfg)'s `WITH_NAT_ALIAS` gives the Contact of
such a user agent an alias of the address it sent from, and Kamailio sends those requests
there. Kamailio sends a reply to the port a request came from only if the request's Via has
`rport` ([RFC 3581](https://www.rfc-editor.org/rfc/rfc3581)), and otherwise to the port in the Via.
A user agent behind a NAT that changes ports has to send `rport`, also with
`kamailio.natAlias`.

## A late sender can be heard while the callee rings

A user agent that never got the BYE of an earlier call can go on sending to a relay port
that a later call now uses. With `kamailio.strictSource`, on by default, the relay drops
those packets once the callee has answered and its first packet has come. Until the answer
RTPengine checks no source, so the caller can hear them. In three lab runs of
[F04](cases/g3.md#f04) the callee rang for 3 seconds: 147 or 148 such packets reached the
caller before the answer, and one reached a user agent of the call after it.
[ARCHITECTURE.md](../ARCHITECTURE.md#what-it-does-not-do-2) says why the relay keeps
RTPengine's default learning.

## No quality figures of a single call

dra-voip-node, voip-controller and voip-kamailio-executor export the metrics in
[metrics.md](metrics.md) once `node.metricsPort`, `controller.metricsPort` and
`kamailio.metricsPort` are set. They cover blocks, relays, missing
[access rules](operations.md#the-access-rules-of-the-relays), clock offsets, how long
Kamailio stays closed to new calls, and failed re-INVITEs that may have left a call's media
on an offer that its dialog does not have. For relays of protocol 2 they also give, for each
node, the number of NG requests whose outcome is unknown and the time that journal writes
and syncs take.

Each block of such a relay has its total of RTP packets, loss and jitter over the calls that
have ended ([what they leave out](metrics.md#rtp-figures)). Loss and jitter come only from
calls in which both endpoints sent RTCP. No metric reports loss, jitter or a MOS for one
call, and the RTP figures cover no call in progress. RTPengine logs each call's packet
counts when the call ends, to the relay container's log; anything more has to come from the
endpoints.

## RTPengine forwards in user space

voip-relay starts RTPengine with `--table=-1` ([demo.go](../internal/relay/demo.go),
`rtpengineArgs`), so RTPengine handles every packet in user space. Its kernel forwarding
would also need RTPengine's kernel module on the node, and a relay Pod's containers may
not add capabilities
([vap-relay-pods.yaml](../deployments/helm/dra-voip/templates/vap-relay-pods.yaml)). No
measurement in this repository gives a node's call capacity yet.

## A busy neighbour delays media

In a [lab series](baselines/g4-cpu-request.md) on a node with 4 vCPUs, a Pod that requested
2.8 CPUs kept all four busy beside a relay with a CPU request and limit of 1. The 99.9th
percentile of the relay's delay per packet, as the median of ten runs, rose from 2.39 ms to
4.41 ms. No packet was lost. Neither a single poller thread in RTPengine nor that thread with
an exclusive CPU brought the delay down. Keep workloads that use much CPU off the relays'
nodes.

## A call takes four ports of its block

A call takes four UDP ports of its relay's block, for the RTP and the RTCP of each side, and
RTPengine keeps them for about 30 seconds after the call's delete. A block of 256 media ports
therefore holds 64 calls at most, counting those that ended in that time. When a relay has no
ports left, Kamailio tries another one, and without another the call gets 503.

## The journal's disk must sync within 500 ms

A relay's gate syncs each offer and answer to its journal before it sends it to RTPengine,
and has 500 ms to reply to Kamailio. If the sync takes longer, a new call goes to another
relay or fails, and a re-INVITE fails. The gate syncs one request at a time, and a call that
is answered has three: its offer, its answer and its delete. At 5 ms a sync, that is at most
about 66 new calls a second on a relay. On the virtual disk of one lab host, which other jobs
used too, 54 to 327 requests failed in 1,000 calls at 10 calls a second.
[The disk of the relay journals](operations.md#the-disk-of-the-relay-journals) says how to
measure a disk.

## A relay that ends without the API server can lose its block

When a relay of protocol 2 ends, dra-voip-node waits at most 120 seconds for word that its
calls are over. For a relay that was registered with Kamailio, that is the executor's
evidence. For one that was ready to register but never was registered, it is the relay's
RelayEpoch. Both come through the API server. If it is away for that time, the block goes to
Quarantined with the reason `CleaningDeadline`. Relays that run are not affected, so end none
until the API server answers again.

## A quarantined block does not come back

DRA VoIP never puts a block that dra-voip-node quarantines back in service; an
administrator can only retire it, as [Retiring a block](operations.md#retiring-a-block)
says. Each quarantine costs the node a block for good.

## A user agent lost during a call costs the block

Once a callee has sent its 200, Kamailio needs evidence that each side stopped its media: a
BYE from that user agent, or its 2xx or 481 to one. The caller's reply counts only when its
ACK came before that BYE. If Kamailio passed no 200 on to the caller, only the callee's
evidence counts. A user agent that goes away without a BYE or such a reply, as when it loses
power, leaves the call without evidence of its end. Once the call's relay has drained and
ended, its block stays in Cleaning for 120 seconds and then goes to Quarantined with the reason
`CleaningDeadline`. The `unterminated` of its
[evidence](operations.md#replacing-blocks-after-a-restart-of-kamailio) is then above 0, and
[the block does not come back](#a-quarantined-block-does-not-come-back).

This holds for a callee whose 200 gets no ACK too. It should send a BYE 32 seconds after the
200 ([RFC 3261](https://www.rfc-editor.org/rfc/rfc3261#section-13.3.1.4), with its default
timers), and until then only its reply to a BYE can be evidence.

## The SIP proxy is not an edge proxy

[g2.cfg](../config/kamailio/g2.cfg) is the Kamailio configuration that records which
relays a call uses. It takes SIP only over UDP, and a new call only from the addresses in
`kamailio.uaList`. The later requests of a call may come from other addresses too, as long as
Kamailio has the call. In a new Kamailio Pod it does not, and a BYE from an address that is
not on the list gets 481. Kamailio loads no flood protection, rate limit or TLS module. It
does not stand in for a session border controller: put one in front of it when calls come
from outside the cluster.

## The UA list holds at most 512 networks

Kamailio keeps the first 512 networks of `kamailio.uaList`, both groups together, and skips
the rest. It logs `subnet table is full` for each one it skips and still takes the list, so
the Event `UAListLoaded` does not show it
([Changing the UA address list](operations.md#changing-the-ua-address-list)). A new call from
an address that only a skipped network covers gets 403. An IPv4 address with mask 32 does not
count as a network.

## No registrations, and forking only for tests

Kamailio keeps no registrations: it answers 405 to a REGISTER, and sends a call to the user
agent in the INVITE's Request-URI. A proxy in front of it cannot make several user agents
ring at once by sending it one INVITE for each: while Kamailio has a call, a second INVITE
with the same Call-ID gets 400.

`kamailio.fork`, off by default, is there for tests. With it, Kamailio also sends an initial
INVITE to a second user agent when the htable `fork` has an entry for the INVITE's
Request-URI ([values.yaml](../deployments/helm/dra-voip/values.yaml)). The whole Request-URI
has to match, parameters included, and an entry adds one user agent at most. Nothing in the
chart writes the table; a test writes it over RPC. It is only in Kamailio's memory, so it is
empty after a restart of Kamailio until it is written again.

## A SIP proxy next to Kamailio gives no evidence

A BYE, or a reply to one, counts as the end of a side's media only when it comes from the
user agent itself. Kamailio takes a side to be behind another proxy when its INVITE or BYE
has a second Via, when its reply to the INVITE carries another proxy's Record-Route, or when
its replies to the INVITE have two To tags, not counting a 100's, and logs
`G4-UNDECLARED-INTERMEDIARY` once for that side. Nothing that side sends is then evidence
that it stopped, so when a call needs that evidence, its block goes to Quarantined once its
relay is cleaned up. In a call that `kamailio.fork` sends to two callees, a proxy that shows
in a reply before one of them answers, or in the answer, marks the callee's side, whichever
answers. While no callee has answered, a reply that comes from one up to 5 seconds after its
final failure marks its side too when it shows the proxy or has another To tag than the
failure's. A proxy that shows no such sign counts as the user agent. So does a back-to-back
user agent, as most session border controllers are, which sends requests of its own. List
one in `kamailio.uaList` only if the media goes through it too.

A proxy can be [declared](operations.md#declaring-a-sip-proxy-in-the-ua-list), and then
some of what it relays counts. Other kinds of intermediary have no support yet.

Kamailio knows a user agent by its address and port, or by its address alone if the list has
the line `2 <address> 32 0` too. Then a BYE or a reply from any port of the address counts as
the user agent's. Add such a line only for a user agent that sends from more than one port,
and only if everything on the address and behind it is trusted as much as the user agent.

## dra-voip-node has no liveness probe

dra-voip-node has a readiness probe but no liveness or startup probe
([daemonset.yaml](../deployments/helm/dra-voip/templates/daemonset.yaml)). A restart would
cut a long start-up check short, or end the node's authority over its blocks during a
network partition. So the kubelet does not restart a dra-voip-node that hangs; its Pod
only turns not ready. Alert on a dra-voip-node Pod that stays not ready, and look at its
log before you delete it.

## A node handover needs the API server

With `node.handover`, off by default, and `node.updateStrategy.maxSurge` above 0, an
[upgrade](operations.md#upgrading-and-rolling-back-the-chart) starts the new dra-voip-node
Pod beside the old one, which yields the node to it. The new Pod reads the node's records
from the API server before it registers with the kubelet. If the server goes away before
that, the node has no plugin until the server is back.

A new Pod that is not ready within 5 minutes gives the node back to the old one, which needs
the API server too. If the server stays away for more than 5 minutes after that, the old Pod
is not Ready either. The DaemonSet controller can then delete it and go on to the next node,
even with a release that does not work. No test here covers an outage that long.

## A node handover can leave old Pods

With `node.handover` and `node.updateStrategy.maxSurge` above 0, an
[upgrade](operations.md#upgrading-and-rolling-back-the-chart) can stop with old dra-voip-node
Pods still there, and `kubectl rollout status` then does not return before its `--timeout`.
The DaemonSet controller of Kubernetes v1.38.0 can do this when new Pods on two nodes become
ready in different seconds, for example with `maxSurge` above 1, or with 1 after an old Pod
ended during the upgrade. It checks the DaemonSet before the later Pod has been ready for
`minReadySeconds`, and may not check again until something else changes. On kind,
dra-voip-node did this with `maxSurge` 1, and a plain DaemonSet with 1 and with 2.

The new Pods serve their nodes meanwhile, and the old ones stand by. If each node has a
Ready Pod of the new release and the rollout still waits after a minute, annotate the
DaemonSet. The controller then checks again:

```
kubectl annotate daemonset/dra-voip-node -n dra-voip-system --overwrite "checked=$(date +%s)"
```

## Namespaces exempt from Pod Security

dra-voip-node runs as root with `hostNetwork`, `hostPID`, host paths, eight added
capabilities and AppArmor `Unconfined`. Relay Pods and the Kamailio Pod use `hostNetwork`,
and the Kamailio Pod a host path. None of them passes the `baseline` Pod Security
Standard. The chart's namespace, Kamailio's namespace and each namespace in
`managedNamespaces` must be exempt from Pod Security Admission or labeled `privileged`
before the install; [the kind setup](../hack/kind/pod-security.yaml) shows the exemption.
The pod-security item of `dra-voip-plan preflight` and `postinstall-check` compares the
change times of the API server's admission configuration and of the links to it with the
start of kube-apiserver, but not the change time of a directory.
Only an administrator can change those namespaces' `pod-security.kubernetes.io` labels
afterwards
([vap-namespaces.yaml](../deployments/helm/dra-voip/templates/vap-namespaces.yaml)).

User 10001 is the relays'. Outside the relay namespaces the chart's policies refuse a new
Pod on the host network whose spec sets that user for a container. A policy cannot see the
user an image sets. For every other workload on the host network, set `runAsUser` to
another user, or check that its image does not run as 10001.

User and group 10002 are Kamailio's, and user 10003 is its executor's. Give them to no
account and no other workload on the node of Kamailio's Pod.

Kamailio's PostgreSQL listens only on a socket in an `emptyDir` of its Pod. Root on the
Pod's node can still connect to it and change the dialogs and sets it stores, and so can a
process in the Pod or another Pod on that node that reaches the node's files. Kamailio's
namespace enforces neither `baseline` nor `restricted`, and neither standard checks what a
PersistentVolume points to. So limit who can do any of these:

- create PersistentVolumes, since one of type `hostPath` or `local` holds files of a node;
- create or change Pods, directly or through a Deployment or another workload, in
  Kamailio's namespace and in any other that enforces neither standard. Pod Security
  allows a `hostPath` volume and a privileged container there, and `hostPID`, which may
  also reach the node's files;
- use `kubectl exec` or add ephemeral containers in those namespaces;
- use the `nodes/proxy` subresource, which can run commands in any Pod of a node.

## CNTi has not been run

The [CNTi test suite](https://github.com/lfn-cnti/testsuite) has not been run on this
chart. Its certification asks for 15 of its 19 Essential tests to pass, and the chart
conflicts with at least seven of them: `non_root_containers` (dra-voip-node and an init
container of the Kamailio Pod run as root), `hostpath_mounts` (dra-voip-node and the
executor), `liveness` (dra-voip-node and Kamailio have none), `cpu_limits` and
`memory_limits` (the Kamailio Pod's containers set no limits), `specialized_init_system`
(each container runs its program as PID 1), and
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
sipp and RTPengine build from source. Each release attaches Trivy's full report of these
eight images as `image-vulnerabilities.json`.

`hack/build-images.sh` also builds two variants that a release neither publishes nor scans:
`rtpengine-26.3`, which is RTPengine mr26.3.1.8, and the test-only `pjsua-dtls`, pjsua with
OpenSSL. `kamailio.rollback` needs RTPengine 26.3 in `relay.rtpengineImage`. An administrator
who builds that variant for it can scan it with
`hack/scan-images.sh --report FILE rtpengine-26.3`.

The chart's default Kamailio and PostgreSQL images, `images.kamailio` and
`images.postgres`, are not built here. This repository does not scan them, and an
administrator who keeps the defaults takes on their findings.
