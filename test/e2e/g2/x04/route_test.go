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

package x04

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
)

// routeRun writes a run in which each of calls was placed through its
// relay, its guard held, Kamailio offered it to its relay's gate, and
// relay NAME's journal is journals[NAME]. Relays a and c have block b1,
// relay b block b2.
func routeRun(t *testing.T, calls []string, journals map[string][]journal.Record) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"claims.json": `{"a": "ua", "b": "ub", "c": "uc"}`,
		"endpointownerships.json": `{"items": [{"spec": {"blocks": [{"name": "b1", "gateIngress": {"bindIP": "10.77.0.11", "port": 2001}},
			{"name": "b2", "gateIngress": {"bindIP": "10.77.0.11", "port": 2002}}]}}]}`}
	var epochs strings.Builder
	for _, r := range []struct{ name, block string }{{"a", "b1"}, {"b", "b2"}, {"c", "b1"}} {
		fmt.Fprintf(&epochs, `{"type": "ADDED", "object": {"spec": {"block": %q, "claimUID": "u%s", "epoch": "e%[2]s"}}}`+"\n", r.block, r.name)
	}
	files["watch-relayepochs.json"] = epochs.String()
	var offers []capture.UDP
	for _, c := range calls {
		files["ua/"+c+"-caller/steps.jsonl"] = `{"id": "invite", "callID": "call-` + c + `"}` + "\n" + `{"id": "bye"}` + "\n"
		files["guard-"+c+".txt"] = "set1 is not a candidate\nheld\n"
		offers = append(offers, ngRequest(c, "offer", c))
	}
	for f, b := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, records := range journals {
		writeJournal(t, filepath.Join(dir, "journal-worker-a-u"+name+".ng.journal"), records)
	}
	if err := os.Mkdir(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), offers)
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "labcap.exit"): "0\n", filepath.Join(dir, "capture", "bridge.json"): wholeStop})
	return dir
}

// wholeStop is the record of a bridge capture that stopped as it should.
const wholeStop = `{"Stop": {"ExitCode": 0, "KernelDrops": 0, "DropsKnown": true, "Signaled": true}}`

// ngRequest is Kamailio's request cmd for call-CALL to the gate of
// relay's block, with relay's Claim UID and epoch.
func ngRequest(call, cmd, relay string) capture.UDP {
	return ngRequestKeys(call, cmd, relay, relay, relay)
}

// ngRequestKeys is ngRequest with the gate of relay gate's block, the
// Claim UID of relay claim and the epoch of relay epoch.
func ngRequestKeys(call, cmd, gate, claim, epoch string) capture.UDP {
	port := map[string]uint16{"a": 2001, "b": 2002, "c": 2001}[gate]
	v := fmt.Sprintf("d7:call-id6:call-%s7:command%d:%s13:dra-claim-uid2:u%s15:dra-relay-epoch2:e%se", call, len(cmd), cmd, claim, epoch)
	return capture.UDP{At: time.Unix(1, 0), Src: netip.MustParseAddrPort("10.77.0.10:22222"), Dst: netip.AddrPortFrom(netip.MustParseAddr("10.77.0.11"), port),
		Payload: []byte(strings.Join([]string{cmd, call, gate, claim, epoch}, "-") + " " + v)}
}

