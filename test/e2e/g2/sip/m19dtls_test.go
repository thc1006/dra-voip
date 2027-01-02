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

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// refusedRun is m19Run up to its second re-INVITE, with the first as ua-a
// sent it and its refusal as ua-a got it, and the call's ID.
func refusedRun(t *testing.T) (Run, string) {
	t.Helper()
	r, queries, _ := m19Run(t)
	id := queries[0].CallID
	drop(&r, func(u capture.UDP) bool {
		return bytes.Contains(u.Payload, []byte(" 3 INVITE")) || bytes.Contains(u.Payload, []byte(requestPrefix(id, 3)))
	})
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

// pathRun writes of the path run r what readRefused reads, with log as the
// log of the call's relay, whose name it returns.
func pathRun(t *testing.T, r Run, log string) (dir, call, relay string) {
	t.Helper()
	dir = t.TempDir()
	call = filepath.Join(dir, "call")
	relay = r.Topology.Relays[slices.IndexFunc(r.Topology.Relays, func(x topology.Relay) bool { return x.SetID == r.Topology.Sets["ua-a"] })].Name
	top, err := json.Marshal(r.Topology)
	re, rerr := json.Marshal(v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Epoch: "ep-1"}})
	if err := errors.Join(err, rerr, os.MkdirAll(filepath.Join(call, "capture"), 0o755), os.MkdirAll(filepath.Join(dir, "summary"), 0o755),
		os.WriteFile(filepath.Join(call, "topology.json"), top, 0o644), os.WriteFile(filepath.Join(dir, "relayepoch.json"), re, 0o644),
		os.WriteFile(filepath.Join(dir, "summary", "relay-"+relay+".log"), []byte(log), 0o644)); err != nil {
		t.Fatal(err)
	}
	pcaptest.WriteUDP(t, filepath.Join(call, "capture", "bridge.pcap"), r.Bridge)
	return dir, call, relay
}

