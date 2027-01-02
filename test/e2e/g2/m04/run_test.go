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

package m04

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/hack/demo/inventory"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

func TestAddPlan(t *testing.T) {
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON("testdata/pass/before", "endpointownerships.json", &eos); err != nil {
		t.Fatal(err)
	}
	p, err := AddPlan(eos.Items, "demo.10.89.0.3", netip.AddrPort{})
	if err != nil {
		t.Fatal(err)
	}
	if r := p.Records; p.Kind != "Plan" || len(r) != 1 || r[0].NodeName != "w1" || len(r[0].Blocks) != 2 || r[0].Blocks[0].Name != "b1" ||
		r[0].Blocks[1].MediaFirst != 1356 || r[0].Blocks[1].KamailioSetID != 5004 {
		t.Errorf("AddPlan() = %+v; want record demo.10.89.0.3 of w1 with b1 and a block from port 1356 in set 5004", p)
	}
	if _, err := AddPlan(eos.Items, "demo.10.89.0.4", netip.AddrPort{}); err == nil || !strings.Contains(err.Error(), "no owned EndpointOwnership demo.10.89.0.4") {
		t.Errorf("AddPlan of a record without owners: %v", err)
	}
}

// TestAddPlanSkipsHeldPorts adds a block to a drawn one of 3,072 media
// ports, as the load variant does, and wants both off the ports that a
// lab node holds and below the gate ports.
func TestAddPlanSkipsHeldPorts(t *testing.T) {
	for _, seed := range []uint64{1, 2, 3, 4, 1798453329} {
		eos, err := inventory.Ownerships([]string{"worker-a"}, []string{"10.77.0.11"}, []string{"7c355ab0-e830-56cc-aa5c-8b3b328b2908"},
			1, seed, 3072, endpoint.AuthorityDRA, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		p, err := AddPlan([]v1alpha1.EndpointOwnership{*eos[0]}, eos[0].Name, netip.AddrPort{})
		if err != nil {
			t.Fatal(err)
		}
		last := int64(0)
		for _, b := range p.Records[0].Blocks {
			held := slices.ContainsFunc([]int64{5355, 8472, 9500}, func(p int64) bool { return b.MediaFirst <= p && p <= b.MediaLast })
			if held || b.MediaFirst <= last || b.MediaLast-b.MediaFirst != 3071 || b.MediaLast >= 16384 {
				t.Errorf("seed %d: media ports %d to %d after %d, want 3072 below 16384 without 5355, 8472 and 9500", seed, b.MediaFirst, b.MediaLast, last)
			}
			last = b.MediaLast
		}
	}
}

// TestAddPlanHundred adds 100 blocks one by one to the block that g3.sh
// installs with seed=42 and media-ports=128, as sequence 9 of X03 does, and
// wants no port in two of them.
func TestAddPlanHundred(t *testing.T) {
	eos, err := inventory.Ownerships([]string{"worker-a"}, []string{"10.77.0.11"}, []string{"7c355ab0-e830-56cc-aa5c-8b3b328b2908"},
		1, 42, 128, endpoint.AuthorityDRA, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	eo := eos[0]
	var placed []endpoint.Placed
	for n := range 101 {
		if n > 0 {
			p, err := AddPlan([]v1alpha1.EndpointOwnership{*eo}, eo.Name, netip.AddrPort{})
			if err != nil {
				t.Fatalf("block %d: %v", n, err)
			}
			eo.Spec.Blocks = p.Records[0].Blocks
		}
		b, err := endpoint.ParseBlockEntry(eo.Spec, eo.Spec.Blocks[n])
		if err != nil {
			t.Fatal(err)
		}
		next := endpoint.Placed{Node: "worker-a", Name: eo.Spec.Blocks[n].Name, Block: b}
		if c := endpoint.Collisions(placed, endpoint.NodeHostListeners("worker-a"), next); len(c) > 0 {
			t.Fatalf("block %d: %v", n, c)
		}
		placed = append(placed, next)
	}
}

// A block on a public address has the name of that address and the same
// number of ports, and the record's own blocks stay.
func TestAddPlanPublic(t *testing.T) {
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON("testdata/pass/before", "endpointownerships.json", &eos); err != nil {
		t.Fatal(err)
	}
	own, err := AddPlan(eos.Items, "demo.10.89.0.3", netip.AddrPort{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := AddPlan(eos.Items, "demo.10.89.0.3", netip.MustParseAddrPort("10.89.0.9:30000"))
	if err != nil {
		t.Fatal(err)
	}
	old, next := own.Records[0].Blocks, p.Records[0].Blocks
	want := old[1]
	want.AdvertisedIP, want.MediaFirst, want.MediaLast, want.Name = "10.89.0.9", 30000, 30000+old[1].MediaLast-old[1].MediaFirst, next[1].Name
	if len(next) != 2 || next[0] != old[0] || next[1] != want || next[1].Name == old[1].Name {
		t.Errorf("AddPlan() has the blocks %+v; want %+v and %+v with a name of its own", next, old[0], want)
	}
}

func TestJudgeSetup(t *testing.T) {
	for _, judge := range []func(string) (Result, []string){Judge, JudgeLoad} {
		if result, reasons := judge(t.TempDir()); result != Invalid || len(reasons) != 1 || !strings.HasPrefix(reasons[0], "setup: ") {
			t.Errorf("an empty directory: %s, %q; want INVALID for the setup", result, reasons)
		}
	}
}

// cutLast cuts the end off the last line of DIR/name.
func cutLast(name string) func(*testing.T, string) {
	return func(t *testing.T, dir string) { edit(t, dir, name, func(s string) string { return s[:len(s)-9] }) }
}

// journaled writes journal name again, with the offers of calls.
func journaled(name string, calls ...string) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		remove(t, dir, name)
		offers(t, filepath.Join(dir, name), calls...)
	}
}

// relay3Log adds more to relay-3's log.
func relay3Log(more string) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		edit(t, dir, "summary/relay-relay-3.log", func(s string) string { return s + more })
	}
}

// A run without one of its files is INVALID, but fails when the others
// show a failure.
func TestJudgeMissingFile(t *testing.T) {
	// The checks that each file voids.
	for name, checks := range map[string][]string{
		"after/endpointownerships.json": {"m04-witness", "m04-not-held", "m04-available", "m04-new-call", "m04-media"},
		"after/resourceslices.json":     {"m04-available"},
		"blockquarantines.json":         {"m04-not-held"},
		"eo-watch.jsonl":                {"m04-witness"},
		"counts.txt":                    {"m04-media"},
		nodeA + ".log":                  {"m04-not-held"},
		nodeA + "-events.jsonl":         {"m04-not-held", "m04-available", "m04-media"},
		"ng-relay-1.journal":            {"m04-journal"},
		"ng-relay-3.journal":            {"m04-journal"},
		"relayepoch-3.json":             {"m04-new-call", "m04-relay-3"},
		"summary/relay-relay-3.log":     {"m04-relay-3"},
		"call-a/ua-a/out/pjsua.log":     {"m04-precondition"},
		"call-a/ua-b/out/pjsua.log":     {"m04-precondition"},
	} {
		t.Run("without "+name, func(t *testing.T) {
			t.Parallel()
			dir := fullRun(t)
			remove(t, dir, name)
			want := filepath.Base(name)
			if name == nodeA+".log" {
				want = "the holder's log: the log is empty"
			}
			result, reasons := Judge(dir)
			for _, c := range checks {
				if c = c + ": "; result != Invalid || !slices.ContainsFunc(reasons, func(r string) bool { return strings.HasPrefix(r, c) && strings.Contains(r, want) }) {
					t.Errorf("Judge() = %s, %q; want INVALID with %s for %q", result, reasons, c, want)
				}
			}
			rewritten(t, dir)
			for _, judge := range []func(string) (Result, []string){Judge, JudgeLoad} {
				if result, reasons := judge(dir); result != Fail || !strings.Contains(reasons[0], "m04-kept: ") {
					t.Errorf("endpoint.json changed: %s, %q; want FAIL for m04-kept", result, reasons)
				}
			}
		})
	}
}

