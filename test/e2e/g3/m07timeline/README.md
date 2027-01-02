# The timeline of an M07 api-sigkill run

`timeline.py` prints when each part came back after the API server was started again in a run
of M07's variant `api-sigkill`: the API server, kube-proxy's rules on each node, the API
server's Service address, Kamailio's Pod and the first new call. It reads the files that
[the driver](../m07lab.sh) writes with `M07_OBSERVE_API=1` ([M07](../../../../docs/cases/g3.md#m07)),
changes none of them and judges nothing. It needs Python 3.11 or later and no packages.

```sh
python3 -B test/e2e/g3/m07timeline/timeline.py EVIDENCE/M07/api-sigkill >timeline.json
```

Times are in nanoseconds from the driver's `api-up` mark, written just before the API server is
started. Most have two values, the start and the end of the read or the command.

| Field | What it says |
|---|---|
| `marks_ns` | the driver's marks. `ready` is when the driver saw Kamailio's Pod Ready |
| `api_stop`, `api_start` | when the manifest was moved, and when the API server was seen gone, or ready on cp |
| `nodes` | for each node, `gone_ns`, the first read of kube-proxy's rules without the API server's endpoint; `back_ns`, the first read after the start that has it again; and `read_before`, the read before that one. On cp also for the EndpointSlice |
| `service` | the first 200 of `/readyz` at the Service address, read on Kamailio's node |
| `calls` | the two rows of SIPp's statistics between which the first new call completed |
| `refused_before_start` | the calls refused with `503 Not Ready` by the time the driver began the start |

- The marks and the reads of `/readyz` are on the lab host's clock, `api_stop` and `api_start` on
  the clock of `g0run`, which runs there too, `nodes` on each node's own clock and `calls` on ua-1's.
  The tool does not correct for a difference between them.
- A read that failed has the state `unread`. While the API server is down every read of the
  EndpointSlice is `unread`, so `gone_ns` can be null there.
- `gaps` names what the run does not show, and `errors` the files that could not be read. With an
  error the exit status is 1, and the other fields still hold.
- The tool does not read `kube-proxy.log`, which says why kube-proxy was late.
  [Known issues](../../../../docs/known-issues.md#new-calls-can-fail-for-a-minute-after-the-api-server-is-back)
  has what such logs showed.
