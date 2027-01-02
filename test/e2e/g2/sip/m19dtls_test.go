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

package sip

import (
	"bytes"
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

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// refusedRun is ng15Run up to its second re-INVITE, with no rollback, the
// relay's ok to each restore request, the first re-INVITE as ua-a sent it and
// its refusal as ua-a got it, and the call's ID.
func refusedRun(t *testing.T) (Run, string) {
	t.Helper()
	r, queries, _ := ng15Run(t)
	id, gate := queries[0].CallID, netip.MustParseAddrPort(queries[0].Relay)
	drop(&r, func(u capture.UDP) bool {
		return bytes.Contains(u.Payload, []byte(" 3 INVITE")) || bytes.Contains(u.Payload, []byte(requestPrefix(id, 3))) || bytes.Contains(u.Payload, []byte(rollbackCall))
	})
	for _, u := range r.Bridge {
		if cookie, rest, _ := bytes.Cut(u.Payload, []byte(" ")); bytes.Contains(rest, []byte("c-v1-x")) {
			r = withUDP(r, u.At.Add(time.Millisecond), capture.UDP{Src: gate, Dst: kamNG, Payload: append(slices.Clone(cookie), " d6:result2:oke"...)})
		}
	}
	offered, refused := holding(r, requestPrefix(id, 2)), holding(r, "488 Not")
	return withSIP(withSIP(r, refused.Add(time.Millisecond), kamSIP, uaASIP, "SIP/2.0 488 Not Acceptable Here", "2 INVITE", id),
		offered.Add(-time.Millisecond), uaASIP, kamSIP, "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0", "2 INVITE", id), id
}

// holding is when the first datagram of r with what came.
func holding(r Run, what string) time.Time {
	return r.Bridge[slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(what)) })].At
}

// withSIP is r with a SIP message of call id at at.
func withSIP(r Run, at time.Time, src, dst netip.AddrPort, start, cseq, id string) Run {
	u := sipDatagram(0, src, dst, start, cseq, "")
	u.Payload = bytes.Replace(u.Payload, []byte("m13"), []byte(id), 1)
	return withUDP(r, at, u)
}

// withUDP is r with u at at.
func withUDP(r Run, at time.Time, u capture.UDP) Run {
	u.At = at
	r.Bridge = append(slices.Clone(r.Bridge), u)
	slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	return r
}

// pathRun writes of the path run r what readRefused reads.
func pathRun(t *testing.T, r Run) (dir, call string) {
	t.Helper()
	dir = t.TempDir()
	call = filepath.Join(dir, "call")
	top, err := json.Marshal(r.Topology)
	if err := errors.Join(err, os.MkdirAll(filepath.Join(call, "capture"), 0o755), os.WriteFile(filepath.Join(call, "topology.json"), top, 0o644)); err != nil {
		t.Fatal(err)
	}
	pcaptest.WriteUDP(t, filepath.Join(call, "capture", "bridge.pcap"), r.Bridge)
	return dir, call
}