// A list of BlockQuarantines without items is not one that was read.
func TestJudgeNoQuarantineItems(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		run  func(*testing.T) string
		void []string
	}{{fullRun, []string{"m04-not-held: "}}, {runB, []string{"m04-not-held: ", "m04-other-record: "}}} {
		dir := tc.run(t)
		edit(t, dir, "blockquarantines.json", func(string) string { return "{}" })
		result, reasons := Judge(dir)
		for _, c := range tc.void {
			if result != Invalid || !slices.ContainsFunc(reasons, func(r string) bool { return strings.HasPrefix(r, c+"blockquarantines.json has no items") }) {
				t.Errorf("Judge() = %s, %q; want INVALID with %sfor the list", result, reasons, c)
			}
		}
	}
}

// Without a list's kind it is not either, but a BlockQuarantine of block 1 in
// it fails the run.
func TestJudgeNoListKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		run    func(*testing.T) string
		change func(*testing.T, string)
		fail   string
	}{{fullRun, quarantined, "m04-not-held: "}, {runB, quarantinedB, "m04-other-record: "}} {
		dir := tc.run(t)
		tc.change(t, dir)
		edit(t, dir, "blockquarantines.json", func(s string) string { return strings.Replace(s, `"kind": "List", `, "", 1) })
		if result, reasons := Judge(dir); result != Fail || !slices.ContainsFunc(reasons, func(r string) bool { return strings.HasPrefix(r, tc.fail+"BlockQuarantine q1 names") }) {
			t.Errorf("Judge() = %s, %q; want FAIL with %sfor q1", result, reasons, tc.fail)
		}
		edit(t, dir, "blockquarantines.json", func(s string) string { return strings.Replace(s, `"block": "ep-`, `"block": "other-`, 1) })
		if result, reasons := Judge(dir); result != Invalid || !slices.ContainsFunc(reasons, func(r string) bool { return strings.HasPrefix(r, tc.fail+"blockquarantines.json has the kind") }) {
			t.Errorf("another block: Judge() = %s, %q; want INVALID with %sfor the list", result, reasons, tc.fail)
		}
	}
}

// silent makes seconds 30 and 31 of ua-b's recording of call A silent.
func silent(t *testing.T, dir string) {
	recorded(t, dir, "call-a", CallA.Callee, func(s []int16) []int16 {
		clear(s[30*8000 : 32*8000])
		return s
	})
}

// countsStop has block 1's counts stop rising in the step.
func countsStop(t *testing.T, dir string) { countsStopAt(t, dir, "179779496") }

// countsStopAt has block 1's counts stop rising at the first reading whose
// time starts with at.
func countsStopAt(t *testing.T, dir, at string) {
	edit(t, dir, "counts.txt", func(s string) string {
		i := strings.Index(s, at)
		return s[:i] + regexp.MustCompile(`packets \d+`).ReplaceAllString(s[i:], s[strings.LastIndex(s[:i], "packets"):i-1])
	})
}

// records rewrites DIR/endpointownerships.json in dir with change of the
// record of block 1 of testdata/run.
func records(t *testing.T, dir, when string, change func(*v1alpha1.EndpointOwnership)) {
	t.Helper()
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON(filepath.Join(dir, when), "endpointownerships.json", &eos); err != nil {
		t.Fatal(err)
	}
	for i := range eos.Items {
		if eos.Items[i].Spec.Blocks[0].Name == "ep-902432758676033840c9ab3f" {
			change(&eos.Items[i])
		}
	}
	b, err := json.Marshal(eos)
	if err != nil || os.WriteFile(filepath.Join(dir, when, "endpointownerships.json"), b, 0o644) != nil {
		t.Fatal(err)
	}
}

// outside moves a record's first block away from call A's audio.
func outside(eo *v1alpha1.EndpointOwnership) {
	eo.Spec.Blocks[0].MediaFirst, eo.Spec.Blocks[0].MediaLast = 1024, 1027
}

// cutBYE ends the caller's log of call A before its BYE.
func cutBYE(t *testing.T, dir string) {
	edit(t, dir, "call-a/ua-a/out/pjsua.log", func(s string) string {
		before, _, _ := strings.Cut(s, "Request msg BYE")
		return before[:strings.LastIndex(before, "\n")+1]
	})
}

// tornBYE is cutBYE of ua's log, with the cut inside a line's prefix.
func tornBYE(ua string) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		edit(t, dir, "call-a/"+ua+"/out/pjsua.log", func(s string) string {
			before, _, _ := strings.Cut(s, "Request msg BYE")
			return before[:strings.LastIndex(before, "\n")+1] + "19:31:30.123 "
		})
	}
}

// hungUp ends call A 3 s after the addition.
func hungUp(t *testing.T, dir string) {
	edit(t, dir, "call-a/ua-a/out/pjsua.log", func(s string) string { return strings.ReplaceAll(s, "\n19:31:31.", "\n19:29:25.") })
	record(t, filepath.Join(dir, "call-a"), g0a.Call{Caller: CallA.Caller, Callee: CallA.Callee, Duration: 24 * time.Second})
}

// hungUpAfterRead ends call A 9 s after the witness of the addition was
// read, but less than Tail after block 2 became Available.
func hungUpAfterRead(t *testing.T, dir string) {
	edit(t, dir, "call-a/ua-a/out/pjsua.log", func(s string) string { return strings.ReplaceAll(s, "\n19:31:31.", "\n19:29:35.") })
	record(t, filepath.Join(dir, "call-a"), g0a.Call{Caller: CallA.Caller, Callee: CallA.Callee, Duration: 34 * time.Second})
}

// reinvited adds a re-INVITE of call A to the caller's log.
func reinvited(t *testing.T, dir string) {
	sdp := "v=0\r\no=- 1 2 IN IP4 10.89.0.99\r\ns=-\r\nc=IN IP4 10.89.0.99\r\nt=0 0\r\nm=audio 9999 RTP/AVP 0\r\n"
	edit(t, dir, "call-a/ua-a/out/pjsua.log", func(s string) string {
		return s + fmt.Sprintf("19:30:00.000 %22s  TX 400 bytes msg:\nINVITE sip:ua-b@10.89.0.222 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 99 INVITE\r\n"+
			"From: <sip:ua-a@10.89.0.221>;tag=f\r\nTo: <sip:ua-b@10.89.0.222>;tag=t\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s\n--end msg--\n",
			"pjsua_core.c", runA, len(sdp), sdp)
	})
}

// rec cuts ua's recording of call A to n samples.
func rec(t *testing.T, dir, ua string, n int) {
	t.Helper()
	file := filepath.Join(dir, "call-a", ua, "out", filepath.Base(g0a.RecFile))
	info, s, err := wav.Read(file)
	if err == nil {
		err = wav.Write(file, info.SampleRate, s[:n])
	}
	if err != nil {
		t.Fatal(err)
	}
}

