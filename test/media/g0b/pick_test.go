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
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// The recorded call went through relay-1 and the caller's set is relay-2's.
// When the bridge capture lacks relay-1's NG replies, the call's SDPs are
// void, not judged on relay-2, unless a step of the call had read the choice.
// In M20 stop-relay ua-c's call goes through relay-2, and only its SDPs are
// void when that choice is lost.
func TestAnalyzeG2LostReply(t *testing.T) {
	relays := topology.G0b().Relays
	for _, tc := range []struct {
		it          baseline.Item
		early, late []topology.Relay // whose replies are lost before the step, or after it
		want        []judge.Result   // of each call's SDPs
	}{
		{baseline.Item{CaseID: "M01"}, nil, nil, []judge.Result{judge.Holds}},
		{baseline.Item{CaseID: "M01"}, nil, relays[:1], []judge.Result{judge.Void}},
		{baseline.Item{CaseID: "M20", Variant: "port-block"}, nil, relays[:1], []judge.Result{judge.Holds}},
		{baseline.Item{CaseID: "T5", Variant: "stop-relay"}, nil, relays[:1], []judge.Result{judge.Holds}},
		{baseline.Item{CaseID: "M20", Variant: "stop-relay"}, nil, nil, []judge.Result{judge.Holds, judge.Holds}},
		{baseline.Item{CaseID: "M20", Variant: "stop-relay"}, nil, relays, []judge.Result{judge.Holds, judge.Holds}},
		{baseline.Item{CaseID: "M20", Variant: "stop-relay"}, relays[1:], relays[:1], []judge.Result{judge.Holds, judge.Void}},
	} {
		name := fmt.Sprintf("%s %s, replies of %d and %d relays lost", tc.it.CaseID, tc.it.Variant, len(tc.early), len(tc.late))
		d, rc := recordedG2(t, tc.it)
		if len(tc.want) > 1 {
			addSecondCall(t, rc.Dir, "10.77.0.12")
		}
		bridge := filepath.Join(rc.Dir, "capture/bridge.pcap")
		for _, relay := range tc.early {
			dropNGReplies(t, bridge, relay)
		}
		switch tc.it.Variant {
		case "port-block":
			if _, err := (labOps{d}).blockOnPick(rc, m01, g0a.Timed{Kind: "port-block"}); err != nil {
				t.Fatal(err)
			}
		case "stop-relay":
			// It knows the first call's relay, then finds no Pod.
			if _, err := watchPick(t.Context(), d, rc, m01, time.Second); err == nil || !strings.Contains(err.Error(), "Pods of relay relay-1") {
				t.Fatalf("watchPick() without a Pod = %v, want that relay-1 has none", err)
			}
		}
		for _, relay := range tc.late {
			dropNGReplies(t, bridge, relay)
		}
		if err := (labOps{d}).chooseRelay(rc, m01); (err != nil) != slices.Contains(tc.want, judge.Void) {
			t.Errorf("%s: chooseRelay() = %v", name, err)
		}
		res, err := analyzeItem(rc.Dir, tc.it, rc.Item.Oracle)
		if err != nil {
			t.Fatal(err)
		}
		var got, want []judge.Result
		for _, j := range res.Seen.Judgments {
			if j.Kind == judge.SDP {
				got = append(got, j.Result)
			}
		}
		for _, w := range tc.want {
			want = append(want, w, w)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: sdps %q, want %q", name, got, want)
		}
	}
}

// recordedG2 is a run of it on the G2 path with the recorded call through
// relay-1, moved in time so that the injection in run.json is in its middle.
// The caller's set is relay-2's, and that of ua-c relay-1's. No relay has a
// Pod.
func recordedG2(t *testing.T, it baseline.Item) (Deps, RunContext) {
	t.Helper()
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../runjson/testdata/g0b-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: it, Oracle: p}}
	if err := os.CopyFS(rc.Dir, os.DirFS(recordedM01)); err != nil {
		t.Fatal(err)
	}
	// The recorded call has another Call-ID than the run's.
	writeFile(t, filepath.Join(rc.Dir, "run.json"), strings.ReplaceAll(string(b), "a19b3c@ua-a", "LUHlm1gOWpCN4Vz8NeM4LqwBasonmXYQ"))
	r := readRun(t, rc.Dir)
	slices.Reverse(r.Directions) // the caller's first
	writeRun(t, rc.Dir, r)
	writeFile(t, filepath.Join(rc.Dir, g0a.G2Cfg), "")
	f := newLabFake(t)
	f.answer = func(string, []string) (string, error, bool) { return "", nil, true }
	d := testDeps(t, f)
	d.G2 = true
	relays := d.Topology.Relays
	d.Topology.Sets = map[string]int{"ua-a": relays[1].SetID, "ua-c": relays[0].SetID}
	if err := lab.WriteRecord(filepath.Join(rc.Dir, ownTopologyFile), d.Topology); err != nil {
		t.Fatal(err)
	}
	udps, _, err := capture.ReadUDP(filepath.Join(rc.Dir, "capture", "bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	_, connect, bye, _ := g0a.CallTimes(udps, d.Topology, m01)
	shift := r.Injections[0].EMinMain.Sub(connect.Add(bye.Sub(connect) / 2))
	editPCAPs(t, rc.Dir, func(at *time.Time, data []byte) [][]byte {
		*at = at.Add(shift)
		return [][]byte{data}
	})
	return d, rc
}

func readRun(t *testing.T, dir string) runjson.Run {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func writeRun(t *testing.T, dir string, r runjson.Run) {
	t.Helper()
	var out bytes.Buffer
	if err := r.Encode(&out); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "run.json"), out.String())
}