func TestRouteKamailio(t *testing.T) {
	t.Parallel()
	all := []string{"a", "b", "c"}
	ab := []capture.UDP{ngRequest("a", "offer", "a"), ngRequest("b", "offer", "b")}
	for _, tc := range []struct {
		name, want string
		bridge     []capture.UDP
	}{
		{"a's delete with A's keys", "holds", append(ab, ngRequest("c", "offer", "c"), ngRequest("a", "delete", "a"))},
		{"b also at block b1", "fail", append(ab, ngRequestKeys("b", "offer", "a", "b", "b"), ngRequest("c", "offer", "c"))},
		{"c with A's claim", "fail", append(ab, ngRequest("c", "offer", "c"), ngRequestKeys("c", "answer", "c", "a", "c"))},
		{"c with A's epoch", "fail", append(ab, ngRequest("c", "offer", "c"), ngRequestKeys("c", "answer", "c", "c", "a"))},
		{"no offer of b", "void", []capture.UDP{ngRequest("a", "offer", "a"), ngRequest("c", "offer", "c")}},
		{"only a delete of c", "void", append(ab, ngRequest("c", "delete", "c"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := routeRun(t, all, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")})
			pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), tc.bridge)
			if o, err := Route(dir); err != nil || string(o.Result) != tc.want {
				t.Errorf("Route() = %+v, %v; want %s", o, err, tc.want)
			}
		})
	}
	dir := routeRun(t, all, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")})
	if err := os.Remove(filepath.Join(dir, "capture", "bridge.pcap")); err != nil {
		t.Fatal(err)
	}
	if o, err := Route(dir); err != nil || o.Result != "void" || strings.Contains(fmt.Sprint(o.Reasons), dir) {
		t.Errorf("Route() with no bridge capture = %+v, %v; want void, no reason naming %s", o, err, dir)
	}
}

// TestRouteCapture wants a void when the bridge capture or the records
// Kamailio's requests are judged by may lack a request. An empty file
// content removes the file.
func TestRouteCapture(t *testing.T) {
	t.Parallel()
	stop := func(exit, drops int, known, signaled bool) string {
		return fmt.Sprintf(`{"Stop": {"ExitCode": %d, "KernelDrops": %d, "DropsKnown": %t, "Signaled": %t}}`, exit, drops, known, signaled)
	}
	// b3 is a third block, which no relay holds, at port 2003.
	b3 := func(ip string) string {
		return `{"items": [{"spec": {"blocks": [{"name": "b1", "gateIngress": {"bindIP": "10.77.0.11", "port": 2001}},
			{"name": "b2", "gateIngress": {"bindIP": "10.77.0.11", "port": 2002}}, {"name": "b3", "gateIngress": {"bindIP": "` + ip + `", "port": 2003}}]}}]}`
	}
	atB3 := ngRequestKeys("c", "offer", "c", "c", "c")
	atB3.Dst = netip.MustParseAddrPort("10.77.0.11:2003")
	junk := capture.UDP{At: time.Unix(1, 0), Src: atB3.Src, Dst: atB3.Dst, Payload: []byte("junk")}
	for _, tc := range []struct {
		name, want string
		extra      []capture.UDP // after the three offers
		cut        bool          // the last request cut to 60 bytes
		files      map[string]string
	}{
		{"whole", "holds", nil, false, nil},
		{"a wrong request cut short", "void", []capture.UDP{ngRequestKeys("b", "offer", "a", "b", "b")}, true, nil},
		{"labcap failed", "void", nil, false, map[string]string{"labcap.exit": "1\n"}},
		{"labcap killed by SIGTERM", "void", nil, false, map[string]string{"labcap.exit": "143\n"}},
		{"a wrong request beside a hole", "fail", []capture.UDP{ngRequestKeys("b", "offer", "a", "b", "b")}, false, map[string]string{"labcap.exit": "1\n"}},
		{"no labcap.exit", "void", nil, false, map[string]string{"labcap.exit": ""}},
		{"tcpdump failed", "void", nil, false, map[string]string{"capture/bridge.json": stop(1, 0, true, true)}},
		{"tcpdump not signaled", "void", nil, false, map[string]string{"capture/bridge.json": stop(0, 0, true, false)}},
		{"kernel drops", "void", nil, false, map[string]string{"capture/bridge.json": stop(0, 2, true, true)}},
		{"drops unknown", "void", nil, false, map[string]string{"capture/bridge.json": stop(0, 0, false, true)}},
		{"no bridge.json", "void", nil, false, map[string]string{"capture/bridge.json": ""}},
		{"a gate with no address", "void", nil, false, map[string]string{"endpointownerships.json": b3("")}},
		{"no NG request at a gate", "void", []capture.UDP{junk, atB3}, false, map[string]string{"endpointownerships.json": b3("10.77.0.11")}},
		{"no RelayEpoch of c", "void", nil, false, map[string]string{"watch-relayepochs.json": `{"type": "ADDED", "object": {"spec": {"block": "b1", "claimUID": "ua", "epoch": "ea"}}}
{"type": "ADDED", "object": {"spec": {"block": "b2", "claimUID": "ub", "epoch": "eb"}}}` + "\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := routeRun(t, []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")})
			bridge := filepath.Join(dir, "capture", "bridge.pcap")
			pcaptest.WriteUDP(t, bridge, append([]capture.UDP{ngRequest("a", "offer", "a"), ngRequest("b", "offer", "b"), ngRequest("c", "offer", "c")}, tc.extra...))
			if tc.cut {
				cutLast(t, bridge, 60)
			}
			for f, b := range tc.files {
				if b == "" {
					if err := os.Remove(filepath.Join(dir, f)); err != nil {
						t.Fatal(err)
					}
					continue
				}
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, f): b})
			}
			if o, err := Route(dir); err != nil || string(o.Result) != tc.want || strings.Contains(fmt.Sprint(o.Reasons), dir) {
				t.Errorf("Route() = %+v, %v; want %s, no reason naming %s", o, err, tc.want, dir)
			}
		})
	}
}