// recorded rewrites ua's recording in DIR/call with change.
func recorded(t *testing.T, dir, call, ua string, change func(s []int16) []int16) {
	t.Helper()
	file := filepath.Join(dir, call, ua, "out", filepath.Base(g0a.RecFile))
	info, s, err := wav.Read(file)
	if err == nil {
		err = wav.Write(file, info.SampleRate, change(s))
	}
	if err != nil {
		t.Fatal(err)
	}
}

// leaked adds ua's own tone at amplitude to its recording in DIR/call.
func leaked(call, ua string, amplitude float64) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		u, err := topology.G0a().UA(ua)
		if err != nil {
			t.Fatal(err)
		}
		recorded(t, dir, call, ua, func(s []int16) []int16 {
			for i, v := range tone.Sine(tone.Frequencies[u.Tone], amplitude, 0, 8000, len(s)) {
				s[i] += v
			}
			return s
		})
	}
}

// adjusted drops ten frames of 10 ms, as a jitter buffer does, 60 ms apart
// in the middle second of ua-b's recording.
func adjusted(t *testing.T, dir string) {
	recorded(t, dir, "call-a", CallA.Callee, func(s []int16) []int16 {
		from := len(s)/2 - 4000
		for i := 9; i >= 0; i-- {
			s = slices.Delete(s, from+480*i, from+480*i+80)
		}
		return s
	})
}

// noDialog has every witness count no dialog.
func noDialog(t *testing.T, dir string) {
	edit(t, dir, "eo-watch.jsonl", func(s string) string { return strings.ReplaceAll(s, `"dialogs":1`, `"dialogs":0`) })
}

// unanswered leaves the witness request of the addition without an answer.
func unanswered(t *testing.T, dir string) {
	edit(t, dir, "eo-watch.jsonl", func(s string) string {
		return strings.ReplaceAll(s, `"nonce":"cc9c98d3c7a63d877967e28d8f882fa9","readTime"`, `"nonce":"x","readTime"`)
	})
}

// nodeA is the start of the names of the node's files in testdata/run.
const nodeA = "summary/node-dravoip-g1-g2-m04-worker"

func isAvailable(event string) bool {
	return strings.Contains(event, `"to":"Available"`) && strings.Contains(event, runBlock2)
}

// noAvailable makes block 2's Available event in testdata/run one of
// another state.
func noAvailable(t *testing.T, dir string) {
	t.Helper()
	edit(t, dir, nodeA+"-events.jsonl", func(s string) string {
		lines := strings.SplitAfter(s, "\n")
		for i := range lines {
			if isAvailable(lines[i]) {
				lines[i] = strings.Replace(lines[i], `"to":"Available"`, `"to":"Cleaning"`, 1)
			}
		}
		return strings.Join(lines, "")
	})
}

// restarted makes the events of testdata/run those of a dra-voip-node that
// restarted 1 s after the addition started.
func restarted(t *testing.T, dir string) {
	t.Helper()
	r, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := fmt.Sprintf(`"realtime":%d`, r.HolderEvents[0].Realtime)
	edit(t, dir, nodeA+"-events.jsonl", func(s string) string {
		return strings.Replace(s, first, fmt.Sprintf(`"realtime":%d`, r.Add.Add(time.Second).UnixNano()), 1)
	})
}

// heldBack adds a round held back on block 1 to the node's log.
func heldBack(t *testing.T, dir string) {
	t.Helper()
	r, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	edit(t, dir, nodeA+".log", func(s string) string {
		return s + r.Add.Add(time.Second).Format("2006/01/02 15:04:05") +
			` WARN periodic round failed err="the witness shows dialogs on block ep-902432758676033840c9ab3f"` + "\n"
	})
}

// quarantined adds a BlockQuarantine of block 1.
func quarantined(t *testing.T, dir string) {
	edit(t, dir, "blockquarantines.json", func(string) string {
		return `{"kind": "List", "items": [{"metadata": {"name": "q1"}, "spec": {"block": "ep-902432758676033840c9ab3f"}}]}`
	})
}

// noDevice leaves the slices as they were before the addition.
func noDevice(t *testing.T, dir string) {
	b, err := os.ReadFile(filepath.Join(dir, "before", "resourceslices.json"))
	if err != nil || os.WriteFile(filepath.Join(dir, "after", "resourceslices.json"), b, 0o644) != nil {
		t.Fatal(err)
	}
}

// unjournaled takes call N1 out of relay-3's journal.
func unjournaled(t *testing.T, dir string) {
	if err := os.Remove(filepath.Join(dir, "ng-relay-3.journal")); err != nil {
		t.Fatal(err)
	}
	offers(t, filepath.Join(dir, "ng-relay-3.journal"))
}

// rewritten changes endpoint.json's hash in the step.
func rewritten(t *testing.T, dir string) {
	edit(t, dir, "samples.jsonl", func(s string) string {
		i := strings.Index(s, `{"at":1797794964.`)
		return s[:i] + strings.Replace(s[i:], `"endpointSHA":"`, `"endpointSHA":"0`, 1)
	})
}

// quarantinedB is quarantined for the worker-b run's block 1.
func quarantinedB(t *testing.T, dir string) {
	edit(t, dir, "blockquarantines.json", func(string) string {
		return `{"kind": "List", "items": [{"metadata": {"name": "q1"}, "spec": {"block": "ep-32b99a39c298d893a2af5411"}}]}`
	})
}

// unrecorded removes ua-a's recording of call A.
func unrecorded(t *testing.T, dir string) {
	if err := os.Remove(filepath.Join(dir, "call-a", CallA.Caller, "out", filepath.Base(g0a.RecFile))); err != nil {
		t.Fatal(err)
	}
}

// crashed ends ua-b 30 s into call A: its log stops, its recording keeps
// the header of a file being written, and ua-a records silence from then on.
func crashed(t *testing.T, dir string) {
	edit(t, dir, "call-a/ua-b/out/pjsua.log", func(s string) string {
		before, _, _ := strings.Cut(s, "\n19:30:")
		return before + "\n"
	})
	file := func(ua string) string {
		return filepath.Join(dir, "call-a", ua, "out", filepath.Base(g0a.RecFile))
	}
	b, err := os.ReadFile(file(CallA.Callee))
	if err != nil {
		t.Fatal(err)
	}
	b = b[:44+30*8000*2]
	clear(b[4:8])
	clear(b[40:44])
	info, heard, err := wav.Read(file(CallA.Caller))
	if err != nil {
		t.Fatal(err)
	}
	clear(heard[30*8000:])
	if err := errors.Join(os.WriteFile(file(CallA.Callee), b, 0o600), wav.Write(file(CallA.Caller), info.SampleRate, heard)); err != nil {
		t.Fatal(err)
	}
}

// deaf has ua-b record its own tone in call A.
func deaf(t *testing.T, dir string) {
	record(t, filepath.Join(dir, "call-a"), g0a.Call{Caller: CallA.Callee, Callee: CallA.Callee, Duration: CallA.Duration})
}

// dropped turns the BYE that ua-a sent in call A into one it got, after
// ua-b's log has its own.
func dropped(t *testing.T, dir string) {
	edit(t, dir, "call-a/ua-a/out/pjsua.log", func(s string) string {
		return strings.Replace(strings.ReplaceAll(s, "\n19:31:31.052 ", "\n19:31:31.062 "), "TX 536 bytes", "RX 536 bytes", 1)
	})
}