// The run passes only if ua-b refused the one re-INVITE and the relay took
// the restore. What a capture that is not whole lacks voids it.
func TestReadRefused(t *testing.T) {
	t.Parallel()
	good, id := refusedRun(t)
	// edit puts to for from in the datagrams with what.
	edit := func(what, from, to string) func(Run) Run {
		return func(r Run) Run {
			for i, u := range r.Bridge {
				if bytes.Contains(u.Payload, []byte(what)) {
					r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte(from), []byte(to), 1)
				}
			}
			return r
		}
	}
	gone := func(what string) func(Run) Run {
		return func(r Run) Run {
			drop(&r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(what)) })
			return r
		}
	}
	same := func(r Run) Run { return r }
	// toGate adds payload, sent as the restore's offer 1 ms after it.
	toGate := func(r Run, payload []byte) Run {
		u := r.Bridge[slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("-xo")) })]
		u.Payload = payload
		return withUDP(r, u.At.Add(time.Millisecond), u)
	}
	for _, tc := range []struct {
		name string
		edit func(Run) Run
		cut  string // the part of the bridge capture's health that is not OK
		gone string // a file that is missing
		want string
		why  string
	}{
		{"restored", same, "", "", "holds", ""},
		{"relays in another order", func(r Run) Run {
			r.Topology.Relays = slices.Clone(r.Topology.Relays)
			slices.Reverse(r.Topology.Relays)
			return r
		}, "", "", "holds", ""},
		{"no re-INVITE", func(r Run) Run { return gone(requestPrefix(id, 2))(gone(" 2 INVITE")(r)) }, "", "", "void", "no re-INVITE"},
		{"two re-INVITEs", func(r Run) Run {
			return withSIP(r, holding(r, "488 Not").Add(time.Second), uaASIP, kamSIP, "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0", "3 INVITE", id)
		}, "", "", "fail", "2 re-INVITEs"},
		{"a rollback too", func(r Run) Run {
			return toGate(r, ngDatagram(1, kamNG, kamNG, "command", "query", "call-id", rollbackCall+id).Payload)
		}, "", "", "fail", "asked the relay for a rollback"},
		{"another SDP restored", edit("-xo", "m=audio", "m=video"), "", "", "fail", "has not the SDP"},
		{"a refused restore", edit(" d6:result2:ok", "2:ok", "5:error"), "", "", "fail", `with "error", want ok`},
		{"a restore without a reply", gone(" d6:result2:ok"), "", "", "fail", "no reply of the relay"},
		{"a restore without its answer", gone("-xa"), "", "", "fail", "no answer"},
		{"no restore", gone("c-v1-x"), "", "", "fail", "no offer"},
		{"no restore, capture not ready", gone("c-v1-x"), "ready", "", "void", "no offer"},
		{"no restore, capture cut", gone("c-v1-x"), "stop", "", "void", "no offer"},
		{"no restore, capture dropped", gone("c-v1-x"), "drops", "", "void", "no offer"},
		{"no restore, another capture whole", gone("c-v1-x"), "name", "", "void", "no offer"},
		{"junk to the gate", func(r Run) Run { return toGate(r, []byte("junk")) }, "", "", "void", "the bridge capture"},
		{"no answer", gone("488 Not"), "", "", "fail", "ua-b sent no final response"},
		{"refused by Kamailio itself", func(r Run) Run {
			drop(&r, func(u capture.UDP) bool { return u.Src == uaBSIP && bytes.Contains(u.Payload, []byte("488 Not")) })
			return r
		}, "", "", "fail", "ua-b sent no final response"},
		{"no answer to ua-a", func(r Run) Run {
			drop(&r, func(u capture.UDP) bool { return u.Dst == uaASIP && bytes.Contains(u.Payload, []byte("488 Not")) })
			return r
		}, "", "", "fail", "ua-a got no final response"},
		{"accepted", edit("488 Not", "488 Not", "200 Not"), "", "", "fail", "ua-b sent 200"},
		{"no topology.json", same, "", "call/topology.json", "void", "topology.json"},
		{"no bridge.pcap", same, "", "call/capture/bridge.pcap", "void", "bridge.pcap"},
	} {
		r := good
		r.Bridge = slices.Clone(good.Bridge)
		dir, call := pathRun(t, tc.edit(r))
		if tc.gone != "" {
			if err := os.Remove(filepath.Join(dir, tc.gone)); err != nil {
				t.Fatal(err)
			}
		}
		h := runjson.CaptureHealth{Capture: "bridge"}
		h.Ready.OK, h.Stop.OK, h.Drops.OK = tc.cut != "ready", tc.cut != "stop", tc.cut != "drops"
		if tc.cut == "name" {
			h.Capture = "tap-lm-ua-1"
		}
		o := readRefused(dir, call, runjson.Run{CaptureHealth: []runjson.CaptureHealth{h}})
		if string(o.Result) != tc.want || !strings.Contains(fmt.Sprint(o.Reasons), tc.why) {
			t.Errorf("%s: %s %q, want %s for %q", tc.name, o.Result, o.Reasons, tc.want, tc.why)
		}
	}
}

// A run of M19's dtls keeps the path's judgments, and path-restore rests on
// the bridge capture.
func TestRestoredJudgments(t *testing.T) {
	t.Parallel()
	good, _ := refusedRun(t)
	dir, call := pathRun(t, good)
	r := runjson.Run{Files: []runjson.File{{ID: "bridge-pcap"}}}
	path, _, err := g2.Judgments(dir, call, r.Start, r.End)
	js, _, jerr := RestoredJudgments(dir, call, r)
	if err != nil || jerr != nil || len(path) == 0 || len(js) != len(path)+1 {
		t.Fatalf("%d judgments, %v, of a path run with %d, %v", len(js), jerr, len(path), err)
	}
	for i, j := range path {
		if js[i].ID != j.ID {
			t.Errorf("judgment %d is %s, want the path's %s", i, js[i].ID, j.ID)
		}
	}
	if j := js[len(path)]; j.ID != "path-restore" || j.Kind != "path" || !slices.Equal(j.Evidence, []runjson.ID{"bridge-pcap"}) {
		t.Errorf("%s of kind %s on %q, want path-restore of kind path on bridge-pcap", j.ID, j.Kind, j.Evidence)
	}
}