// addSecondCall adds to the recorded run in dir the same call again, from
// ua-c to ua-d through the relay at IP relay, on relay ports 100 higher.
func addSecondCall(t *testing.T, dir, relay string) {
	t.Helper()
	second := strings.NewReplacer("ua-a", "ua-c", "ua-b", "ua-d", "10.77.0.21", "10.77.0.23", "10.77.0.22", "10.77.0.24", "10.77.0.11", relay,
		"\x0a\x4d\x00\x15", "\x0a\x4d\x00\x17", "\x0a\x4d\x00\x16", "\x0a\x4d\x00\x18", "\x0a\x4d\x00\x0b", string(netip.MustParseAddr(relay).AsSlice()),
		"LUHlm1gOWpCN4Vz8NeM4LqwBasonmXYQ", "MUHlm1gOWpCN4Vz8NeM4LqwBasonmXYQ",
		"20046", "20146", "20047", "20147", "20096", "20196", "20097", "20197")
	copied := func(data []byte) []byte {
		out := []byte(second.Replace(string(data)))
		for _, port := range [][]byte{out[34:36], out[36:38]} { // of UDP
			if p := binary.BigEndian.Uint16(port); p >= 20000 && p <= 20155 {
				binary.BigEndian.PutUint16(port, p+100)
			}
		}
		return out
	}
	editPCAPs(t, dir, func(_ *time.Time, data []byte) [][]byte { return [][]byte{data, copied(data)} })
	r := readRun(t, dir)
	r.Resolved.CallIDs, r.Events.Calls = append(r.Resolved.CallIDs, second.Replace(r.Resolved.CallIDs[0])), 2
	for _, u := range slices.Clone(r.UAs) {
		u.Name = runjson.Name(second.Replace(string(u.Name)))
		r.UAs = append(r.UAs, u)
	}
	for _, d := range slices.Clone(r.Directions) {
		d.CallID, d.From, d.To = second.Replace(d.CallID), runjson.Name(second.Replace(string(d.From))), runjson.Name(second.Replace(string(d.To)))
		r.Directions = append(r.Directions, d)
	}
	writeRun(t, dir, r)
}

// dropNGReplies takes the NG replies of relay out of the pcap at path.
func dropNGReplies(t *testing.T, path string, relay topology.Relay) {
	t.Helper()
	editPCAP(t, path, func(_ *time.Time, data []byte) [][]byte {
		p := gopacket.NewPacket(data, layers.LayerTypeEthernet, gopacket.Default)
		udp, ok := p.Layer(layers.LayerTypeUDP).(*layers.UDP)
		if ok && uint16(udp.SrcPort) == relay.NGPort && p.NetworkLayer().NetworkFlow().Src().String() == relay.IP.String() {
			return nil
		}
		return [][]byte{data}
	})
}

// editPCAPs is editPCAP of each capture of the run in dir.
func editPCAPs(t *testing.T, dir string, edit func(*time.Time, []byte) [][]byte) {
	t.Helper()
	pcaps, err := filepath.Glob(filepath.Join(dir, "capture", "*.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pcaps {
		editPCAP(t, p, edit)
	}
}

// editPCAP writes for each packet of the pcap at path the packets that edit
// returns, at its time, which edit may change.
func editPCAP(t *testing.T, path string, edit func(*time.Time, []byte) [][]byte) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := pcapgo.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w := pcapgo.NewWriterNanos(&out)
	if err := w.WriteFileHeader(r.Snaplen(), r.LinkType()); err != nil {
		t.Fatal(err)
	}
	for {
		data, ci, err := r.ReadPacketData()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, data := range edit(&ci.Timestamp, data) {
			if err := w.WritePacket(ci, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeFile(t, path, out.String())
}
