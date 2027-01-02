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
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// behindNAT is the SIP at the bridge of a call from ua-a, at 10.77.1.21
// behind a NAT that gives its port 5060 as 40123, which ua-b ends. Its INVITE
// is at 0 to 3, its BYE at 4 to 7.
func behindNAT() []capture.UDP {
	outer := netip.MustParseAddrPort("10.77.0.21:40123")
	var out []capture.UDP
	add := func(src, dst netip.AddrPort, start, cseq, contact string) {
		out = append(out, capture.UDP{At: time.Date(2027, 1, 2, 4, 0, len(out), 0, time.UTC), Src: src, Dst: dst,
			Payload: fmt.Appendf(nil, "%s\r\nCSeq: %s\r\nContact: <sip:%s>\r\n\r\n", start, cseq, contact)})
	}
	const inv, inner, bye = "INVITE sip:ua-b@10.77.0.22 SIP/2.0", "ua-a@10.77.1.21:5060", "BYE sip:ua-a@10.77.1.21:5060 SIP/2.0"
	add(outer, kam, inv, "1 INVITE", inner)
	add(kam, uaB, inv, "1 INVITE", inner+";alias=10.77.0.21~40123~1")
	add(uaB, kam, "SIP/2.0 200 OK", "1 INVITE", "ua-b@10.77.0.22:5060")
	add(kam, outer, "SIP/2.0 200 OK", "1 INVITE", "ua-b@10.77.0.22:5060")
	add(uaB, kam, bye, "7 BYE", "ua-b@10.77.0.22:5060")
	add(kam, outer, bye, "7 BYE", "ua-b@10.77.0.22:5060")
	add(outer, kam, "SIP/2.0 200 OK", "7 BYE", inner)
	add(kam, uaB, "SIP/2.0 200 OK", "7 BYE", inner)
	return out
}

func TestByeThroughNAT(t *testing.T) {
	// drop leaves out the datagrams from i to j.
	drop := func(i, j int) func([]capture.UDP) []capture.UDP {
		return func(us []capture.UDP) []capture.UDP { return slices.Delete(us, i, j) }
	}
	cut := capture.Stats{IncompleteTail: true}
	for _, tc := range []struct {
		name string
		edit func([]capture.UDP) []capture.UDP
		st   capture.Stats
		want runjson.JudgmentResult
		in   []string // the reasons
	}{
		{"through", drop(0, 0), capture.Stats{}, "holds", nil},
		{"no alias", func(us []capture.UDP) []capture.UDP {
			edit(us[1:2], ";alias=10.77.0.21~40123~1", "")
			return us
		}, capture.Stats{}, "fail", []string{"without"}},
		{"no alias, in a cut capture", func(us []capture.UDP) []capture.UDP {
			edit(us[1:2], ";alias=10.77.0.21~40123~1", "")
			return us
		}, cut, "fail", []string{"without", "inside a record"}},
		{"the alias of the port inside", func(us []capture.UDP) []capture.UDP {
			edit(us[1:2], "~40123~", "~5060~")
			return us
		}, capture.Stats{}, "fail", []string{"without"}},
		{"the BYE goes elsewhere", func(us []capture.UDP) []capture.UDP {
			us[5].Dst = netip.MustParseAddrPort("10.77.1.21:5060")
			return slices.Delete(us, 6, 8)
		}, capture.Stats{}, "fail", []string{"got no answer from the caller", "got no answer to the callee"}},
		{"the BYE goes elsewhere, in a cut capture", drop(5, 8), cut, "void", []string{"inside a record"}},
		{"408 for the BYE", func(us []capture.UDP) []capture.UDP {
			edit(us[7:8], "200 OK", "408 Request Timeout")
			return slices.Delete(us, 5, 7)
		}, capture.Stats{}, "fail", []string{"got no answer from the caller", "got 408 to the callee"}},
		{"408 for the BYE, in a cut capture", func(us []capture.UDP) []capture.UDP {
			edit(us[7:8], "200 OK", "408 Request Timeout")
			return slices.Delete(us, 5, 7)
		}, cut, "fail", []string{"got 408 to the callee", "inside a record"}},
		{"481 from the caller", func(us []capture.UDP) []capture.UDP {
			edit(us[6:8], "200 OK", "481 Call/Transaction Does Not Exist")
			return us
		}, capture.Stats{}, "fail", []string{"got 481 from the caller", "got 481 to the callee"}},
		{"the caller hangs up", func(us []capture.UDP) []capture.UDP {
			us[4].Src, us[5].Dst, us[6].Src, us[7].Dst = us[5].Dst, uaB, uaB, us[5].Dst
			return us
		}, capture.Stats{}, "void", []string{"the callee sent no BYE"}},
		{"no INVITE to the callee", drop(1, 8), capture.Stats{}, "void", []string{"sent the callee no INVITE", "sent no BYE"}},
		{"no SIP", drop(0, 8), capture.Stats{}, "void", []string{"no INVITE from 10.77.0.21"}},
	} {
		hops, err := natHops(tc.edit(behindNAT()), topology.G0b(), kam)
		var voids []string
		if err != nil {
			voids = []string{err.Error()}
		}
		o := byeThroughNAT(hops, tc.st, voids)
		why := fmt.Sprint(o.Reasons)
		if o.Result != tc.want || slices.ContainsFunc(tc.in, func(s string) bool { return !strings.Contains(why, s) }) || tc.in == nil && len(o.Reasons) > 0 {
			t.Errorf("%s: %s %s, want %s with %q", tc.name, o.Result, why, tc.want, tc.in)
		}
	}
}

// NATJudgments adds the callee's BYE to Judgments, and voids it when the
// bridge capture is not whole or cannot be read.
func TestNATJudgments(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost int // frames of the capture
		top  string
		want string
	}{
		{"whole", 0, "", "nat-callee-bye packets holds [bridge-pcap] []"},
		{"a frame lost", 1, "", "nat-callee-bye packets void [bridge-pcap] [observation-requirement/nat-callee-bye: tcpdump captured"},
		{"no topology", 0, "{", "nat-callee-bye packets void [bridge-pcap] [observation-requirement/nat-callee-bye: topology.json"},
	} {
		dir, us := passing().write(t), behindNAT()
		call := filepath.Join(dir, "call")
		top, err := json.Marshal(topology.G0b())
		if tc.top != "" {
			top = []byte(tc.top)
		}
		if err := errors.Join(err, os.MkdirAll(filepath.Join(call, "capture"), 0o755), os.WriteFile(filepath.Join(call, "topology.json"), top, 0o644)); err != nil {
			t.Fatal(err)
		}
		pcaptest.WriteUDP(t, filepath.Join(call, "capture/bridge.pcap"), us)
		r := m15Run(runjson.Verdict{}, len(us)+tc.lost)
		plain, files, err := Judgments(dir, call, r.Start, r.End)
		js, gotFiles, jerr := NATJudgments(dir, call, r)
		if err := errors.Join(err, jerr); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(files) == 0 || !slices.Equal(gotFiles, files) || len(js) != len(plain)+1 {
			t.Fatalf("%s: %d judgments and files %v, want one more than %d and %v", tc.name, len(js), gotFiles, len(plain), files)
		}
		j := js[len(plain)]
		if got := fmt.Sprintf("%s %s %s %s %s", j.ID, j.Kind, j.Result, j.Evidence, j.Reasons); !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
