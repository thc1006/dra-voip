# Metrics

dra-voip-node and voip-controller serve Prometheus metrics at `/metrics` once
the chart values `node.metricsPort` and `controller.metricsPort` are set; both
are 0, off, by default. dra-voip-node listens on its Node's address, the Pod's
`status.hostIP`, and never on all addresses, so the planner's inventory must
list that address and port under the node's `metrics` for its collision check.
voip-controller listens on its Pod's IP, `status.podIP`. Both refuse a
wildcard address such as `:8080` or `0.0.0.0:8080`. The Services
`dra-voip-node-metrics`, headless with one endpoint per node, and
`voip-controller-metrics` name the ports. Setting a port back to 0 removes the
listener and its Service and changes nothing else.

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
and HEAD of `/metrics`. voip-controller is on the Pod network, so a
NetworkPolicy can limit who scrapes it. This example lets only Pods labeled
`app.kubernetes.io/name: prometheus` in the namespace `monitoring` connect,
apart from traffic from the controller Pod's own node, which NetworkPolicy
always allows. Change the selectors to match your Prometheus:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: voip-controller-metrics
  namespace: dra-voip-system
spec:
  podSelector:
    matchLabels:
      app.kubernetes.io/name: voip-controller
  policyTypes:
    - Ingress
  ingress:
    - from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: monitoring
          podSelector:
            matchLabels:
              app.kubernetes.io/name: prometheus
      ports:
        - port: metrics
          protocol: TCP
