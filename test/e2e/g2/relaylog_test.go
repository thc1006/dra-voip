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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// TestRelayLog judges the relay logs of the lab check run whose call
// relay-1 carried.
func TestRelayLog(t *testing.T) {
	t.Parallel()
	const offer = "[1797482077.152058] INFO: [PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi]: [control] Received command 'offer' from 127.0.0.1:35548\n"
	cut := func(relay, line string) func(*run) {
		return func(r *run) {
			r.relayLogs[relay] = strings.Join(slices.DeleteFunc(strings.SplitAfter(r.relayLogs[relay], "\n"), func(l string) bool {
				return strings.Contains(l, line)
			}), "")
		}
	}
	const unread = `failed to open log file "/var/log/pods/x/0.log": open /var/log/pods/x/0.log: permission denied`
	const callID = "PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi"
	rec := func(k journal.Kind, id string) journal.Record { return journal.Record{Kind: k, ID: id, CallID: callID} }
	// The offer, 1, with an unknown outcome and its tombstone; the delete, 2, accepted.
	tombstoned := []journal.Record{rec(journal.Request, "1"), rec(journal.Unknown, "1"), rec(journal.TombstoneSet, "1"), rec(journal.Request, "2"),
		{Kind: journal.Reply, ID: "2", CallID: callID, Result: "ok"}, rec(journal.TombstoneClear, "2")}
	// tried gives relay-2's log the call's offer and relay-2 the journal rs.
	tried := func(rs []journal.Record) func(*run) {
		return func(r *run) {
			r.relayLogs["relay-2"] += offer
			if rs != nil {
				r.others = map[string][]journal.Record{"relay-2": rs}
			}
		}
	}
	for _, tc := range []struct {
		name      string
		change    func(*run)
		result    runjson.JudgmentResult
		reason    string // the start of each reason, one on a line
		evidence  []runjson.ID
		noCapture bool
	}{
		{"holds", func(*run) {}, "holds", "", []runjson.ID{"bridge-pcap", "g2-relay-2-log", "g2-relay-1-log"}, false},
		{"the other relay names the call", func(r *run) { r.relayLogs["relay-2"] += offer },
			"fail", "content/path-relay-log: the log of relay-2 names call PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi", nil, false},
		{"no call created", cut("relay-1", "Creating new call"),
			"fail", "content/path-relay-log: the log of relay-1 has no new call PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi", nil, false},
		{"a peer not confirmed", cut("relay-1", "as 10.77.0.21:4000"),
			"fail", "content/path-relay-log: the log of relay-1 confirms no peer 10.77.0.21:4000 of call PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi", nil, false},
		{"a peer of another call", func(r *run) {
			r.relayLogs["relay-1"] = strings.Replace(r.relayLogs["relay-1"], "[PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi/nxPkcPxVuoGbTkgRjSFC8FjE2wZ6oK9V/1 port  2009]", "[c2/t2/1 port  2009]", 1)
		}, "fail", "content/path-relay-log: the log of relay-1 confirms no peer 10.77.0.22:4001", nil, false},
		{"no log", func(r *run) { delete(r.relayLogs, "relay-2") },
			"void", "observation-requirement/path-relay-log: no whole log of relay-2", []runjson.ID{"bridge-pcap", "g2-relay-1-log"}, false},
		{"an empty log", func(r *run) { r.relayLogs["relay-2"] = "" },
			"void", "observation-requirement/path-relay-log: no whole log of relay-2", nil, false},
		{"kubelet's error after the other relay's log", func(r *run) { r.relayLogs["relay-2"] += unread },
			"void", "observation-requirement/path-relay-log: no whole log of relay-2", []runjson.ID{"bridge-pcap", "g2-relay-2-log", "g2-relay-1-log"}, false},
		{"the other relay names the call before kubelet's error", func(r *run) { r.relayLogs["relay-2"] += offer + unread },
			"fail", "content/path-relay-log: the log of relay-2 names call " + callID + "\nobservation-requirement/path-relay-log: no whole log of relay-2", nil, false},
		{"kubelet's error instead of the chosen relay's log", func(r *run) { r.relayLogs["relay-1"] = unread },
			"void", "observation-requirement/path-relay-log: no whole log of relay-1", nil, false},
		{"a failure and no log", func(r *run) { cut("relay-1", "Creating new call")(r); delete(r.relayLogs, "relay-2") },
			"fail", "content/path-relay-log: the log of relay-1 has no new call\nobservation-requirement/path-relay-log: no whole log of relay-2", nil, false},
		{"the chosen relay has no log", func(r *run) { delete(r.relayLogs, "relay-1") },
			"void", "observation-requirement/path-relay-log: no whole log of relay-1", []runjson.ID{"bridge-pcap", "g2-relay-2-log"}, false},
		{"the chosen relay's log is empty", func(r *run) { r.relayLogs["relay-1"] = "" },
			"void", "observation-requirement/path-relay-log: no whole log of relay-1", nil, false},
		{"the chosen relay has no log and relay-2 names the call", func(r *run) { delete(r.relayLogs, "relay-1"); r.relayLogs["relay-2"] += offer },
			"fail", "content/path-relay-log: the log of relay-2 names call " + callID + "\nobservation-requirement/path-relay-log: no whole log of relay-1", nil, false},
		{"a longer Call-ID", func(r *run) {
			r.relayLogs["relay-1"] = strings.ReplaceAll(r.relayLogs["relay-1"], "["+callID, "["+callID+"2")
		},
			"fail", "content/path-relay-log: the log of relay-1 has no new call " + callID, nil, false},
		{"another relay with a longer Call-ID", func(r *run) { r.relayLogs["relay-2"] += strings.Replace(offer, callID, callID+"2", 1) },
			"holds", "", nil, false},
		{"another port", func(r *run) {
			r.relayLogs["relay-1"] = strings.Replace(r.relayLogs["relay-1"], "as 10.77.0.21:4000\n", "as 10.77.0.21:40000\n", 1)
		}, "fail", "content/path-relay-log: the log of relay-1 confirms no peer 10.77.0.21:4000 of call " + callID, nil, false},
		{"no capture and two relays name the call", func(r *run) {
			r.relayLogs["relay-2"] += strings.Replace(offer, callID, "c1", 1)
			r.relayLogs["relay-1"] += strings.Replace(offer, callID, "c1", 1)
		}, "fail", "content/path-relay-log: the log of relay-1 names call c1?the log of relay-2 names call c1\nobservation-requirement/path-relay-log: open ./capture/bridge.pcap: ", nil, true},
		{"no capture and no INVITE", func(r *run) {
			r.caller = ""
			r.relayLogs["relay-2"] += strings.Replace(offer, callID, "", 1)
			r.relayLogs["relay-1"] += strings.Replace(offer, callID, "", 1)
		}, "void", "observation-requirement/path-relay-log: open ./capture/bridge.pcap: ", nil, true},
		{"no capture and one relay names the call", func(r *run) { r.relayLogs["relay-1"] += strings.Replace(offer, callID, "c1", 1) },
			"void", "observation-requirement/path-relay-log: open ./capture/bridge.pcap: ", nil, true},
		// relay-2 took the first offer, its outcome unknown, and got the
		// delete; Kamailio then tried relay-1's set.
		{"the other relay's tombstoned try", tried(tombstoned), "holds", "", []runjson.ID{"bridge-pcap", "g2-relay-2-log", "g2-relay-1-log", "g2-relay-2-ng-journal"}, false},
		{"the other relay's try found gone", tried(slices.Insert(slices.Clone(tombstoned), 5, rec(journal.Gone, "3"))),
			"fail", "content/path-relay-log: the log of relay-2 names call " + callID, nil, false},
		{"the other relay's try without a tombstone", tried(tombstoned[:2]),
			"fail", "content/path-relay-log: the log of relay-2 names call " + callID, nil, false},
		{"the other relay's try without its journal", tried(nil),
			"fail", "content/path-relay-log: the log of relay-2 names call " + callID, nil, false},
		// A relay whose log does not name the call keeps its journal out.
		{"a tried journal of a relay that names no call", func(r *run) { r.others = map[string][]journal.Record{"relay-2": tombstoned} },
			"holds", "", []runjson.ID{"bridge-pcap", "g2-relay-2-log", "g2-relay-1-log"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, tp := lab5a(t)
			tc.change(&r)
			j := judged(t, r, tp, !tc.noCapture, "path-relay-log")
			if j.Result != tc.result || !slices.EqualFunc(j.Reasons, slices.Collect(strings.Lines(tc.reason)), func(why runjson.Reason, want string) bool {
				return strings.HasPrefix(string(why), strings.TrimSuffix(want, "\n"))
			}) {
				t.Errorf("result %s, reasons %q; want %s and %q", j.Result, j.Reasons, tc.result, tc.reason)
			}
			if tc.evidence != nil && !slices.Equal(j.Evidence, tc.evidence) {
				t.Errorf("evidence %v, want %v", j.Evidence, tc.evidence)
			}
		})
	}
}

