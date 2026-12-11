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

package g0a

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// QueryFile is where a run keeps the reply to its query of the relay of
// the call caller places, as ngquery wrote it.
func QueryFile(caller string) string { return "ng/query-" + caller + ".bencode" }

// QuerySent returns when the run in dir sent its query of the call
// callID, as query logged it in g0run.log, and false without that line.
func QuerySent(dir, callID string) (time.Time, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "g0run.log"))
	if err != nil {
		return time.Time{}, false
	}
	m := regexp.MustCompile(`query \S+ for ` + regexp.QuoteMeta(callID) + `: sent after (\S+),`).FindSubmatch(b)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, string(m[1]))
	return t, err == nil
}

// QueryAfter is when a run queries its relays, and self-test 4b starts
// its foreign RTP, after the connect.
const QueryAfter = 5 * time.Second

// queryID names the query of a run's relays among its timed steps.
const queryID = "query"

// withQuery is ts with the query of the run's relays at QueryAfter, in
// time order, when d's run queries.
func withQuery(d deps, ts []Timed) []Timed {
	if d.ngquery == "" {
		return ts
	}
	i := slices.IndexFunc(ts, func(in Timed) bool { return in.After > QueryAfter })
	if i < 0 {
		i = len(ts)
	}
	return slices.Insert(slices.Clone(ts), i, Timed{After: QueryAfter, ID: queryID})
}

// queryCalls queries the relay of c, and of the call beside it if any.
func (r *runner) queryCalls(ctx context.Context, c Call) error {
	calls := []Call{c}
	if r.d.beside != nil {
		calls = append(calls, *r.d.beside)
	}
	for _, c := range calls {
		if err := r.query(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

// CallerInvite returns call c's caller's first INVITE to Kamailio on t
// in capture pcap, waiting up to 5 s for it, or until ended is closed.
func CallerInvite(ctx context.Context, pcap string, t topology.Topology, c Call, ended <-chan struct{}) (sipmsg.Message, error) {
	caller, err := t.UA(c.Caller)
	if err != nil {
		return sipmsg.Message{}, err
	}
	callerSIP, kamSIP := netip.AddrPortFrom(caller.IP, t.SIPPort), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
	var inv *sipPacket
	err = follow(ctx, pcap, ended, 5*time.Second, func(udps []capture.UDP) bool {
		inv = callerInvite(udps, callerSIP, kamSIP)
		return inv != nil
	})
	if err != nil {
		return sipmsg.Message{}, fmt.Errorf("no INVITE from %s: %w", callerSIP, err)
	}
	return inv.m, nil
}

// query asks the relay of c about it with ngquery, which the relay's
// container has, in that container: the query does not cross the bridge,
// where it would count as Kamailio's NG. A query that fails is a problem
// of the run, which goes on for its evidence.
func (r *runner) query(ctx context.Context, c Call) error {
	sum, _, err := HashFile(r.d.ngquery)
	if err != nil {
		return r.step("hash ngquery", err)
	}
	r.logf("ngquery %s, sha256 %s", r.d.ngquery, sum)
	inv, err := CallerInvite(ctx, filepath.Join(r.dir, "capture/bridge.pcap"), r.t, c, r.captureEnded)
	if err != nil {
		r.problem(fmt.Sprintf("no Call-ID for the query: %v", err))
		return nil
	}
	id := inv.CallID
	relay, err := r.t.Relay(r.t.Sets[c.Caller])
	if err != nil {
		return r.step("query", err)
	}
	sent := r.d.now()
	// ngquery's three tries of 300 ms hold the run's next step for at most
	// 0.9 s when the relay is silent.
	ng := netip.AddrPortFrom(relay.IP, relay.NGPort).String()
	out, err := r.rt.ExecOutput(ctx, containerName(r.t, relay.Name), "ngquery", "-ng", ng, "-call-id", id, "-timeout", "300ms")
	r.logf("query %s for %s: sent after %s, %d bytes back by %s", relay.Name, id, utc(sent).Format(time.RFC3339Nano),
		len(out), utc(r.d.now()).Format(time.RFC3339Nano))
	if err != nil {
		r.problem(fmt.Sprintf("query %s: %v", relay.Name, err))
		return nil
	}
	file := QueryFile(c.Caller)
	if err := os.MkdirAll(filepath.Join(r.dir, filepath.Dir(file)), 0o755); err != nil {
		return r.step("write "+file, err)
	}
	return r.step("write "+file, os.WriteFile(filepath.Join(r.dir, file), out, 0o644))
}
