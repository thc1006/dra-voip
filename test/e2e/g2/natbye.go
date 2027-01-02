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

package g2

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// natBye is the kind of N01's and N02's observation.
const natBye = "nat-callee-bye"

// NATJudgments are Judgments of r, the formal run of N01 or N02 in call,
// with that of byeThroughNAT.
func NATJudgments(dir, call string, r runjson.Run) ([]runjson.Judgment, []runjson.File, error) {
	js, files, err := Judgments(dir, call, r.Start, r.End)
	if err != nil {
		return nil, nil, err
	}
	hops, st, voids, err := bridgeHops(call, r, natHops)
	if err != nil {
		voids = []string{err.Error()}
	}
	return append(js, Observed(byeThroughNAT(hops, st, voids), "packets", r, "bridge-pcap")), files, nil
}

// natHops is the splitter for a caller at the port that its NAT gave its first
// INVITE.
func natHops(udps []capture.UDP, t topology.Topology, k netip.AddrPort) ([2]sipHop, error) {
	caller, err := t.UA(PathCall.Caller)
	if err != nil {
		return [2]sipHop{}, err
	}
	i := slices.IndexFunc(udps, func(u capture.UDP) bool {
		return u.Src.Addr() == caller.IP && u.Dst == k && strings.HasPrefix(string(u.Payload), "INVITE ")
	})
	if i < 0 {
		return [2]sipHop{}, fmt.Errorf("the capture has no INVITE from %s", caller.IP)
	}
	return hopsAt(udps, t, k, udps[i].Src.Port())
}

// byeThroughNAT judges that Kamailio reaches a caller behind a NAT inside
// the dialog, on the hops of a call, the caller's first and seen outside the
// NAT, read with st: the Contact that the callee gets has the alias of the
// caller's address there, and the callee's BYE goes to that address and both
// UAs' hops have its 200. It is void for voids, when the capture may have
// missed a message, and when the callee was sent no INVITE or sent no BYE.
func byeThroughNAT(hops [2]sipHop, st capture.Stats, voids []string) g1.Observation {
	voids = append(voids, lost(st)...)
	whole := len(voids) == 0
	var fails []string
	txns := [2][]txn{transactions(hops[0]), transactions(hops[1])}
	find := func(method string, fromUA bool) (txn, bool) {
		i := slices.IndexFunc(txns[1], func(t txn) bool { return t.method() == method && t.fromUA == fromUA })
		if i < 0 {
			return txn{}, false
		}
		return txns[1][i], true
	}

	ua := hops[0].ua
	alias := fmt.Sprintf(";alias=%s~%d~1", ua.Addr(), ua.Port())
	if inv, ok := find("INVITE", false); !ok {
		voids = append(voids, "Kamailio sent the callee no INVITE")
	} else if got := inv.req.Get("contact"); !strings.Contains(got, alias) {
		fails = append(fails, fmt.Sprintf("the callee's INVITE has the Contact %q, without %q", got, alias))
	}

	bye, ok := find("BYE", true)
	if !ok {
		return g1.NewObservation(natBye, fails, append(voids, "the callee sent no BYE"))
	}
	// What is not in the capture is a failure only if the capture is whole.
	p := relayed(bye, hops, txns)
	for _, x := range []struct {
		code, where string
	}{{p.code(), "from the caller at " + ua.String()}, {bye.code(), "to the callee"}} {
		switch {
		case x.code == "200":
		case x.code != "":
			fails = append(fails, fmt.Sprintf("the callee's BYE at %s got %s %s, not 200", bye.at.UTC().Format(time.TimeOnly), x.code, x.where))
		case whole:
			fails = append(fails, fmt.Sprintf("the callee's BYE at %s got no answer %s", bye.at.UTC().Format(time.TimeOnly), x.where))
		}
	}
	return g1.NewObservation(natBye, fails, voids)
}
