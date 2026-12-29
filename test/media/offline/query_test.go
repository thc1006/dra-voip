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

package offline

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// reply is an NG query reply with one tag of two medias, the second
// transcoded, cut from rtpengine's.
const reply = "d6:result2:ok4:tagsd3:abcd3:tag3:abc6:mediasl" +
	"d5:indexi1e5:codec9:PCMU/80005:flagsl11:initialized4:sendee" +
	"d5:indexi2e5:codec9:PCMA/80005:flagsl4:send11:transcodingeeeeee"

// A value that others follow, as in a TCP NG stream, decodes alone with
// the index of the next one.
func TestDecodeBencode(t *testing.T) {
	stream := []byte("d7:command4:pinge" + "d6:result4:ponge" + "d3:key")
	v, i, err := DecodeBencode(stream, 0)
	if want := map[string]any{"command": "ping"}; err != nil || i != 17 || !reflect.DeepEqual(v, want) {
		t.Errorf("first value = %v, %d, %v; want %v, 17", v, i, err, want)
	}
	v, i, err = DecodeBencode(stream, i)
	if want := map[string]any{"result": "pong"}; err != nil || i != 33 || !reflect.DeepEqual(v, want) {
		t.Errorf("second value = %v, %d, %v; want %v, 33", v, i, err, want)
	}
	if v, _, err := DecodeBencode(stream, i); err == nil {
		t.Errorf("cut value = %v, want an error", v)
	}
	if v, i, err := DecodeBencode([]byte("li-3e3:abce"), 0); err != nil || i != 11 || !reflect.DeepEqual(v, []any{int64(-3), "abc"}) {
		t.Errorf("list = %v, %d, %v", v, i, err)
	}
}

func TestParseQuery(t *testing.T) {
	q, err := ParseQuery([]byte(reply))
	want := []judge.QueryMedia{{Codec: "PCMU/8000", Flags: []string{"initialized", "send"}}, {Codec: "PCMA/8000", Flags: []string{"send", "transcoding"}}}
	if err != nil || !reflect.DeepEqual(q.Medias, want) {
		t.Errorf("ParseQuery = %+v, %v, want %+v", q.Medias, err, want)
	}
	for _, bad := range []string{reply[:len(reply)-1], reply + "x", "d4:tags", "d4:tagsi1ee", "di1ei2ee", "9223372036854775807:x", "2147483647:x"} {
		if _, err := ParseQuery([]byte(bad)); err == nil {
			t.Errorf("ParseQuery(%q) took it", bad)
		}
	}
}

// TestParseQueryTags keeps the medias of two tags in the reply's order,
// which bencode sorts by tag.
func TestParseQueryTags(t *testing.T) {
	two := "d6:result2:ok4:tagsd3:abcd3:tag3:abc6:mediasld5:codec9:PCMU/8000eee" +
		"3:xyzd3:tag3:xyz6:mediasld5:codec9:PCMA/8000eeeee"
	for range 20 {
		q, err := ParseQuery([]byte(two))
		if err != nil || len(q.Medias) != 2 || q.Medias[0].Codec != "PCMU/8000" {
			t.Fatalf("ParseQuery = %+v, %v, want PCMU/8000 then PCMA/8000", q.Medias, err)
		}
	}
}

