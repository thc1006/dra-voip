# Metrics

dra-voip-node and voip-controller serve Prometheus metrics at `/metrics` once
the chart values `node.metricsPort` and `controller.metricsPort` are set; both
are 0, off, by default. dra-voip-node listens on its Node's address, the Pod's
`status.hostIP`, and never on all addresses, so the planner's inventory must
list that address and port under the node's `metrics` for its collision check.
dra-voip-node itself compares the listener only with its blocks: an Available or
new block that needs the same address and TCP port is not published and gets a
`BlockNotPublished` Event.
voip-controller listens on its Pod's IP, `status.podIP`. Both refuse a
wildcard address such as `:8080` or `0.0.0.0:8080`. The Services
`dra-voip-node-metrics`, headless with one endpoint per node, and
`voip-controller-metrics` name the ports. Setting a port back to 0 removes the
listener, its Service and, for voip-controller, its NetworkPolicy, and changes
nothing else. Set `controller.metricsFrom` to `[]` in the same step, on the
command line with `--set-json`: the chart refuses it without
`controller.metricsPort`.

With the witness source kamailio, the chart value `kamailio.metricsPort`, also
0 by default, does the same for voip-kamailio-executor. The executor listens on
the address of Kamailio's node, as the Kamailio Pod uses the host network, and
does not start while another process of that node holds the port. The Service
`voip-kamailio-executor-metrics` in Kamailio's namespace names it. When
Kamailio's node also hosts blocks, the planner's inventory must list this port
under that node's `metrics` too. The chart refuses the port when it equals
`node.metricsPort`.

No metric has a Call-ID, a claim UID or a Pod name as a label. Each also
serves the Go runtime and process metrics of client_golang.

## Access

The endpoints serve plain HTTP without authentication and answer only GET
and HEAD of `/metrics`. voip-controller is on the Pod network. With
`controller.metricsPort` set, the chart also creates the NetworkPolicy
`voip-controller-metrics`: it admits to the controller Pod only the peers that
`controller.metricsFrom` lists, on the metrics port, apart from traffic from
the Pod's own node, which NetworkPolicy always allows. The list is empty by
default. Until it names your Prometheus, only that node, and on most network
plugins its `hostNetwork` Pods, can scrape the controller. For example:

```yaml
controller:
  metricsPort: 8080
  metricsFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: monitoring
      podSelector:
        matchLabels:
          app.kubernetes.io/name: prometheus
```