// Each violation fails a run whose log of call A is cut, and none a run
// whose relay-1 was not Registrable before the addition.
func TestJudgeBesidePrecondition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		check  string
		b      bool
		change func(*testing.T, string)
	}{{"m04-witness", false, unanswered}, {"m04-not-held", false, quarantined}, {"m04-available", false, noDevice}, {"m04-new-call", false, unjournaled},
		{"m04-kept", false, rewritten}, {"m04-sdp", false, reinvited}, {"m04-other-record", true, quarantinedB}} {
		run := fullRun
		if tc.b {
			run = runB
		}
		dir := run(t)
		cutBYE(t, dir)
		tc.change(t, dir)
		if result, reasons := Judge(dir); result != Fail || !strings.HasPrefix(reasons[0], tc.check+": ") {
			t.Errorf("%s beside a cut log: %s %q, want FAIL", tc.check, result, reasons)
		}
		edit(t, dir, "before/relayepoch-1.json", func(s string) string { return strings.Replace(s, `"Registrable"`, `"Starting"`, 1) })
		if result, reasons := Judge(dir); result != Invalid || len(reasons) != 1 || !strings.HasPrefix(reasons[0], "m04-precondition: ") {
			t.Errorf("%s beside a relay-1 that is Starting: %s %q, want INVALID", tc.check, result, reasons)
		}
	}
}

// A lab run, which has a run.json, is void without each setting of g2.cfg
// read back, and one that fails still fails.
func TestJudgeCfgReads(t *testing.T) {
	t.Parallel()
	const end = "record/g2/kamailio/cfg-get.txt"
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string)
		result Result
		reason string // what the last reason has
	}{
		{"read back", func(*testing.T, string) {}, Pass, ""},
		{"no cfg-reads.json", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "record/g2/cfg-reads.json")); err != nil {
				t.Fatal(err)
			}
		}, Invalid, "cfg-reads.json: no such file"},
		{"cfg-reads.json cut", func(t *testing.T, dir string) {
			edit(t, dir, "record/g2/cfg-reads.json", func(s string) string { return s[:len(s)/2] })
		}, Invalid, "cfg-reads.json: "},
		{"a readable setting refused", func(t *testing.T, dir string) {
			edit(t, dir, end, func(s string) string { return strings.Replace(s, "core.debug\t2 ", "core.debug\terror: 400", 1) })
			_ = g2.WriteCfgReads(dir)
		}, Invalid, "cfg.get core.debug at the end answered"},
		{"block 1 quarantined and no settings at the end", func(t *testing.T, dir string) {
			quarantined(t, dir)
			edit(t, dir, end, func(string) string { return "" })
		}, Fail, "m04-cfg-reads: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fullRun(t)
			write(t, dir, map[string]string{"run.json": checkRun, "call-a.exit": "0\n", "call-n1.exit": "0\n"})
			tc.change(t, dir)
			result, reasons := Judge(dir)
			if result != tc.result || tc.reason != "" && (len(reasons) == 0 || !strings.Contains(reasons[len(reasons)-1], tc.reason)) {
				t.Errorf("Judge() = %s, %q; want %s for %q", result, reasons, tc.result, tc.reason)
			}
		})
	}
}