// TestQueriedFile judges no transcoding only with a query reply, and voids
// it when the reply does not read.
func TestQueriedFile(t *testing.T) {
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	legs := map[string]callLegs{"c1": {caller: "ua-a", callee: "ua-b"}}
	dir := t.TempDir()
	if js := queried(dir, []judge.Direction{c}, legs, nil, "bridge", false); js != nil {
		t.Errorf("no reply: %+v, want no judgment", js)
	}
	js := queried(dir, []judge.Direction{c}, legs, nil, "bridge", true)
	if len(js) != 2 || js[0].Result != judge.Void || !strings.HasPrefix(js[0].Reasons[0], string(judge.ObservationNGQuery)) ||
		!slices.Equal(js[0].Evidence, []string{"bridge"}) {
		t.Errorf("no reply where needed: %+v, want two void no-transcoding judgments from the capture alone", js)
	}
	if err := os.MkdirAll(filepath.Join(dir, "ng"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ng", "query-ua-a.bencode"), []byte(reply[:20]), 0o644); err != nil {
		t.Fatal(err)
	}
	js = queried(dir, []judge.Direction{c}, legs, nil, "bridge", false)
	if len(js) != 2 || js[0].Result != judge.Void || !strings.HasPrefix(js[0].Reasons[0], string(judge.ObservationNGQuery)) || js[1].Direction.From != "ua-b" {
		t.Errorf("reply cut short: %+v, want two void no-transcoding judgments", js)
	}
}

// TestQueriedFileKeepsFailure keeps a payload that differs past the relay
// as a failure when the reply does not read, and notes the reply.
func TestQueriedFileKeepsFailure(t *testing.T) {
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	a, relayA := netip.MustParseAddrPort("10.77.10.21:4000"), netip.MustParseAddrPort("10.77.10.11:20144")
	relayB, b := netip.MustParseAddrPort("10.77.10.11:20170"), netip.MustParseAddrPort("10.77.10.22:4000")
	legs := map[string]callLegs{"c1": {Legs: judge.Legs{Caller: judge.Endpoint{RTP: a}, RelayForCaller: judge.Endpoint{RTP: relayA},
		RelayForCallee: judge.Endpoint{RTP: relayB}, Callee: judge.Endpoint{RTP: b}}, caller: "ua-a", callee: "ua-b"}}
	at := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	in := rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", Src: a, Dst: relayA, SSRC: 7},
		Packets: []rtp.Packet{{At: at, Seq: 100, Timestamp: 1000, Payload: []byte{1}}}}
	out := rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", Src: relayB, Dst: b, SSRC: 7},
		Packets: []rtp.Packet{{At: at.Add(time.Millisecond), Seq: 100, Timestamp: 1000, Payload: []byte{9}}}}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ng"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ng", "query-ua-a.bencode"), []byte(reply[:20]), 0o644); err != nil {
		t.Fatal(err)
	}
	js := queried(dir, []judge.Direction{c}, legs, []rtp.Leg{in, out}, "bridge", false)
	if len(js) != 2 || js[0].Result != judge.Fail || len(js[0].Notes) == 0 || js[1].Result != judge.Void {
		t.Errorf("reply cut short, a payload differs: %+v, want a failure with a note, then void", js)
	}
}

// TestQueriedEachCall judges each call from its own reply.
func TestQueriedEachCall(t *testing.T) {
	ab, cd := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}, judge.Direction{CallID: "c2", From: "ua-c", To: "ua-d"}
	legs := map[string]callLegs{"c1": {caller: "ua-a", callee: "ua-b"}, "c2": {caller: "ua-c", callee: "ua-d"}}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ng"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ng", "query-ua-c.bencode"), []byte(reply), 0o644); err != nil {
		t.Fatal(err)
	}
	js := queried(dir, []judge.Direction{ab, cd}, legs, nil, "bridge", false)
	if len(js) != 2 || js[0].Direction != cd || js[0].Result != judge.Fail || !reflect.DeepEqual(js[0].Evidence, []string{"bridge", "ua-c-ng-query"}) {
		t.Errorf("only ua-c's reply: %+v, want two judgments of ua-c's call from ua-c-ng-query", js)
	}
}