A network plugin that does not enforce NetworkPolicy admits every Pod.
Scrapes through the API server's Pod proxy usually come from the API server's
node, so when voip-controller runs on another node the policy drops them. An
`ipBlock` with that node's address in `controller.metricsFrom` may not admit
them: it did not on kind, and
[Cilium](https://docs.cilium.io/en/stable/network/kubernetes/policy/) does not
match node addresses by default.

When you upgrade a release that already sets `controller.metricsPort`, set
`controller.metricsFrom` in the same `helm upgrade`, or Prometheus stops
reaching the controller. A NetworkPolicy made from the example that this page
gave before has the same name, so delete it right before the upgrade, or
`helm upgrade` stops.

voip-controller also answers GET `/readyz` and `/livez` on its Pod's IP,
port 8081, for the kubelet's probes. The chart always serves them, so
`controller.metricsPort` cannot be 8081. They are plain HTTP without
authentication too. With `controller.metricsPort` set, the NetworkPolicy admits
only the metrics port, so it keeps 8081 closed to other Pods, except on most
network plugins `hostNetwork` Pods on the same node. The kubelet there still
reaches it. Without it the chart has no NetworkPolicy, and any Pod can reach
8081.

dra-voip-node and the Kamailio Pod use `hostNetwork: true`, and NetworkPolicy
usually does not cover such Pods: most network plugins treat their traffic as
traffic of the node's IP
([Kubernetes documentation](https://kubernetes.io/docs/concepts/services-networking/network-policies/#networkpolicy-and-hostnetwork-pods)).
Their endpoints are limited only by their single bind address, the Node's IP.
Pods that must not reach them need egress `ipBlock` rules for the Node addresses,
which cannot stop the node itself or Pods on the same node. Otherwise use the
network plugin's host firewall.

## dra-voip-node

| Metric | Type and labels | Shows | Alert or rollback signal |
|---|---|---|---|
| `dra_voip_node_blocks` | gauge; `state` | Blocks of the node's record in each block state, zero included, read from state.db each round, every 5 s or sooner. While state.db cannot be read, this gauge and the next keep their last values, and the log says `periodic round failed`. | `state="Quarantined"` above 0 needs an operator: a Quarantined block is not released in place. `state="Available"` at 0 while relays wait means the node has no block to give. |
| `dra_voip_node_quarantined_blocks` | gauge; `reason` | Quarantined blocks by the reason of their last quarantine event; Unknown for events written before events had reasons | A new reason after an upgrade is a rollback signal. |
| `dra_voip_node_prepare_duration_seconds` | histogram; `result` (`ok`, `retry`, `error`) | Time of Prepare for one claim | A rising rate of `error` or `retry`, or a slower p99 after an upgrade. The kubelet's `dra_operations_duration_seconds` and `dra_grpc_operations_duration_seconds` cover whole calls. |
| `dra_voip_node_block_state_duration_seconds` | histogram; `state`, `next` | Time a block spent in `state` before it moved to `next`, by CLOCK_BOOTTIME, for a state entered in this boot. After a reboot, the time of `Cleaning` and `Cooling` counts from the first look in the new boot. Cleanup is the `Cleaning` and `Cooling` series; a drain is the `Draining` series. | `state="Cleaning",next="Quarantined"` counts cleanups that failed, the `CleaningDeadline` of 120 s among them, and Cleaning blocks that isolation quarantined. `state="Cooling",next="Available"` near 30 s is normal; much longer means the offer waits for the external lock or the API server. |
| `dra_voip_node_cooling_read_to_cas_seconds` | histogram | Time from the last read of a cooled block's media counter, under the external lock, to the return of the CAS that offers it again | Packets that arrive in this window are not seen. A p99 above 1.5 s, the most one API request may take, means the API server is slow. |
| `dra_voip_node_quiet_window_restarts_total` | counter; `reason` (`counter`, `boot`) | Quiet windows of Cleaning blocks that started again, because the media counter or its nftables table was made again, or after a new boot | `reason="counter"` should stay at 0: something else rewrites the node's nftables table. |
| `dra_voip_node_missing_access_rules` | gauge | Counters of the [access rules](operations.md#the-access-rules-of-the-relays) of the node's blocks that no rule of the table `inet dravoip` uses, read each minute with `witness.source` kamailio, else 0. The Event `AccessRulesMissing` about the Node names them. | Above 0, load the rules. |
| `dra_voip_node_gate_unknown_total` | counter | NG requests of the gates of the node's relays whose outcome was unknown: RTPengine did not reply within the gate's deadline of 500 ms, the connection to it failed or its reply was too long, or it answered a delete with a warning. Each relay of protocol 2 reports its gate's totals over the node socket every 5 s until its drain ends, before each ReportDraining, before ReportDrainComplete and when RTPengine or the gate fails, which ends the relay, and the node adds what each total grew by. When a relay is killed, its drain runs out of time, or its last report does not reach the node, the outcomes since the report before are not counted. A relay whose dra-voip-node refused ReportStats, as an older one does, sends no more of them, even once that node is upgraded. After a restart of dra-voip-node the first report of each running relay adds its whole totals again. | A rise means that RTPengine answers late, had lost a call that is deleted, or failed, which ends the relay. The 500 ms run from when the gate reads the request, so slow journal syncs cause a rise too: see `dra_voip_node_journal_write_seconds`. A rise after an upgrade of the relay image is a rollback signal. |
| `dra_voip_node_journal_write_seconds` | summary; `op` (`write`, `sync`) | Count and total time of the gate journals' record writes and syncs, from the same totals | The gate syncs its journal before it sends a request that changes RTPengine's state, so a rising mean sync time, the rate of the sum over the rate of the count, delays every call setup: the disk under the journals is slow. |
| `dra_voip_node_rtp_packets_total` | counter; `block` | RTP packets the block's relay received for the calls that have ended, from RTPengine's reply to each call's delete | If answered calls end while this stays flat, their RTP does not reach the relay, or the relay does not report it: see `dra_voip_node_gate_unknown_total`. |
| `dra_voip_node_rtp_packets_lost_total` | counter; `block` | RTP packets that endpoints of the block's relay reported lost over RTCP, for the calls that have ended | A higher rate of it over the rate of `dra_voip_node_rtp_packets_total` after an upgrade of the relay image is a rollback signal. |
| `dra_voip_node_rtp_jitter_milliseconds` | summary; `block` | Number and total of the jitter values in the RTCP reports that RTPengine kept, in its whole milliseconds | A rising mean, the rate of the sum over the rate of the count, means that the block's relay or the network delays packets unevenly. |

### RTP figures

The three `dra_voip_node_rtp_` metrics add up what RTPengine tells a relay of
protocol 2 in its reply to the delete of a call. Each relay reports them with
its gate's totals, so what the row of `dra_voip_node_gate_unknown_total` says
about a relay's last report holds for them too.

- A block's series are the totals of its last relay, from that relay's first
  report on. They stay for 5 minutes after the relay has ended, so they do not
  show whether it still runs. No metric shows that for one block:
  `dra_voip_node_blocks` counts the node's blocks in each state, without their
  names. If the next relay on the block is authorized within the 5 minutes, the
  series go at once, and that relay counts from 0.
- After a restart of dra-voip-node a block has no series until its relay
  reports again, with the same totals or higher ones. A relay that had ended
  before the restart gets none.
- When the next relay has passed the old total before Prometheus reads it,
  `increase()` takes the two for one relay and comes out too low. It also misses
  what a relay had counted before Prometheus first read a new series.
- A call counts when it ends, not while it lasts. One that RTPengine dropped
  without a delete, or whose delete it did not accept, never counts. Nor does
  a call still open when its relay ends.
- The received packets are those from the endpoints to the relay. Loss and
  jitter are what the endpoints' RTCP receiver reports say of the RTP they got
  from the relay. In a call without transcoding RTPengine leaves the sequence
  numbers as they are, as a run of mr26.0.1.33 with PCMU showed, so packets lost
  on the way to the relay count too. With transcoding this was not tested. Loss
  over received packets is a rough rate, and only over many calls.
- The loss is too low when an endpoint hears more than one SSRC in turn, as with
  the early media of a forked call. RTPengine keeps only what the endpoint
  reported last, so all that it reported lost of the earlier ones is missing.
- The loss may be too high when the RTP that an endpoint sends has gaps shortly
  before or after its last RTCP report. RTPengine counts a missing packet only
  when the stream is 32 packets past it, and adds it to the loss that the
  endpoint reported last. If the other endpoint reports it too, it counts twice.
  The error is at most about the sequence numbers missing from 32 packets before
  that report on.
- RTPengine gives loss and jitter only once it knows the round-trip times to
  both endpoints, which takes RTCP from both. A call in which either endpoint
  sends none counts in the packets alone, which makes that rate look better than
  it is.
- RTPengine cuts the jitter of each report to a whole millisecond, so the mean
  here reads up to 1 ms low. For a stream with more than about ten reports, or
  with fewer that came unevenly, it is an estimate: RTPengine then lists only
  some of them, spread over the stream's time.
- With an RTPengine older than mr13.4.1.1, which a relay runs only when
  `relay.acceptRTPengineVersion` names it, all three stay at 0: its reply does
  not have the figures where the relay reads them. This is from RTPengine's
  source and was not run.

## voip-controller

| Metric | Type and labels | Shows | Alert or rollback signal |
|---|---|---|---|
| `dra_voip_controller_allocation_to_ready_seconds` | histogram | Time from a relay Pod's `PodScheduled` condition, set once the scheduler allocated its claim, to its `Ready` condition, observed when voip-controller first sees the Pod turn Ready; with `relay.protocol` 2 the relay first waits up to 30 s for its registration with Kamailio; condition times have a resolution of one second. A Pod that was bound to a node before voip-controller first saw it, as every running relay Pod is when voip-controller restarts, is not observed: it may have been Ready before. | A slower p95 after an upgrade is a rollback signal. With `relay.protocol` 2, the upgrade that adds the wait can raise it by up to 30 s, which is expected. |
| `dra_voip_controller_relay_starts_timed_out_total` | counter | Aborts of relay Pods that were bound but not prepared within `relay.startDeadlineSeconds`, counted once voip-controller has deleted the Pod and sees the Relay's status write succeed. An abort whose status write reached the API server but whose reply was lost has no count and no `RelayStartAborted` Event. A Pod that changed since voip-controller read it is not deleted, and is no abort. | A rise means bound relay Pods get no sandbox: Prepare fails on the allocated block, for example one quarantined after its allocation, dra-voip-node or the kubelet is down on that node, or the Pod network fails. The `RelayStartAborted` Events name the Pod and the node. After `relay.maxStarts` aborts the relay is stopped with reason `StartAborted` and needs an operator. |
| `dra_voip_controller_drain_duration_seconds` | histogram | Time from voip-controller's write of a RelayEpoch's `spec.drain` to its first pass, once a second, that finds the RelayEpoch `Ended`. Any end counts, also that of a relay that died while draining. A drain is not observed when a pass finds the RelayEpoch `Quarantined` or gone, when it was written before voip-controller last started, or when the write reached the API server but its reply was lost. Only with the witness source kamailio. | Times near or past the drain deadline, 14734 s after the write with the default call limit, mean calls use up the drain budget, or dra-voip-node was late to report the end. One bucket ends at the default deadline. |
| `dra_voip_controller_clock_offset_seconds` | gauge | How far the controller's clock is ahead of the API server's, from the `Date` of its last API response, in whole seconds and off by up to a second plus half the request's round trip. With the witness source none, the controller's clock writes the witnesses' read times. | With the witness source none, a value of 1 already points at the clocks, as does -2 or less: dra-voip-node can refuse witnesses that arrived in time, and Prepare retries. The controller then logs a warning, at most once a minute. |

## voip-kamailio-executor

| Metric | Type and labels | Shows | Alert or rollback signal |
|---|---|---|---|
| `dra_voip_executor_clock_offset_seconds` | gauge | How far the executor's clock is ahead of the API server's, from the `Date` of its last API response, in whole seconds and off by up to a second plus half the request's round trip. With the witness source kamailio, the executor's clock writes the witnesses' read times. | A value of 1 already points at the clocks, as does -2 or less: dra-voip-node can refuse witnesses that arrived in time, and Prepare retries. The executor then logs a warning, at most once a minute. |
| `dra_voip_executor_new_call_recovery_seconds` | histogram | Time from the executor's first `auth_ready` 0 since its last 1 to its next `auth_ready` 1, each set and read back; while it is 0, Kamailio answers initial INVITEs with 503. When Kamailio restarts while open, the time until the executor first reads the new incarnation is not in it, nor is a close from before the executor last started. | A slower p95 after an upgrade means new calls wait longer after a Kamailio restart or a close. |
| `dra_voip_executor_reinvite_failures_total` | counter, `result` `failed` or `unknown` | Failures around a re-INVITE that may have left the call's media on an offer that its dialog does not have, as after a refused hold whose restore failed. `failed` counts restores, and offers sent again after one, that the relay refused, restores that Kamailio had no valid record for, and re-INVITEs that Kamailio could not send on. `unknown` counts those where Kamailio does not know what the relay did: no reply came, or no rollback was done after the relay answered a re-INVITE's offer with an error, or after a canceled re-INVITE that got no final reply. The counts are Kamailio's since it started, read every 10 s; there is no series until the executor has read them. | A rise means a call may have lost its audio on one side, and Kamailio does not try the restore again. Kamailio's log has a line for each with the relay's set and the Call-ID: `G2-RESTORE-FAILED`, `G2-RESTORE-UNKNOWN`, `G2-PENDING-OFFER-FAILED` or `G2-REINVITE-NOT-RELAYED`. |

When the API server is down, dra-voip-node still serves the metrics it reads
from state.db, and voip-controller observes no relay that becomes Ready.