// The run passes only if ua-b refused the one re-INVITE and the relay
// rolled it back. What a capture that is not whole lacks voids it.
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
	toGate := func(r Run, payload []byte) Run {
		u := r.Bridge[slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })]
		u.Payload = payload
		return withUDP(r, u.At.Add(time.Millisecond), u)
	}
	rolled := m19Log(id, "1")
	for _, tc := range []struct {
		name string
		edit func(Run) Run
		log  string
		cut  string // the part of the bridge capture's health that is not OK
		gone string // a file that is missing
		want string
		why  string
	}{
		{"rolled back", same, rolled, "", "", "holds", ""},
		{"relays in another order", func(r Run) Run {
			r.Topology.Relays = slices.Clone(r.Topology.Relays)
			slices.Reverse(r.Topology.Relays)
			return r
		}, rolled, "", "", "holds", ""},
		{"nothing to roll back", same, m19Log(id, "0"), "", "", "fail", "rolled-back 0"},
		{"a rollback not logged", same, m19Log(id), "", "", "fail", "logged no rollback"},
		{"no log", same, "", "", "", "void", "the relay's log"},
		{"another epoch's log", same, strings.Replace(rolled, "ep-1", "ep-2", 1), "", "", "void", "epoch ep-1"},
		{"no re-INVITE", func(r Run) Run { return gone(requestPrefix(id, 2))(gone(" 2 INVITE")(r)) }, m19Log(id), "", "", "void", "no re-INVITE"},
		{"two re-INVITEs rolled back", func(r Run) Run {
			full, _, _ := m19Run(t)
			second := holding(full, requestPrefix(id, 3))
			for _, u := range full.Bridge {
				if bytes.Contains(u.Payload, []byte(" 3 INVITE")) || bytes.Contains(u.Payload, []byte(requestPrefix(id, 3))) {
					r = withUDP(r, u.At, u)
				}
			}
			r = withSIP(r, second.Add(-time.Millisecond), uaASIP, kamSIP, "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0", "3 INVITE", id)
			return withSIP(r, second.Add(time.Second), kamSIP, uaASIP, "SIP/2.0 491 Request Pending", "3 INVITE", id)
		}, m19Log(id, "1", "1"), "", "", "fail", "2 re-INVITEs"},
		{"no track-state", edit("-ro", "11:track-state", "5:other"), rolled, "", "", "fail", "no flag track-state"},
		{"a restore after the rollback", func(r Run) Run {
			q := ngDatagram(1, kamNG, kamNG, "command", "offer", "call-id", id, "dra-request-id", requestPrefix(id, 2)+"c-xo")
			return toGate(r, q.Payload)
		}, rolled, "", "", "fail", "restored"},
		{"a rollback before the offer", func(r Run) Run {
			i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
			u := r.Bridge[i]
			r.Bridge = slices.Delete(slices.Clone(r.Bridge), i, i+1)
			return withUDP(r, holding(r, requestPrefix(id, 2)).Add(-time.Millisecond), u)
		}, rolled, "", "", "fail", "before its offer"},
		{"no rollback", gone(rollbackCall), rolled, "", "", "fail", "no query"},
		{"no rollback, capture not ready", gone(rollbackCall), rolled, "ready", "", "void", "no query"},
		{"no rollback, capture cut", gone(rollbackCall), rolled, "stop", "", "void", "no query"},
		{"no rollback, capture dropped", gone(rollbackCall), rolled, "drops", "", "void", "no query"},
		{"no rollback, another capture whole", gone(rollbackCall), rolled, "name", "", "void", "no query"},
		{"junk to the gate", func(r Run) Run { return toGate(r, []byte("junk")) }, rolled, "", "", "void", "the bridge capture"},
		{"junk for the rollback", func(r Run) Run { return gone(rollbackCall)(toGate(r, []byte("junk"))) }, rolled, "", "", "void", "no query"},
		{"no answer", gone("488 Not"), rolled, "", "", "fail", "ua-b sent no final response"},
		{"refused by Kamailio itself", func(r Run) Run {
			drop(&r, func(u capture.UDP) bool { return u.Src == uaBSIP && bytes.Contains(u.Payload, []byte("488 Not")) })
			return r
		}, rolled, "", "", "fail", "ua-b sent no final response"},
		{"no answer to ua-a", func(r Run) Run {
			drop(&r, func(u capture.UDP) bool { return u.Dst == uaASIP && bytes.Contains(u.Payload, []byte("488 Not")) })
			return r
		}, rolled, "", "", "fail", "ua-a got no final response"},
		{"accepted", edit("488 Not", "488 Not", "200 Not"), rolled, "", "", "fail", "ua-b sent 200"},
		{"no topology.json", same, rolled, "", "call/topology.json", "void", "topology.json"},
		{"no bridge.pcap", same, rolled, "", "call/capture/bridge.pcap", "void", "bridge.pcap"},
		{"no relayepoch.json", same, rolled, "", "relayepoch.json", "void", "epoch"},
		{"no relayepoch.json, nothing to roll back", same, m19Log(id, "0"), "", "relayepoch.json", "fail", "rolled-back 0"},
	} {
		r := good
		r.Bridge = slices.Clone(good.Bridge)
		r = tc.edit(r)
		dir, call, relay := pathRun(t, r, tc.log)
		if tc.gone != "" {
			if err := os.Remove(filepath.Join(dir, tc.gone)); err != nil {
				t.Fatal(err)
			}
			if tc.gone != "relayepoch.json" {
				relay = "" // not known
			}
		}
		h := runjson.CaptureHealth{Capture: "bridge"}
		h.Ready.OK, h.Stop.OK, h.Drops.OK = tc.cut != "ready", tc.cut != "stop", tc.cut != "drops"
		if tc.cut == "name" {
			h.Capture = "tap-lm-ua-1"
		}
		o, name := readRefused(dir, call, runjson.Run{CaptureHealth: []runjson.CaptureHealth{h}})
		if string(o.Result) != tc.want || name != relay || !strings.Contains(fmt.Sprint(o.Reasons), tc.why) {
			t.Errorf("%s: %s %q of %q, want %s for %q of %q", tc.name, o.Result, o.Reasons, name, tc.want, tc.why, relay)
		}
	}
}

// A run of M19's dtls keeps the path's judgments, and path-rollback rests on
// the bridge capture, the relay's epoch and its log.
func TestRolledBackJudgments(t *testing.T) {
	t.Parallel()
	good, id := refusedRun(t)
	dir, call, relay := pathRun(t, good, m19Log(id, "1"))
	r := runjson.Run{Files: []runjson.File{{ID: "bridge-pcap"}}}
	path, _, err := g2.Judgments(dir, call, r.Start, r.End)
	js, _, jerr := RolledBackJudgments(dir, call, r)
	if err != nil || jerr != nil || len(path) == 0 || len(js) != len(path)+1 {
		t.Fatalf("%d judgments, %v, of a path run with %d, %v", len(js), jerr, len(path), err)
	}
	for i, j := range path {
		if js[i].ID != j.ID {
			t.Errorf("judgment %d is %s, want the path's %s", i, js[i].ID, j.ID)
		}
	}
	j := js[len(path)]
	if want := []runjson.ID{"bridge-pcap", "g2-relayepoch", runjson.ID("g2-" + relay + "-log")}; j.ID != "path-rollback" || j.Kind != "path" || !slices.Equal(j.Evidence, want) {
		t.Errorf("%s of kind %s on %q, want path-rollback of kind path on %q", j.ID, j.Kind, j.Evidence, want)
	}
}