// TestQueriedAt starts the judgment of a reply at the query's send, as
// g0run.log has it, when no packet pairs past the relay.
func TestQueriedAt(t *testing.T) {
	c := judge.Direction{CallID: "sgaqsIqOdTqPmL12p7AydwFZZ1aq4SZG", From: "ua-a", To: "ua-b"}
	legs := map[string]callLegs{c.CallID: {caller: "ua-a", callee: "ua-b"}}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ng"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ng", "query-ua-a.bencode"), []byte(reply), 0o644); err != nil {
		t.Fatal(err)
	}
	log := "2026-12-11T03:17:04.555669148Z query relay-1 for sgaqsIqOdTqPmL12p7AydwFZZ1aq4SZG: sent after 2026-12-11T03:17:03.978904606Z, 2609 bytes back by 2026-12-11T03:17:04.555609556Z\n"
	if err := os.WriteFile(filepath.Join(dir, "g0run.log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	sent := time.Date(2026, 12, 11, 3, 17, 3, 978904606, time.UTC)
	js := queried(dir, []judge.Direction{c}, legs, nil, "bridge", true)
	if len(js) != 2 || js[0].Result != judge.Fail || !js[0].EvidenceFrom.Equal(sent) || !js[0].EvidenceTo.Equal(sent) {
		t.Errorf("%+v, want the transcoded reply to fail from %v", js, sent)
	}
}

// TestQueriedNoMedia takes a reply whose media carry no codec, from an
// M20 wrong-advertised-ip run whose media never reached the relay, as no
// reply: void where the item needs it, no judgment otherwise.
func TestQueriedNoMedia(t *testing.T) {
	b, err := os.ReadFile("testdata/query-no-media.bencode")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseQuery(b); !errors.Is(err, errNoMedia) {
		t.Fatalf("ParseQuery = %v, want errNoMedia", err)
	}
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	legs := map[string]callLegs{"c1": {caller: "ua-a", callee: "ua-b"}}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ng"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ng", "query-ua-a.bencode"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	js := queried(dir, []judge.Direction{c}, legs, nil, "bridge", true)
	if len(js) != 2 || js[0].Result != judge.Void || !strings.Contains(js[0].Reasons[0], "no codec") || js[1].Result != judge.Void {
		t.Errorf("needed: %+v, want two void judgments for the reply without a codec", js)
	}
	if js := queried(dir, []judge.Direction{c}, legs, nil, "bridge", false); js != nil {
		t.Errorf("not needed: %+v, want none", js)
	}
}

// TestAnalyzeRelayErrors keeps the errors a call's relay counted, and none
// where the reply has no count or the relay is not known.
func TestAnalyzeRelayErrors(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	in := openCall(t, p, "ua-a", "")
	in.Oracle = p
	const counted = "d6:totalsd3:RTPd7:packetsi9e6:errorsi50ee4:RTCPd7:packetsi4e6:errorsi3eeee"
	for _, tc := range []struct {
		name, reply string
		noPick      []string
		want        bool
	}{
		{"counted", counted, nil, true},
		{"no reply", "", nil, false},
		{"cut", counted[:len(counted)-1], nil, false},
		{"data after it", counted + "x", nil, false},
		{"no totals", reply, nil, false},
		{"no count of RTP", strings.Replace(counted, "6:errorsi50e", "", 1), nil, false},
		{"no count of RTCP", strings.Replace(counted, "6:errorsi3e", "", 1), nil, false},
		{"another relay may have it", counted, []string{"ua-a"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(in.Dir, g0a.QueryFile("ua-a"))
			if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.RemoveAll(file)); err != nil {
				t.Fatal(err)
			}
			if tc.reply != "" {
				if err := os.WriteFile(file, []byte(tc.reply), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			in.NoPick = tc.noPick
			res, err := Analyze(in)
			if err != nil {
				t.Fatal(err)
			}
			var want []analysis.RelayErrors
			if tc.want {
				want = []analysis.RelayErrors{{CallID: res.Analysis.Directions[0].Direction.CallID, Relay: "relay-1", RTP: 50, RTCP: 3}}
			}
			if got := res.Analysis.RelayErrors; !slices.Equal(got, want) {
				t.Errorf("%+v, want %+v", got, want)
			}
		})
	}
}

// StreamErrors reads the count of the stream on one port, not another's.
func TestStreamErrors(t *testing.T) {
	stream := func(port, stats string) string { return "d10:local porti" + port + "e5:statsd" + stats + "ee" }
	file := filepath.Join(t.TempDir(), "query.bencode")
	b := "d4:tagsd1:ad6:mediasld7:streamsl" + stream("2000", "6:errorsi50e") + stream("2001", "6:errorsi3e") + stream("2002", "") + "eeeeee"
	if err := os.WriteFile(file, []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	for port, want := range map[uint16]int64{2000: 50, 2001: 3} {
		if n, err := StreamErrors(file, port); err != nil || n != want {
			t.Errorf("port %d: %d errors, %v; want %d", port, n, err, want)
		}
	}
	for port, why := range map[uint16]string{2002: "a stream without a count", 2003: "no stream"} {
		if n, err := StreamErrors(file, port); err == nil {
			t.Errorf("port %d, %s: %d errors, want an error", port, why, n)
		}
	}
	if n, err := StreamErrors(file+".gone", 2000); err == nil {
		t.Errorf("no file: %d errors, want an error", n)
	}
}