func TestJudge(t *testing.T) {
	const refusal = `time=2026-12-30T11:55:19.160Z level=WARN msg="NG request refused" err="no room in the journal"` + "\n"
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string)
		result Result
		reason string // what the first reason starts with
		more   bool   // more reasons follow the first
		b      bool   // on testdata/runb
	}{
		{name: "passes", change: func(*testing.T, string) {}, result: Pass},
		{name: "A's caller log cut before its BYE", change: cutBYE, result: Invalid, reason: "m04-precondition: "},
		{name: "A's caller log cut inside a line's prefix", change: tornBYE(CallA.Caller), result: Invalid, reason: "m04-precondition: "},
		{name: "A's callee log cut inside a line's prefix", change: tornBYE(CallA.Callee), result: Invalid, reason: "m04-precondition: "},
		{name: "A re-INVITEd and its callee log cut inside a line's prefix", change: func(t *testing.T, dir string) {
			reinvited(t, dir)
			tornBYE(CallA.Callee)(t, dir)
		}, result: Fail, reason: "m04-sdp: ua-a's log has 2 INVITEs", more: true},
		{name: "A's caller log cut and block 1 quarantined", change: func(t *testing.T, dir string) {
			cutBYE(t, dir)
			quarantined(t, dir)
		}, result: Fail, reason: "m04-not-held: ", more: true},
		{name: "A hung up early", change: hungUp, result: Invalid, reason: "m04-precondition: "},
		{name: "A hung up early and endpoint.json changed", change: func(t *testing.T, dir string) {
			hungUp(t, dir)
			rewritten(t, dir)
		}, result: Fail, reason: "m04-kept: ", more: true},
		{name: "A hung up early and no answer to the addition's request", change: func(t *testing.T, dir string) {
			hungUp(t, dir)
			unanswered(t, dir)
		}, result: Fail, reason: "m04-witness: ", more: true},
		{name: "no dialog counted", change: noDialog, result: Fail, reason: "m04-witness: "},
		{name: "no dialog counted, by a clock an hour ahead", change: func(t *testing.T, dir string) {
			noDialog(t, dir)
			edit(t, dir, "eo-watch.jsonl", func(s string) string {
				return strings.ReplaceAll(s, `"readTime":"2026-12-20T19`, `"readTime":"2026-12-20T20`)
			})
		}, result: Fail, reason: "m04-witness: "},
		{name: "A hung up early and no dialog counted", change: func(t *testing.T, dir string) {
			hungUp(t, dir)
			noDialog(t, dir)
		}, result: Invalid, reason: "m04-precondition: "},
		{name: "A hung up early, after the witness, and no dialog counted", change: func(t *testing.T, dir string) {
			hungUpAfterRead(t, dir)
			noDialog(t, dir)
		}, result: Fail, reason: "m04-witness: ", more: true},
		{name: "A hung up early, after the witness", change: hungUpAfterRead, result: Invalid, reason: "m04-precondition: call A ended at 19:29:35"},
		{name: "A's caller log cut and no dialog counted", change: func(t *testing.T, dir string) {
			cutBYE(t, dir)
			noDialog(t, dir)
		}, result: Fail, reason: "m04-witness: ", more: true},
		{name: "A set up after the witness and no dialog counted", change: func(t *testing.T, dir string) {
			edit(t, dir, "call-a/ua-a/out/pjsua.log", func(s string) string { return strings.ReplaceAll(s, "\n19:29:0", "\n19:29:3") })
			noDialog(t, dir)
		}, result: Invalid, reason: "m04-precondition: call A was set up at 19:29:3"},
		{name: "A in no journal of relay-1 and no dialog counted", change: func(t *testing.T, dir string) {
			remove(t, dir, "ng-relay-1.journal")
			offers(t, filepath.Join(dir, "ng-relay-1.journal"))
			noDialog(t, dir)
		}, result: Invalid, reason: "m04-precondition: "},
		{name: "A in no journal of relay-1", change: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "ng-relay-1.journal")); err != nil {
				t.Fatal(err)
			}
			offers(t, filepath.Join(dir, "ng-relay-1.journal"))
			records(t, dir, "before", outside)
		}, result: Invalid, reason: "m04-precondition: "},
		{name: "no answer to the addition's request", change: unanswered, result: Fail, reason: "m04-witness: "},
		{name: "block 1 quarantined", change: quarantined, result: Fail, reason: "m04-not-held: "},
		{name: "no new device", change: noDevice, result: Fail, reason: "m04-available: "},
		{name: "N1 in no journal", change: unjournaled, result: Fail, reason: "m04-new-call: "},
		{name: "relay-3 refused an offer", change: relay3Log(refusal),
			result: Fail, reason: "m04-relay-3: relay-3's gate: time="},
		{name: "relay-3 refused an offer, its log cut", change: relay3Log(refusal + "[1798"),
			result: Fail, reason: "m04-relay-3: relay-3's gate: time="},
		{name: "relay-3 refused a delete", change: relay3Log(strings.Replace(refusal, "no room in the journal", "delete for a call-id already deleted", 1)), result: Pass},
		{name: "relay-3 refused a branch delete", change: relay3Log(strings.Replace(refusal, "no room in the journal", "branch delete for call-id x, which this epoch never saw", 1)), result: Pass},
		{name: "relay-3 did not send an offer in time", change: relay3Log(strings.Replace(refusal, "refused", "not sent: its deadline passed in the queue", 1)),
			result: Invalid, reason: "m04-relay-3: relay-3's gate: time="},
		{name: "relay-3's log is cut", change: relay3Log("[1798"), result: Invalid, reason: "m04-relay-3: summary/relay-relay-3.log: the log ends in "},
		{name: "relay-3's log of another epoch", change: func(t *testing.T, dir string) {
			edit(t, dir, "summary/relay-relay-3.log", func(s string) string { return strings.Replace(s, " epoch=", " epoch=0", 1) })
		}, result: Invalid, reason: "m04-relay-3: summary/relay-relay-3.log: no start of epoch \""},
		{name: "N1 with a faint own tone", change: leaked("call-n1", CallN.Callee, g0a.ToneAmplitude/50), result: Invalid,
			reason: "m04-new-call: call-n1: ua-d does not hear ua-c: faint own tone"},
		{name: "N1 with an echo", change: leaked("call-n1", CallN.Callee, g0a.ToneAmplitude/8), result: Fail,
			reason: "m04-new-call: call-n1: ua-d does not hear ua-c: own tone"},
		{name: "N1 with a faint own tone outside block 2", change: func(t *testing.T, dir string) {
			leaked("call-n1", CallN.Callee, g0a.ToneAmplitude/50)(t, dir)
			records(t, dir, "after", func(eo *v1alpha1.EndpointOwnership) {
				last := &eo.Spec.Blocks[len(eo.Spec.Blocks)-1]
				last.MediaFirst, last.MediaLast = 1024, 1027
			})
		}, result: Fail, reason: "m04-new-call: call-n1: ua-c got audio at "},
		{name: "N1 with an echo and no journal of relay-3", change: func(t *testing.T, dir string) {
			leaked("call-n1", CallN.Callee, g0a.ToneAmplitude/8)(t, dir)
			remove(t, dir, "ng-relay-3.journal")
		}, result: Fail, reason: "m04-new-call: call-n1: ua-d does not hear ua-c: ", more: true},
		{name: "N1 with an echo and no records after it", change: func(t *testing.T, dir string) {
			leaked("call-n1", CallN.Callee, g0a.ToneAmplitude/8)(t, dir)
			remove(t, dir, "after/endpointownerships.json")
		}, result: Fail, reason: "m04-new-call: call-n1: ua-d does not hear ua-c: ", more: true},
		{name: "N1 with an echo and no caller log", change: func(t *testing.T, dir string) {
			leaked("call-n1", CallN.Callee, g0a.ToneAmplitude/8)(t, dir)
			remove(t, dir, "call-n1/ua-c/out/pjsua.log")
		}, result: Fail, reason: "m04-new-call: call-n1: ua-d does not hear ua-c: "},
		{name: "endpoint.json changed in the step", change: rewritten, result: Fail, reason: "m04-kept: "},
		{name: "endpoint.json changed while the driver's clock was a minute back", change: func(t *testing.T, dir string) {
			edit(t, dir, "samples.jsonl", func(s string) string {
				i := strings.Index(s, `{"at":1797794964.`)
				line, _, _ := strings.Cut(s[i:], "\n")
				back := strings.Replace(line, `"at":17977949`, `"at":17977948`, 1)
				return s[:i] + strings.Replace(back, `"endpointSHA":"`, `"endpointSHA":"0`, 1) + "\n" + s[i:]
			})
		}, result: Invalid, reason: "m04-kept: the driver's clock went back from "},
		{name: "two blocks added", change: func(t *testing.T, dir string) {
			records(t, dir, "after", func(eo *v1alpha1.EndpointOwnership) {
				extra := eo.Spec.Blocks[len(eo.Spec.Blocks)-1]
				extra.Name = "ep-000000000000000000000000"
				eo.Spec.Blocks = append(eo.Spec.Blocks, extra)
			})
		}, result: Fail, reason: "m04-available: ", more: true},
		{name: "held back on block 1", change: heldBack, result: Fail, reason: "m04-not-held: "},
		{name: "held back on block 1 and dra-voip-node restarted", change: func(t *testing.T, dir string) {
			heldBack(t, dir)
			restarted(t, dir)
		}, result: Fail, reason: "m04-not-held: dialogs held back the addition: "},
		{name: "A not heard", change: func(t *testing.T, dir string) {
			// ua-a records its own tone.
			record(t, filepath.Join(dir, "call-a"), g0a.Call{Caller: CallA.Caller, Callee: CallA.Caller, Duration: CallA.Duration})
		}, result: Fail, reason: "m04-carried: ", more: true},
		{name: "A heard beside its own tone", change: leaked("call-a", CallA.Callee, g0a.ToneAmplitude/50), result: Invalid, reason: "m04-precondition: ua-b does not hear ua-a"},
		{name: "A's callee hears an echo", change: leaked("call-a", CallA.Callee, g0a.ToneAmplitude/8), result: Fail,
			reason: "m04-carried: ua-b hears itself: own tone: 1031 Hz magnitude", more: true},
		{name: "A's callee drops frames", change: adjusted, result: Invalid, reason: "m04-precondition: ua-b does not hear ua-a: faint own tone"},
		{name: "A's callee drops frames and hears a gap", change: func(t *testing.T, dir string) {
			adjusted(t, dir)
			silent(t, dir)
		}, result: Fail, reason: "m04-media: ua-b does not hear ua-a throughout", more: true},
		{name: "A recorded for half a second", change: func(t *testing.T, dir string) { rec(t, dir, CallA.Caller, 4000) }, result: Invalid, reason: "m04-precondition: "},
		{name: "A's callee recorded only the header", change: func(t *testing.T, dir string) { rec(t, dir, CallA.Callee, 0) }, result: Invalid, reason: "m04-precondition: "},
		{name: "A's callee by a clock 10 ms slow", change: func(t *testing.T, dir string) {
			edit(t, dir, "call-a/ua-b/out/pjsua.log", func(s string) string { return strings.ReplaceAll(s, "\n19:31:31.059 ", "\n19:31:31.049 ") })
		}, result: Pass},
		{name: "A dropped", change: dropped, result: Fail, reason: "m04-dropped: ", more: true},
		{name: "A hung up by its callee", change: func(t *testing.T, dir string) {
			dropped(t, dir)
			edit(t, dir, "call-a/ua-b/out/pjsua.log", func(s string) string { return strings.Replace(s, "RX 567 bytes", "TX 567 bytes", 1) })
		}, result: Invalid, reason: "m04-precondition: no BYE sent"},
		{name: "A dropped and its callee log cut", change: func(t *testing.T, dir string) {
			dropped(t, dir)
			edit(t, dir, "call-a/ua-b/out/pjsua.log", func(s string) string {
				before, _, _ := strings.Cut(s, "19:31:31.")
				return before
			})
		}, result: Invalid, reason: "m04-precondition: no BYE sent"},
		{name: "A not recorded", change: unrecorded, result: Invalid, reason: "m04-precondition: "},
		{name: "A outside block 1", change: func(t *testing.T, dir string) { records(t, dir, "before", outside) },
			result: Fail, reason: "m04-carried: "},
		{name: "A outside block 1, which was not alone before the addition", change: func(t *testing.T, dir string) {
			records(t, dir, "before", outside)
			records(t, dir, "before", func(eo *v1alpha1.EndpointOwnership) {
				eo.Spec.Blocks = append(eo.Spec.Blocks, v1alpha1.BlockEntry{Name: "b9"})
			})
		}, result: Fail, reason: "m04-carried: ", more: true},
		{name: "a block 1 that was not alone before the addition", change: func(t *testing.T, dir string) {
			records(t, dir, "before", func(eo *v1alpha1.EndpointOwnership) {
				eo.Spec.Blocks = append(eo.Spec.Blocks, v1alpha1.BlockEntry{Name: "b9"})
			})
		}, result: Invalid, reason: "m04-precondition: "},
		{name: "A outside block 1 of a relay-1 that is Starting", change: func(t *testing.T, dir string) {
			records(t, dir, "before", outside)
			edit(t, dir, "before/relayepoch-1.json", func(s string) string { return strings.Replace(s, `"Registrable"`, `"Starting"`, 1) })
		}, result: Fail, reason: "m04-carried: ", more: true},
		{name: "A not recorded and its callee heard its own tone", change: func(t *testing.T, dir string) {
			deaf(t, dir)
			unrecorded(t, dir)
		}, result: Fail, reason: "m04-carried: ua-b hears itself", more: true},
		{name: "A recorded for half a second and its callee heard its own tone", change: func(t *testing.T, dir string) {
			deaf(t, dir)
			rec(t, dir, CallA.Caller, 4000)
		}, result: Fail, reason: "m04-carried: ua-b hears itself", more: true},
		{name: "A not recorded, its caller log cut and its callee heard its own tone", change: func(t *testing.T, dir string) {
			deaf(t, dir)
			unrecorded(t, dir)
			cutBYE(t, dir)
		}, result: Fail, reason: "m04-carried: ua-b hears itself", more: true},
		{name: "A not recorded, its caller log cut and its callee heard nothing", change: func(t *testing.T, dir string) {
			recorded(t, dir, "call-a", CallA.Callee, func(s []int16) []int16 { clear(s); return s })
			unrecorded(t, dir)
			cutBYE(t, dir)
		}, result: Invalid, reason: "m04-precondition: "},
		{name: "A's callee hears an echo and no caller log", change: func(t *testing.T, dir string) {
			leaked("call-a", CallA.Callee, g0a.ToneAmplitude/8)(t, dir)
			remove(t, dir, "call-a/ua-a/out/pjsua.log")
		}, result: Fail, reason: "m04-carried: ua-b hears itself", more: true},
		{name: "A not recorded and outside block 1", change: func(t *testing.T, dir string) {
			records(t, dir, "before", outside)
			unrecorded(t, dir)
		}, result: Fail, reason: "m04-carried: ua-a", more: true},
		{name: "A not recorded, outside block 1 and its caller log cut", change: func(t *testing.T, dir string) {
			records(t, dir, "before", outside)
			unrecorded(t, dir)
			cutBYE(t, dir)
		}, result: Fail, reason: "m04-carried: ua-a", more: true},
		{name: "A's callee crashed", change: crashed, result: Invalid, reason: "m04-precondition: ua-b's log has no BYE of call A"},
		{name: "A not recorded and no dialog counted", change: func(t *testing.T, dir string) {
			unrecorded(t, dir)
			noDialog(t, dir)
		}, result: Fail, reason: "m04-witness: ", more: true},
		{name: "A outside block 1 and its caller log cut", change: func(t *testing.T, dir string) {
			records(t, dir, "before", outside)
			cutBYE(t, dir)
		}, result: Fail, reason: "m04-carried: ", more: true},
		{name: "A re-INVITEd to 10.89.0.99:9999", change: reinvited, result: Fail, reason: "m04-sdp: "},
		{name: "A's caller got a second answer", change: func(t *testing.T, dir string) {
			edit(t, dir, "call-a/ua-a/out/pjsua.log", func(s string) string {
				i := strings.Index(s, "\n19:29:01.050 ") + 1
				j := strings.Index(s, "\n19:29:01.051 ") + 1
				return s[:j] + strings.ReplaceAll(s[i:j], "CSeq: 16981", "CSeq: 16983") + s[j:]
			})
		}, result: Fail, reason: "m04-sdp: ua-a's log has 1 INVITEs and 2 answers"},
		{name: "A's callee log without its answer", change: func(t *testing.T, dir string) {
			edit(t, dir, "call-a/ua-b/out/pjsua.log", func(s string) string { return strings.ReplaceAll(s, "SIP/2.0 200 OK", "SIP/2.0 202 OK") })
		}, result: Fail, reason: "m04-sdp: ua-b's log has 1 INVITEs and 0 answers"},
		{name: "A re-INVITEd and its caller log cut", change: func(t *testing.T, dir string) {
			cutBYE(t, dir)
			reinvited(t, dir)
		}, result: Fail, reason: "m04-sdp: ", more: true},
		{name: "A re-INVITEd and the samples cut", change: func(t *testing.T, dir string) {
			edit(t, dir, "samples.jsonl", func(s string) string { return s[:strings.Index(s, `{"at":179779496`)] })
			reinvited(t, dir)
		}, result: Fail, reason: "m04-sdp: ", more: true},
		{name: "A's callee log empty", change: func(t *testing.T, dir string) {
			edit(t, dir, "call-a/ua-b/out/pjsua.log", func(string) string { return "" })
		}, result: Invalid, reason: "m04-precondition: "},
		{name: "no Available event", change: noAvailable, result: Fail, reason: "m04-available: ", more: true},
		{name: "no Available event after a call A that ended before the addition", change: func(t *testing.T, dir string) {
			noAvailable(t, dir)
			edit(t, dir, "call-a/ua-a/out/pjsua.log", func(s string) string { return strings.ReplaceAll(s, "\n19:31:31.", "\n19:29:10.") })
		}, result: Fail, reason: "m04-available: ", more: true},
		{name: "held back on block 1 and no Available event", change: func(t *testing.T, dir string) {
			heldBack(t, dir)
			noAvailable(t, dir)
		}, result: Fail, reason: "m04-not-held: dialogs held back the addition: ", more: true},
		{name: "the Available event lost", change: func(t *testing.T, dir string) {
			edit(t, dir, nodeA+"-events.jsonl", func(s string) string {
				return strings.Join(slices.DeleteFunc(strings.SplitAfter(s, "\n"), isAvailable), "")
			})
		}, result: Invalid, reason: "m04-not-held: the events of dra-voip-node on dravoip-g1-g2-m04-worker: process ", more: true},
		{name: "the Available event lost, A hung up early and no dialog counted", change: func(t *testing.T, dir string) {
			edit(t, dir, nodeA+"-events.jsonl", func(s string) string {
				return strings.Join(slices.DeleteFunc(strings.SplitAfter(s, "\n"), isAvailable), "")
			})
			hungUp(t, dir)
			noDialog(t, dir)
		}, result: Invalid, reason: "m04-", more: true},
		{name: "no Available event, kubelet's error in the log", change: func(t *testing.T, dir string) {
			noAvailable(t, dir)
			edit(t, dir, nodeA+".log", func(s string) string {
				return s + "unable to retrieve container logs for containerd://c2179e184ca9eee1ee0b28e40872725b9616585ab4013f7adbae244355968609"
			})
		}, result: Invalid, reason: "m04-not-held: ", more: true},
		{name: "no Available event, the log's last line cut", change: func(t *testing.T, dir string) {
			noAvailable(t, dir)
			edit(t, dir, nodeA+".log", func(s string) string { return s[:len(s)-1] })
		}, result: Invalid, reason: "m04-not-held: ", more: true},
		{name: "dra-voip-node restarted after the addition", change: restarted, result: Invalid,
			reason: "m04-not-held: the log of dra-voip-node on dravoip-g1-g2-m04-worker starts at "},
		{name: "dra-voip-node restarted and no Available event", change: func(t *testing.T, dir string) {
			noAvailable(t, dir)
			restarted(t, dir)
		}, result: Invalid, reason: "m04-not-held: the log of dra-voip-node on dravoip-g1-g2-m04-worker starts at ", more: true},
		{name: "counts stop in the step", change: countsStop, result: Fail, reason: "m04-media: "},
		{name: "counts stop and A not recorded", change: func(t *testing.T, dir string) {
			countsStop(t, dir)
			unrecorded(t, dir)
		}, result: Fail, reason: "m04-media: ", more: true},
		{name: "A's callee hears a gap", change: silent, result: Fail, reason: "m04-media: ua-b does not hear ua-a throughout"},
		{name: "A's callee hears a gap and A not recorded", change: func(t *testing.T, dir string) {
			silent(t, dir)
			unrecorded(t, dir)
		}, result: Fail, reason: "m04-media: ua-b does not hear ua-a throughout", more: true},
		{name: "A's callee hears a gap and no counts", change: func(t *testing.T, dir string) {
			silent(t, dir)
			remove(t, dir, "counts.txt")
		}, result: Fail, reason: "m04-media: ua-b does not hear ua-a throughout", more: true},
		{name: "counts stop and no journal of relay-1", change: func(t *testing.T, dir string) {
			countsStop(t, dir)
			remove(t, dir, "ng-relay-1.journal")
		}, result: Fail, reason: "m04-media: ", more: true},
		{name: "A's callee hears a gap and no journal of relay-1", change: func(t *testing.T, dir string) {
			silent(t, dir)
			remove(t, dir, "ng-relay-1.journal")
		}, result: Fail, reason: "m04-media: ua-b does not hear ua-a throughout", more: true},
		{name: "counts stop beside no journal of relay-1, A outside block 1", change: func(t *testing.T, dir string) {
			records(t, dir, "before", outside)
			countsStop(t, dir)
			remove(t, dir, "ng-relay-1.journal")
		}, result: Invalid, reason: "m04-precondition: ", more: true},
		{name: "block 1 quarantined and no node log", change: func(t *testing.T, dir string) {
			quarantined(t, dir)
			remove(t, dir, nodeA+".log")
		}, result: Fail, reason: "m04-not-held: "},
		{name: "the last sample cut", change: cutLast("samples.jsonl"), result: Pass},
		{name: "a broken sample", change: func(t *testing.T, dir string) {
			edit(t, dir, "samples.jsonl", func(s string) string { return "{\n" + s })
		}, result: Invalid, reason: "m04-kept: sample 1: "},
		{name: "endpoint.json changed after a broken sample", change: func(t *testing.T, dir string) {
			rewritten(t, dir)
			edit(t, dir, "samples.jsonl", func(s string) string { return "{\n" + s })
		}, result: Fail, reason: "m04-kept: at "},
		{name: "the watch's last line cut", change: cutLast("eo-watch.jsonl"), result: Pass},
		{name: "the watch ends before the addition", change: func(t *testing.T, dir string) {
			edit(t, dir, "eo-watch.jsonl", func(s string) string { return strings.Join(strings.SplitAfter(s, "\n")[:6], "") })
		}, result: Invalid, reason: "m04-witness: eo-watch.jsonl ends before "},
		{name: "counts end before the addition", change: func(t *testing.T, dir string) {
			edit(t, dir, "counts.txt", func(s string) string { return strings.Join(strings.SplitAfter(s, "\n")[:15], "") })
		}, result: Invalid, reason: "m04-media: the counts go from "},
		{name: "a broken line in the watch", change: func(t *testing.T, dir string) {
			edit(t, dir, "eo-watch.jsonl", func(s string) string { return "{\n" + s })
		}, result: Invalid, reason: "m04-witness: watch line 1: "},
		{name: "a broken line in the counts", change: func(t *testing.T, dir string) {
			edit(t, dir, "counts.txt", func(s string) string { return "x\n" + s })
		}, result: Invalid, reason: "m04-media: count 1: "},
		{name: "counts stop after a broken line in the counts", change: func(t *testing.T, dir string) {
			countsStop(t, dir)
			edit(t, dir, "counts.txt", func(s string) string { return "x\n" + s })
		}, result: Fail, reason: "m04-media: 0 packets a second"},
		{name: "no dialog counted after a broken line in the watch", change: func(t *testing.T, dir string) {
			noDialog(t, dir)
			edit(t, dir, "eo-watch.jsonl", func(s string) string { return "{\n" + s })
		}, result: Fail, reason: "m04-witness: witness "},
		{name: "endpoint.json changed and the last sample cut", change: func(t *testing.T, dir string) {
			rewritten(t, dir)
			cutLast("samples.jsonl")(t, dir)
		}, result: Fail, reason: "m04-kept: at "},
		{name: "call A's g0run exited 0", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun, "call-a.exit": "0\n", "call-n1.exit": "0\n"})
		}, result: Pass},
		{name: "call A's g0run exited 1", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun, "call-a.exit": "1\n"})
		}, result: Invalid, reason: "m04-kept: call-a: g0run exited 1", more: true},
		{name: "call A's exit status empty", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun, "call-a.exit": ""})
		}, result: Invalid, reason: "m04-kept: call-a: g0run exited", more: true},
		{name: "counts stop and call A's g0run exited 1", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun, "call-a.exit": "1\n"})
			countsStop(t, dir)
		}, result: Fail, reason: "m04-media: ", more: true},
		{name: "endpoint.json changed and call A's g0run exited 1", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun, "call-a.exit": "1\n"})
			edit(t, dir, "samples.jsonl", func(s string) string {
				i := strings.Index(s, `{"at":1797794964.`)
				return s[:i] + strings.Replace(s[i:], `"endpointSHA":"`, `"endpointSHA":"0`, 1)
			})
		}, result: Fail, reason: "m04-kept: ", more: true},
		{name: "call A's log without its exit status", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun, "call-a.log": ""})
		}, result: Invalid, reason: "m04-kept: call-a: no exit status of g0run", more: true},
		{name: "N1's log without its exit status and run.json", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"call-n1.log": ""})
		}, result: Invalid, reason: "m04-new-call: call-n1: no exit status of g0run"},
		{name: "call A without its log and its exit status", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun, "call-n1.exit": "0\n"})
		}, result: Invalid, reason: "m04-kept: call-a: no exit status of g0run", more: true},
		{name: "N1 without its log and its exit status", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun, "call-a.exit": "0\n"})
		}, result: Invalid, reason: "m04-new-call: call-n1: no exit status of g0run"},
		{name: "call A's exit status unreadable", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun})
			if err := os.Mkdir(filepath.Join(dir, "call-a.exit"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, result: Invalid, reason: "m04-kept: ", more: true},
		{name: "no new call placed, admission Unknown", change: func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, "call-n1")); err != nil {
				t.Fatal(err)
			}
			for i := range 4 {
				n := fmt.Sprintf("call-n%d", i+1)
				write(t, dir, map[string]string{n + ".exit": "1\n", n + ".log": "", n + "-controlterms.json": `{"items": [{"status": {"admission": "Unknown"}}]}`})
			}
		}, result: Fail, reason: "m04-new-call: call-n1: not placed: "},
		{name: "a g0run without a directory before call N1", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"call-n0.exit": "1\n"})
		}, result: Invalid, reason: "m04-new-call: call-n0: UA logs missing: open "},
		{name: "nothing left of call N1", change: func(t *testing.T, dir string) {
			if err := os.Rename(filepath.Join(dir, "call-n1"), filepath.Join(dir, "call-n2")); err != nil {
				t.Fatal(err)
			}
		}, result: Invalid, reason: "m04-new-call: call-n2 has no call-n1 before it"},
		{name: "nothing left of a call on relay-1", change: journaled("ng-relay-1.journal", runA, "gone"), result: Invalid,
			reason: "m04-new-call: a relay's journal has call gone, "},
		{name: "nothing left of a later call on relay-3", change: journaled("ng-relay-3.journal", runN1, "gone"), result: Invalid,
			reason: "m04-new-call: a relay's journal has call gone, "},
		{name: "nothing left of a call, and N1 with an echo", change: func(t *testing.T, dir string) {
			journaled("ng-relay-1.journal", runA, "gone")(t, dir)
			leaked("call-n1", CallN.Callee, g0a.ToneAmplitude/8)(t, dir)
		}, result: Fail, reason: "m04-new-call: call-n1: "},
		{name: "a call of the load", change: func(t *testing.T, dir string) {
			journaled("ng-relay-1.journal", runA, "s-m04load-7")(t, dir)
			if err := os.Mkdir(filepath.Join(dir, "load"), 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, dir, map[string]string{"load/prefix.txt": "s-m04load-\n"})
		}, result: Pass},
		{name: "worker-b: nothing left of a call on relay-2", change: journaled("ng-relay-2.journal", "gone"), result: Invalid,
			reason: "m04-new-call: a relay's journal has call gone, ", b: true},
		{name: "only the log left of call N2", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"run.json": checkRun, "call-a.exit": "0\n", "call-n1.exit": "0\n", "call-n2.log": "",
				"call-n2-controlterms.json": `{"items": [{"status": {"admission": "Open"}}]}`})
		}, result: Invalid, reason: "m04-new-call: call-n2: UA logs missing: "},
		{name: "marked worker-b", change: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "variant.txt"), []byte(WorkerB+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, result: Invalid, reason: "setup: "},
		{name: "worker-b passes", change: func(*testing.T, string) {}, result: Pass, b: true},
		{name: "worker-b with the lab's files beside call N1", change: func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"call-n1.exit": "0\n", "call-n1.log": "", "call-n1-relayepochs.json": "{}"})
		}, result: Pass, b: true},
		{name: "worker-b without the events of relay-1's node", change: func(t *testing.T, dir string) {
			remove(t, dir, nodeA+"-events.jsonl")
		}, result: Pass, b: true},
		{name: "worker-b: relay-2 not Registrable", change: func(t *testing.T, dir string) {
			edit(t, dir, "before/relayepoch-2.json", func(s string) string { return strings.Replace(s, `"Registrable"`, `"Starting"`, 1) })
		}, result: Invalid, reason: "m04-precondition: ", b: true},
		{name: "worker-b: relay-1's record asked about block 2's set", change: func(t *testing.T, dir string) {
			edit(t, dir, "eo-watch.jsonl", func(s string) string {
				i := strings.Index(s, `{"at":1797853722.272404`)
				return s[:i] + strings.Replace(s[i:], `"setIDs":[443144]`, `"setIDs":[443144,448901]`, 1)
			})
		}, result: Fail, reason: "m04-other-record: ", b: true},
		{name: "worker-b: block 1 quarantined", change: quarantinedB, result: Fail, reason: "m04-other-record: ", b: true},
		{name: "worker-b: N1 by relay-2's journal", change: func(t *testing.T, dir string) {
			for _, j := range []string{"ng-relay-1.journal", "ng-relay-2.journal"} {
				if err := os.Remove(filepath.Join(dir, j)); err != nil {
					t.Fatal(err)
				}
			}
			offers(t, filepath.Join(dir, "ng-relay-1.journal"), "I7NkfKRYpMPjao9tYLsvLgFrlKKNU5by")
			offers(t, filepath.Join(dir, "ng-relay-2.journal"), "ABpQx8HeZt5.V6xQGOr4QM9Kh8sqsccd")
		}, result: Fail, reason: "m04-new-call: call-n1: ua-c got audio at 10.89.0.3 port 1604, not in block ep-6fe4d4fa148d4fa2b91af348", b: true},
		{name: "worker-b: relay-2's block Draining", change: func(t *testing.T, dir string) {
			edit(t, dir, "after/resourceslices.json", func(s string) string {
				i := strings.Index(s, `"timeAdded": "2026-12-21T11:47:52Z"`)
				return s[:i] + strings.Replace(s[i:], `"Serving"`, `"Draining"`, 1)
			})
		}, result: Fail, reason: "m04-available: ", b: true},
		{name: "worker-b: relay-2's journal cut", change: func(t *testing.T, dir string) {
			if err := os.Truncate(filepath.Join(dir, "ng-relay-2.journal"), 1<<16); err != nil {
				t.Fatal(err)
			}
		}, result: Invalid, reason: "m04-journal: ng-relay-2.journal has 65536 of ", b: true},
		{name: "worker-b: N2 not in relay-3's journal, relay-2's cut", change: func(t *testing.T, dir string) {
			relay3 := filepath.Join(dir, "ng-relay-3.journal")
			if err := errors.Join(os.Remove(relay3), os.Truncate(filepath.Join(dir, "ng-relay-2.journal"), 1<<16)); err != nil {
				t.Fatal(err)
			}
			offers(t, relay3, "another call")
		}, result: Fail, reason: "m04-new-call: call-n2: no relay's journal has the offer", more: true, b: true},
		{name: "worker-b: block 1 quarantined and relay-2's journal cut", change: func(t *testing.T, dir string) {
			quarantinedB(t, dir)
			if err := os.Truncate(filepath.Join(dir, "ng-relay-2.journal"), 1<<16); err != nil {
				t.Fatal(err)
			}
		}, result: Fail, reason: "m04-other-record: ", more: true, b: true},
		{name: "worker-b: held back on relay-2's set", change: func(t *testing.T, dir string) {
			r, err := Read(dir)
			if err != nil {
				t.Fatal(err)
			}
			edit(t, dir, "summary/node-dravoip-g1-g2-m04-worker2.log", func(s string) string {
				return s + r.Add.Add(time.Second).Format("2006/01/02 15:04:05") +
					` WARN periodic round failed err="the witness shows dialogs 1 on set 448900"` + "\n"
			})
		}, result: Fail, reason: "m04-not-held: ", b: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := fullRun
			if tc.b {
				run = runB
			}
			dir := run(t)
			tc.change(t, dir)
			result, reasons := Judge(dir)
			if result != tc.result || tc.reason == "" && len(reasons) > 0 || tc.reason != "" && (len(reasons) > 1 != tc.more || !strings.HasPrefix(reasons[0], tc.reason)) {
				t.Errorf("Judge() = %s, %q; want %s with a first reason starting %q, more %v", result, reasons, tc.result, tc.reason, tc.more)
			}
		})
	}
}
