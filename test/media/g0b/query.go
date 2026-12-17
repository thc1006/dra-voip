/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package g0b

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// queryLog is the run's log of its queries, named as G0a's run log.
const queryLog = "g0run.log"

// queryID names the query of a run's relays among its timed steps.
const queryID = "query"

// queryRelay asks the relay of call c, of Call-ID callID, about it with
// the ngquery in tools on the relay's VM, and keeps the reply in the
// call's g0a.QueryFile. Sent on that VM, the query does not cross the lab
// bridge, where it would count as Kamailio's NG. Three tries of 300 ms
// hold the run's next step for at most 0.9 s. It logs when it sent the
// query to queryLog, where g0a.QuerySent reads it. On the G2 path the
// relay is the one Kamailio chose.
func queryRelay(ctx context.Context, d Deps, rc RunContext, tools string, c g0a.Call, callID string) error {
	relay, err := d.Topology.Relay(d.Topology.Sets[c.Caller])
	var keys []string
	if d.G2 {
		relay, keys, err = gateQuery(rc, d.Topology, c)
	}
	if err != nil {
		return err
	}
	vm, err := d.Lab.HostOf(relay.Name)
	if err != nil {
		return err
	}
	ng := netip.AddrPortFrom(relay.IP, relay.NGPort).String()
	sent := d.Now()
	out, err := d.vm(ctx, vm.Name, slices.Concat([]string{path.Join(tools, "ngquery"), "-ng", ng, "-call-id", callID, "-timeout", "300ms"}, keys)...)
	f, lerr := os.OpenFile(filepath.Join(rc.Dir, queryLog), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if lerr == nil {
		_, lerr = fmt.Fprintf(f, "%s query %s for %s: sent after %s, %d bytes back\n", d.Now().UTC().Format(time.RFC3339Nano),
			relay.Name, callID, sent.UTC().Format(time.RFC3339Nano), len(out))
		lerr = errors.Join(lerr, f.Close())
	}
	if err != nil {
		return errors.Join(fmt.Errorf("query %s: %w", relay.Name, err), lerr)
	}
	if lerr != nil {
		return lerr
	}
	file := filepath.Join(rc.Dir, g0a.QueryFile(c.Caller))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, out, 0o644)
}

// gateQuery returns the relay on t that Kamailio sent call c's offer to,
// as the bridge capture of run rc shows so far, and ngquery's -key
// arguments of a query its gate takes: the offer's from-tag and dra-*
// keys, with a request ID of the run's own. A gate ends on a query of a
// call it never saw, so only the chosen relay is asked.
func gateQuery(rc RunContext, t topology.Topology, c g0a.Call) (topology.Relay, []string, error) {
	udps, _, err := capture.ReadUDP(filepath.Join(rc.Dir, "capture", "bridge.pcap"))
	if err != nil {
		return topology.Relay{}, nil, err
	}
	relay, offer, err := g0a.ChosenRelay(udps, t, c)
	if err != nil {
		return topology.Relay{}, nil, err
	}
	keys, err := queryKeys(offer, rc.RunID+"-query-"+c.Caller)
	if err != nil {
		return topology.Relay{}, nil, fmt.Errorf("the offer to %s: %w", relay.Name, err)
	}
	return relay, keys, nil
}

// queryKeys are ngquery's -key arguments of a query with the from-tag and
// dra-* keys of offer and request ID id.
func queryKeys(offer map[string]string, id string) ([]string, error) {
	var keys []string
	for _, k := range []string{"from-tag", "dra-proto", "dra-claim-uid", "dra-relay-epoch"} {
		if offer[k] == "" {
			return nil, fmt.Errorf("no %s", k)
		}
		keys = append(keys, "-key", k+"="+offer[k])
	}
	return append(keys, "-key", "dra-request-id="+id), nil
}