```

voip-controller also answers GET `/readyz` and `/livez` on its Pod's IP,
port 8081, for the kubelet's probes. The chart always serves them, so
`controller.metricsPort` cannot be 8081. They are plain HTTP without
authentication too. The example above admits only the metrics port, so it
keeps 8081 closed to other Pods, while the kubelet on the Pod's node still
reaches it.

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
| `dra_voip_node_blocks` | gauge; `state` | Blocks of the node's record in each block state, zero included, read from state.db each round of 5 s | `state="Quarantined"` above 0 needs an operator: a Quarantined block is not released in place. `state="Available"` at 0 while relays wait means the node has no block to give. |
| `dra_voip_node_quarantined_blocks` | gauge; `reason` | Quarantined blocks by the reason of their last quarantine event; Unknown for events written before events had reasons | A new reason after an upgrade is a rollback signal. |
| `dra_voip_node_prepare_duration_seconds` | histogram; `result` (`ok`, `retry`, `error`) | Time of Prepare for one claim | A rising rate of `error` or `retry`, or a slower p99 after an upgrade. The kubelet's `dra_operations_duration_seconds` and `dra_grpc_operations_duration_seconds` cover whole calls. |
| `dra_voip_node_block_state_duration_seconds` | histogram; `state`, `next` | Time a block spent in `state` before it moved to `next`, by CLOCK_BOOTTIME, for a state entered in this boot. After a reboot, the time of `Cleaning` and `Cooling` counts from the first look in the new boot. Cleanup is the `Cleaning` and `Cooling` series; a drain is the `Draining` series. | `state="Cleaning",next="Quarantined"` counts cleanups that failed, the `CleaningDeadline` of 120 s among them. `state="Cooling",next="Available"` near 30 s is normal; much longer means the offer waits for the external lock or the API server. |
| `dra_voip_node_cooling_read_to_cas_seconds` | histogram | Time from the last read of a cooled block's media counter, under the external lock, to the return of the CAS that offers it again | Packets that arrive in this window are not seen. A p99 above 1.5 s, the most one API request may take, means the API server is slow. |
| `dra_voip_node_quiet_window_restarts_total` | counter; `reason` (`counter`, `boot`) | Quiet windows of Cleaning blocks that started again, because the media counter or its nftables table was made again, or after a new boot | `reason="counter"` should stay at 0: something else rewrites the node's nftables table. |
| `dra_voip_node_gate_unknown_total` | counter | NG requests of the gates of the node's relays whose outcome was unknown: RTPengine did not reply within the gate's deadline of 500 ms, the connection to it failed or its reply was too long, or it answered a delete with a warning. Each relay of protocol 2 reports its gate's totals over the node socket every 5 s until its drain ends, before each ReportDraining, before ReportDrainComplete and when RTPengine or the gate fails, which ends the relay, and the node adds what each total grew by. When a relay is killed, its drain runs out of time, or its last report does not reach the node, the outcomes since the report before are not counted. A relay whose dra-voip-node refused ReportStats, as an older one does, sends no more of them, even once that node is upgraded. After a restart of dra-voip-node the first report of each running relay adds its whole totals again. | A rise means that RTPengine answers late, had lost a call that is deleted, or failed, which ends the relay. The 500 ms run from when the gate reads the request, so slow journal syncs cause a rise too: see `dra_voip_node_journal_write_seconds`. A rise after an upgrade of the relay image is a rollback signal. |
| `dra_voip_node_journal_write_seconds` | summary; `op` (`write`, `sync`) | Count and total time of the gate journals' record writes and syncs, from the same totals | The gate syncs its journal before it sends a request that changes RTPengine's state, so a rising mean sync time, the rate of the sum over the rate of the count, delays every call setup: the disk under the journals is slow. |
| `dra_voip_node_rtp_packets_total` | counter; `block` | RTP packets the block's relay received for the calls that have ended, from RTPengine's reply to each call's delete | If answered calls end while this stays flat, their RTP does not reach the relay, or the relay does not report it: see `dra_voip_node_gate_unknown_total`. |
| `dra_voip_node_rtp_packets_lost_total` | counter; `block` | RTP packets that endpoints of the block's relay reported lost over RTCP, for the calls that have ended | A higher rate of it over the rate of `dra_voip_node_rtp_packets_total` after an upgrade of the relay image is a rollback signal. |
| `dra_voip_node_rtp_jitter_milliseconds` | summary; `block` | Number and total of the jitter values in the RTCP reports that RTPengine kept, in its whole milliseconds | A rising mean, the rate of the sum over the rate of the count, means that the block's relay or the network delays packets unevenly. |

## voip-controller

| Metric | Type and labels | Shows | Alert or rollback signal |
|---|---|---|---|
| `dra_voip_controller_allocation_to_ready_seconds` | histogram | Time from a relay Pod's `PodScheduled` condition, set once the scheduler allocated its claim, to its `Ready` condition, observed when the relay's set becomes a candidate; condition times have a resolution of one second. Only with the witness source kamailio. | A slower p95 after an upgrade is a rollback signal. |
| `dra_voip_controller_relay_starts_timed_out_total` | counter | Aborts of relay Pods that were bound but not prepared within `relay.startDeadlineSeconds`, counted once voip-controller sees the Relay's status write succeed; the Pod is then deleted. An abort whose status write reached the API server but whose reply was lost is not counted: the next sync deletes that Pod without a count or a `RelayStartAborted` Event. | A rise means bound relay Pods get no sandbox: Prepare fails on the allocated block, for example one quarantined after its allocation, dra-voip-node or the kubelet is down on that node, or the Pod network fails. The `RelayStartAborted` Events name the Pod and the node. After `relay.maxStarts` aborts the relay is stopped with reason `StartAborted` and needs an operator. |
| `dra_voip_controller_clock_offset_seconds` | gauge | How far the controller's clock is ahead of the API server's, from the `Date` of its last API response, in whole seconds and off by up to a second plus half the request's round trip. With the witness source none, the controller's clock writes the witnesses' read times. | With the witness source none, a value of 1 already points at the clocks, as does -2 or less: dra-voip-node can refuse witnesses that arrived in time, and Prepare retries. The controller then logs a warning, at most once a minute. |

## voip-kamailio-executor

| Metric | Type and labels | Shows | Alert or rollback signal |
|---|---|---|---|
| `dra_voip_executor_clock_offset_seconds` | gauge | How far the executor's clock is ahead of the API server's, from the `Date` of its last API response, in whole seconds and off by up to a second plus half the request's round trip. With the witness source kamailio, the executor's clock writes the witnesses' read times. | A value of 1 already points at the clocks, as does -2 or less: dra-voip-node can refuse witnesses that arrived in time, and Prepare retries. The executor then logs a warning, at most once a minute. |

When the API server is down, dra-voip-node still serves the metrics it reads
from state.db, and voip-controller observes no relay that becomes Ready.