// The other relay's journal, cut before it shows a tombstoned try or none,
// voids path-relay-log. A call that it shows answered still fails it.
func TestRelayLogCutJournal(t *testing.T) {
	t.Parallel()
	const callID = "PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi"
	rec := func(k journal.Kind, id string) journal.Record { return journal.Record{Kind: k, ID: id, CallID: callID} }
	try := []journal.Record{rec(journal.Request, "1"), rec(journal.Unknown, "1"), rec(journal.TombstoneSet, "1"), rec(journal.Request, "2"),
		{Kind: journal.Reply, ID: "2", CallID: callID, Result: "ok"}, rec(journal.TombstoneClear, "2")}
	const why = "observation-requirement/path-relay-log: ng-relay-2.journal has 4096 of the journal's "
	for _, tc := range []struct {
		name    string
		records []journal.Record
		result  runjson.JudgmentResult
		reason  string
	}{
		{"before the call", nil, "void", why},
		{"in the try", try[:5], "void", why},
		{"after a late reply to the offer", append(slices.Clone(try[:3]), rec(journal.Reply, "1")), "void", why},
		{"after the try", try, "holds", ""},
		{"after the offer's reply", []journal.Record{try[0], rec(journal.Reply, "1")}, "fail", "content/path-relay-log: the log of relay-2 names call " + callID},
		{"after the relay had no such call", append(slices.Clone(try[:3]), rec(journal.Gone, "3")), "fail", "content/path-relay-log: the log of relay-2 names call " + callID},
		{"after the seal", append(slices.Clone(try[:5]), journal.Record{Kind: journal.Seal}), "fail", "content/path-relay-log: the log of relay-2 names call " + callID},
	} {
		r, tp := lab5a(t)
		r.relayLogs["relay-2"] += "[1797482077.152058] INFO: [" + callID + "]: [control] Received command 'offer' from 127.0.0.1:35548\n"
		r.others = map[string][]journal.Record{"relay-2": tc.records}
		dir, call := writeFormal(t, r, tp, true)
		if err := os.Truncate(filepath.Join(dir, "ng-relay-2.journal"), 4096); err != nil {
			t.Fatal(err)
		}
		js, _, err := Judgments(dir, call, time.Time{}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		j := js[slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-relay-log" })]
		if j.Result != tc.result || !strings.HasPrefix(fmt.Sprint(j.Reasons), "["+tc.reason) {
			t.Errorf("cut %s: %s %q; want %s with %q", tc.name, j.Result, j.Reasons, tc.result, tc.reason)
		}
	}
}

// A run that needs no RTCP wants the RTP peers alone.
func TestRTPJudgments(t *testing.T) {
	for _, tc := range []struct{ name, peer, rtp, all string }{
		{"no RTCP of the caller", "10.77.0.21:4001", "holds", "fail"},
		{"no RTCP of the callee", "10.77.0.22:4001", "holds", "fail"},
		{"no RTP of the caller", "10.77.0.21:4000", "fail", "fail"},
	} {
		r, tp := lab5a(t)
		r.relayLogs["relay-1"] = strings.ReplaceAll(r.relayLogs["relay-1"], "as "+tc.peer+"\n", "as 10.77.0.9:9\n")
		dir, call := writeFormal(t, r, tp, true)
		result := func(js []runjson.Judgment, _ []runjson.File, err error) string {
			if err != nil {
				t.Fatal(err)
			}
			return string(js[slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-relay-log" })].Result)
		}
		for _, j := range []struct {
			name, want string
			judge      func(string, string, time.Time, time.Time) ([]runjson.Judgment, []runjson.File, error)
		}{{"RTPJudgments", tc.rtp, RTPJudgments}, {"StoppedJudgments", tc.rtp, StoppedJudgments}, {"Judgments", tc.all, Judgments}} {
			if got := result(j.judge(dir, call, time.Time{}, time.Time{})); got != j.want {
				t.Errorf("%s: path-relay-log of %s = %s, want %s", tc.name, j.name, got, j.want)
			}
		}
	}
}

// A caller behind a NAT is confirmed at the address its NAT gives it.
func TestRelayLogNAT(t *testing.T) {
	const why = "observation-requirement/path-relay-log: the capture inside the NAT shows no flow of 10.77.1.21:4001 to relay-1"
	for _, tc := range []struct {
		name      string
		confirmed string // the caller's RTP address in relay-1's log
		inside    int    // of the caller's RTP and RTCP, how many the inside capture has
		result    runjson.JudgmentResult
		reason    string
	}{
		{"mapped", "10.77.0.21:40100", 2, "holds", ""},
		{"its own port", "10.77.0.21:4000", 2, "fail", "content/path-relay-log: the log of relay-1 confirms no peer 10.77.0.21:40100"},
		{"no RTCP inside", "10.77.0.21:40100", 1, "void", why},
	} {
		r, tp := lab5a(t)
		log := strings.Replace(r.relayLogs["relay-1"], "as 10.77.0.21:4000\n", "as "+tc.confirmed+"\n", 1)
		r.relayLogs["relay-1"] = strings.Replace(log, "as 10.77.0.21:4001\n", "as 10.77.0.21:40101\n", 1)
		dir, call := writeFormal(t, r, tp, true)
		bridge := filepath.Join(call, "capture", "bridge.pcap")
		out, _, err := capture.ReadUDP(bridge)
		if err != nil {
			t.Fatal(err)
		}
		var in []capture.UDP
		for i := range uint16(2) {
			u := out[len(out)-1]
			u.Dst, u.Payload = netip.AddrPortFrom(netip.MustParseAddr("10.77.0.11"), 30000+i), []byte{byte(i)}
			u.Src = netip.AddrPortFrom(netip.MustParseAddr("10.77.1.21"), 4000+i)
			in = append(in, u)
			u.Src = netip.AddrPortFrom(netip.MustParseAddr("10.77.0.21"), 40100+i)
			out = append(out, u)
		}
		pcaptest.WriteUDP(t, bridge, out)
		pcaptest.WriteUDP(t, filepath.Join(call, "capture", "nat-inside.pcap"), in[:tc.inside])
		js, _, err := Judgments(dir, call, time.Time{}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		j := js[slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-relay-log" })]
		if j.Result != tc.result || !strings.HasPrefix(fmt.Sprint(j.Reasons), "["+tc.reason) || !slices.Contains(j.Evidence, "nat-inside") {
			t.Errorf("%s: %+v; want %s with %q", tc.name, j, tc.result, tc.reason)
		}
	}
}

func TestTombstonedTry(t *testing.T) {
	rec := func(k journal.Kind, id string) journal.Record { return journal.Record{Kind: k, ID: id, CallID: "c1"} }
	try := []journal.Record{rec(journal.Request, "o1"), rec(journal.Unknown, "o1"), rec(journal.TombstoneSet, "o1"),
		rec(journal.Request, "d2"), {Kind: journal.Reply, ID: "d2", CallID: "c1", Result: "ok"}, rec(journal.TombstoneClear, "d2")}
	answer := rec(journal.Request, "a2")
	answer.ToTag = "t1"
	for _, tc := range []struct {
		name    string
		records []journal.Record
		call    string
		want    bool
	}{
		{"tried", try, "c1", true},
		{"another call's", try, "c2", false},
		{"after another call's request", append([]journal.Record{{Kind: journal.Request, ID: "x0", CallID: "c0"}}, try...), "c1", true},
		{"a gone after the clear", append(slices.Clone(try), rec(journal.Gone, "q3")), "c1", true},
		{"a gone before the clear", slices.Insert(slices.Clone(try), 5, rec(journal.Gone, "q3")), "c1", false},
		{"the tombstone before the unknown outcome", []journal.Record{try[0], try[2], try[1], try[3], try[4], try[5]}, "c1", false},
		{"no unknown outcome", slices.Delete(slices.Clone(try), 1, 2), "c1", false},
		{"no clear", try[:5], "c1", false},
		{"a first request with a to-tag", []journal.Record{answer, {Kind: journal.Unknown, ID: "a2", CallID: "c1"}, {Kind: journal.TombstoneSet, ID: "a2", CallID: "c1"},
			try[3], try[4], try[5]}, "c1", false},
		// The offer was answered in time; a late answer and the delete the
		// gate resent leave an unknown outcome and a tombstone of other
		// requests.
		{"an answered offer and a resent delete", []journal.Record{rec(journal.Request, "o1"), {Kind: journal.Reply, ID: "o1", CallID: "c1", Result: "ok"},
			answer, {Kind: journal.Unknown, ID: "a2", CallID: "c1", ToTag: "t1"}, {Kind: journal.Reply, ID: "a2", CallID: "c1", Result: "ok"},
			rec(journal.NotSent, "d3"), rec(journal.TombstoneSet, "d3"), rec(journal.Request, "d3"),
			{Kind: journal.Reply, ID: "d3", CallID: "c1", Result: "ok"}, rec(journal.TombstoneClear, "d3")}, "c1", false},
	} {
		if got, _ := TombstonedTry(tc.records, tc.call); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