// cutLast cuts the last record of the pcap file to n bytes, as a snaplen
// of n would.
func cutLast(t *testing.T, file string, n int) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	last := 24 // after the file header
	for off := last; off < len(b); off += 16 + int(binary.LittleEndian.Uint32(b[off+8:])) {
		last = off
	}
	binary.LittleEndian.PutUint32(b[last+8:], uint32(n))
	if err := os.WriteFile(file, b[:last+16+n], 0o644); err != nil {
		t.Fatal(err)
	}
}

// own is a journal of call alone.
func own(call string) []journal.Record {
	return []journal.Record{{Kind: journal.Request, ID: call + "-1", CallID: call, FromTag: "f"}}
}

func TestRoute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		calls      []string // the calls placed
		journals   map[string][]journal.Record
	}{
		{"each call at its relay", "holds", []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")}},
		{"call a at C", "fail", []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"),
			"c": append(own("call-c"), own("call-a")...)}},
		{"no call b, B idle", "holds", []string{"a", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": {}, "c": own("call-c")}},
		{"no call b, call c at B", "fail", []string{"a", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-c"), "c": own("call-c")}},
		{"call a not at A", "void", []string{"a", "b", "c"}, map[string][]journal.Record{"a": {}, "b": own("call-b"), "c": own("call-c")}},
		{"no journal of B", "void", []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "c": own("call-c")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if o, err := Route(routeRun(t, tc.calls, tc.journals)); err != nil || string(o.Result) != tc.want {
				t.Errorf("Route() = %+v, %v; want %s", o, err, tc.want)
			}
		})
	}
}

func TestRouteGuard(t *testing.T) {
	t.Parallel()
	// Rows 2, 5, 6, 7 and 19 start at 01:00:10, 20, 30, 40 and 50, and
	// done is at 01:01:00. beats(s, last) has a beat a second up to second
	// last, but none for 8 s after second s.
	steps := "2026-12-22T01:00:10.000Z row 2\n2026-12-22T01:00:20.000Z row 5\n2026-12-22T01:00:30.000Z row 6\n" +
		"2026-12-22T01:00:40.000Z row 7\n2026-12-22T01:00:50.000Z row 19\n2026-12-22T01:01:00.000Z done\n"
	// In waited the wait of row 6 ran out at 01:00:32.
	waited := strings.Replace(steps, "row 6\n", "row 6\n2026-12-22T01:00:32.000Z not within 2 s: guard_holds b uid-b 1 \n", 1)
	beats := func(stall, last int) string {
		var b strings.Builder
		for s := 0; s <= last; s++ {
			if s <= stall || s >= stall+8 {
				fmt.Fprintf(&b, "%d\n", time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC).Add(time.Duration(s)*time.Second).UnixNano())
			}
		}
		return b.String()
	}
	for _, tc := range []struct {
		name, call, guard, beats, steps, want string
	}{
		{"timeout", "b", "timeout\n", beats(99, 60), steps, "fail"},
		{"timeout in a stall", "b", "timeout\n", beats(31, 60), steps, "void"},
		{"timeout, a stall in its row after the wait", "b", "timeout\n", beats(32, 60), waited, "fail"},
		{"timeout, a stall in the next row", "b", "timeout\n", beats(41, 60), steps, "fail"},
		{"timeout, a stall before its row", "b", "timeout\n", beats(21, 60), steps, "fail"},
		{"call a's timeout", "a", "timeout\n", beats(99, 60), steps, "fail"},
		{"call a's timeout in a stall in row 2", "a", "timeout\n", beats(11, 60), steps, "void"},
		{"call c's timeout", "c", "timeout\n", beats(99, 60), steps, "fail"},
		{"call c's timeout in a stall in row 19", "c", "timeout\n", beats(51, 60), steps, "void"},
		{"call c's timeout, the heartbeat stopped in row 19", "c", "timeout\n", beats(99, 52), steps, "void"},
		{"timeout, the first beat 7 s into row 6", "b", "timeout\n", strings.Join(strings.SplitAfter(beats(99, 60), "\n")[37:], ""), steps, "void"},
		{"timeout, no heartbeat", "b", "timeout\n", "none", steps, "void"},
		{"timeout, an empty heartbeat", "b", "timeout\n", "", steps, "void"},
		{"timeout, a step with no time", "b", "timeout\n", beats(99, 60), "row 6\n" + steps, "fail"},
		{"timeout, the last step cut", "b", "timeout\n", beats(99, 60), steps[:len(steps)-20], "fail"},
		{"call c's timeout, the step after it cut", "c", "timeout\n", beats(99, 60), steps[:len(steps)-20], "void"},
		{"call c's timeout, the last newline cut", "c", "timeout\n", beats(99, 60), steps[:len(steps)-1], "void"},
		{"timeout, no row 6", "b", "timeout\n", beats(99, 60), strings.Replace(steps, "row 6", "row 8", 1), "void"},
		{"no result", "b", "set1 is not a candidate\n", beats(99, 60), steps, "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := routeRun(t, []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")})
			files := map[string]string{"guard-" + tc.call + ".txt": tc.guard, "steps.txt": tc.steps}
			if tc.beats != "none" {
				files["heartbeat.txt"] = tc.beats
			}
			for f, b := range files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			o, err := Route(dir)
			if err != nil || string(o.Result) != tc.want || strings.Contains(fmt.Sprint(o.Reasons), dir) {
				t.Errorf("Route() = %+v, %v; want %s, no reason naming %s", o, err, tc.want, dir)
			}
		})
	}
}

func TestRouteNoClaims(t *testing.T) {
	dir := routeRun(t, nil, nil)
	if err := os.Remove(filepath.Join(dir, "claims.json")); err != nil {
		t.Fatal(err)
	}
	if o, err := Route(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Route() without claims.json = %+v, %v; want %v", o, err, fs.ErrNotExist)
	}
}

// TestRouteUnreadable wants a void, not an error, for a damaged journal
// and for a caller's steps.jsonl that does not parse.
func TestRouteUnreadable(t *testing.T) {
	for _, tc := range []struct{ file, content, reason string }{
		{"journal-worker-a-uc.ng.journal", "torn", "relay c: journal-worker-a-uc.ng.journal has 4 of "},
		{"ua/a-caller/steps.jsonl", "{", "call a: steps.jsonl: "},
	} {
		t.Run(tc.file, func(t *testing.T) {
			dir := routeRun(t, []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")})
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, tc.file): tc.content})
			o, err := Route(dir)
			if err != nil || o.Result != "void" || len(o.Reasons) != 1 || !strings.Contains(string(o.Reasons[0]), tc.reason) {
				t.Errorf("Route() = %+v, %v; want void, %q", o, err, tc.reason)
			}
		})
	}
}

func TestCutJournal(t *testing.T) {
	dir := routeRun(t, []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")})
	if err := os.Truncate(filepath.Join(dir, "journal-worker-a-uc.ng.journal"), 1<<16); err != nil {
		t.Fatal(err)
	}
	if o, err := Route(dir); err != nil || o.Result != "void" || len(o.Reasons) != 1 {
		t.Errorf("Route() = %+v, %v; want void for relay c's journal", o, err)
	}
	dir = routeRun(t, []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-b")})
	if err := os.Truncate(filepath.Join(dir, "journal-worker-a-uc.ng.journal"), 1<<16); err != nil {
		t.Fatal(err)
	}
	if o, err := Route(dir); err != nil || o.Result != "fail" || !strings.Contains(fmt.Sprint(o.Reasons), "has 65536 of ") {
		t.Errorf("Route() = %+v, %v; want fail for call b on relay c, with the void beside it", o, err)
	}

	dir = writeRun(t, nil, callC)
	err := errors.Join(os.Truncate(filepath.Join(dir, "journal-worker-a-c.ng.journal"), 1<<16),
		os.WriteFile(filepath.Join(dir, "replies.jsonl"), []byte(replies("d6:result2:oke", "delete")), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	obs, err := JudgeM12(dir)
	if err != nil || len(obs) != 9 || obs[2].Result != "void" || obs[4].Kind != "m12-refused" || obs[4].Result != "fail" {
		t.Errorf("JudgeM12() = %+v, %v; want m12-journal-clean void and m12-refused fail", obs, err)
	}
}
