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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

func TestVerdict(t *testing.T) {
	failed := Check{"m04-kept", errors.New("endpoint.json changed")}
	void := Check{"m04-new-call", fmt.Errorf("none of 4 new calls went to block 2: %w", ErrVoid)}
	passed := Check{"m04-media", nil}
	for _, tc := range []struct {
		name    string
		pre     error
		checks  []Check
		want    Result
		reasons []string
	}{
		{name: "passes", checks: []Check{passed, {"m04-witness", nil}}, want: Pass},
		{name: "precondition", pre: errors.New("call A ended"), checks: []Check{void, passed}, want: Invalid,
			reasons: []string{"m04-precondition: call A ended", "m04-new-call: none of 4 new calls went to block 2: void"}},
		{name: "a failure beats the precondition", pre: errors.New("call A ended"), checks: []Check{failed}, want: Fail,
			reasons: []string{"m04-kept: endpoint.json changed", "m04-precondition: call A ended"}},
		{name: "void", checks: []Check{passed, void}, want: Invalid, reasons: []string{"m04-new-call: none of 4 new calls went to block 2: void"}},
		{name: "a failure beside a void", checks: []Check{void, failed, passed}, want: Fail,
			reasons: []string{"m04-kept: endpoint.json changed", "m04-new-call: none of 4 new calls went to block 2: void"}},
	} {
		got, reasons := Verdict(tc.pre, tc.checks)
		if got != tc.want || !slices.Equal(reasons, tc.reasons) {
			t.Errorf("%s: Verdict() = %s, %q; want %s, %q", tc.name, got, reasons, tc.want, tc.reasons)
		}
	}
}

func TestNewCall(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/newcall")); err != nil {
		t.Fatal(err)
	}
	n1, n2 := filepath.Join(dir, "call-n1"), filepath.Join(dir, "call-n2")
	record(t, n1, CallN)
	record(t, n2, CallN)
	// lab is call N2 as the lab places it, between ua-a and ua-b; lab2 has
	// ua-c's and ua-d's tones in those directories.
	lab, lab2 := filepath.Join(dir, "call-lab"), filepath.Join(dir, "call-lab2")
	byA := g0a.Call{Caller: CallA.Caller, Callee: CallA.Callee, Duration: CallN.Duration}
	for _, d := range []string{lab, lab2} {
		for from, to := range map[string]string{CallN.Caller: CallA.Caller, CallN.Callee: CallA.Callee} {
			if err := os.CopyFS(filepath.Join(d, to), os.DirFS(filepath.Join(n2, from))); err != nil {
				t.Fatal(err)
			}
		}
	}
	record(t, lab, byA)
	// failed is lab and served is n1, each with g0run's exit 1; killed is
	// lab with exit 143; lab2's call fails, and its g0run too.
	failed, served, killed := filepath.Join(dir, "call-failed"), filepath.Join(dir, "call-served"), filepath.Join(dir, "call-killed")
	for d, from := range map[string]string{failed: lab, served: n1, killed: lab} {
		if err := os.CopyFS(d, os.DirFS(from)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, dir, map[string]string{"call-lab.exit": "0\n", "call-failed.exit": "1\n", "call-lab2.exit": "1\n", "call-served.exit": "1\n",
		"call-killed.exit": "143\n", "call-nologs.exit": "1\n", "call-lost.exit": "0\n"})
	// stopped adds a call without UA logs whose g0run exited 1, with the
	// ControlTerm's admission after it and g0run's reason.
	stopped := func(name, admission, reason string) string {
		d := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Join(d, "lab"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, dir, map[string]string{name + ".exit": "1\n", name + "/lab/verdict.json": fmt.Sprintf(`{"parts": [{"name": "smoke", "reasons": [%q]}]}`, reason),
			name + "-controlterms.json": fmt.Sprintf(`{"items": [{"metadata": {"name": "kamailio-0"}, "status": {"admission": %q}}]}`, admission)})
		return d
	}
	const ssh = "execution/push-inputs: ssh 192.168.130.14: exit status 255"
	closed := stopped("call-closed", "Closed", ssh)
	reopened := stopped("call-reopened", "Open", `execution/workload: ControlTerm kamailio-0 has admission "Unknown", want Open`)
	noPod := stopped("call-nopod", "Open", "precondition/image-id: no Pod of relay relay-1")
	noTerm := stopped("call-noterm", "Open", ssh)
	write(t, dir, map[string]string{"call-noterm-controlterms.json": `{"items": []}`})
	noID := stopped("call-notstarted", "Open", "precondition/image-id: voip-ns1/relay-3: relay-3/relay has no container ID yet")
	noImage := stopped("call-noimage", "Open", "precondition/image-id: voip-ns1/relay-3: relay-3/relay has no container ID yet: ErrImagePull")
	byLab := stopped("call-bylab", "Open", ssh)
	// oneLog and oneLog2 have only the caller's and the callee's log, each
	// with a 503.
	refused := func(name, side, prefix string) string {
		d := stopped(name, "Open", "execution/pull-outputs: ssh 192.168.130.15: exit status 255")
		if err := os.MkdirAll(filepath.Join(d, side, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, d, map[string]string{side + "/out/pjsua.log": fmt.Sprintf("12:00:01.000 %22s  %s 400 bytes msg:\n", "pjsua_core.c", prefix) + "SIP/2.0 503 Service Unavailable\r\n" +
			"Call-ID: c1\r\nCSeq: 1 INVITE\r\nFrom: <sip:ua-a@10.89.0.221>;tag=f\r\nTo: <sip:ua-b@10.89.0.222>\r\nContent-Length: 0\r\n\r\n\n--end msg--\n"})
		return d
	}
	oneLog, oneLog2 := refused("call-onelog", CallA.Caller, "RX"), refused("call-onelog2", CallA.Callee, "TX")
	cutLogs := refused("call-cutlogs", CallA.Caller, "RX")
	if err := os.MkdirAll(filepath.Join(cutLogs, CallA.Callee, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, cutLogs, map[string]string{CallA.Callee + "/out/pjsua.log": ""})
	// like adds a copy of call N2 with ua-c's log changed.
	like := func(name string, change func(string) string) string {
		d := filepath.Join(dir, name)
		if err := os.CopyFS(d, os.DirFS(n2)); err != nil {
			t.Fatal(err)
		}
		edit(t, d, "ua-c/out/pjsua.log", change)
		return d
	}
	const end, ok = "12:01:20.000 ", "12:01:00.100 "
	unrecorded := like("call-unrecorded", func(s string) string { return s })
	remove(t, unrecorded, filepath.Join("ua-c", "out", filepath.Base(g0a.RecFile)))
	cutLog := like("call-cutlog", func(s string) string { return s[:strings.Index(s, end)] })
	cutCallee := like("call-cutcallee", func(s string) string { return s })
	edit(t, cutCallee, "ua-d/out/pjsua.log", func(s string) string { return s[:strings.Index(s, end)] })
	cutSilent := like("call-cutsilent", func(s string) string { return s[:strings.Index(s, end)] })
	recorded(t, dir, "call-cutsilent", CallN.Caller, func(s []int16) []int16 { clear(s); return s })
	noAnswer := like("call-noanswer", func(s string) string { return s[:strings.Index(s, ok)] })
	unanswered := like("call-unanswered", func(s string) string { return s[:strings.Index(s, ok)] + s[strings.Index(s, end):] })
	gone := errors.New("gone")
	offer := func(call string) []journal.Record {
		return []journal.Record{{Kind: journal.Request, ID: "k", CallID: call}, {Kind: journal.Reply, ID: "k", CallID: call, Result: "ok"}}
	}
	block1 := v1alpha1.BlockEntry{Name: "b1", AdvertisedIP: "10.89.0.3", MediaFirst: 1100, MediaLast: 1355}
	block2 := v1alpha1.BlockEntry{Name: "b2", AdvertisedIP: "10.89.0.3", MediaFirst: 1400, MediaLast: 1655}
	// relay-2's block, on worker-b's address: call N2's SDPs are not in it.
	blockW := v1alpha1.BlockEntry{Name: "w", AdvertisedIP: "10.89.0.4", MediaFirst: 1400, MediaLast: 1655}
	relay3 := v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: "b2"}, Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Registrable"}}}
	cut := errors.New("ng.journal is cut")
	pending, other := relay3, relay3
	pending.Status.Node.Phase = "Starting"
	other.Spec.Block = "b9"
	for _, tc := range []struct {
		name       string
		calls      []string
		relay3     v1alpha1.RelayEpoch
		j1, j2, j3 []journal.Record
		// Why relay-3's RelayEpoch is lost, or j1 or j3 is not whole.
		lost, cut1, cut3 error
		want             string // in the error; "" for none
		void             bool
	}{
		{name: "second call on block 2", calls: []string{n1, n2}, relay3: relay3, j1: offer("n1"), j3: offer("n2")},
		{name: "no call on block 2", calls: []string{n1}, relay3: relay3, j1: offer("n1"), want: "none of 1 new calls", void: true},
		{name: "on block 2 by the journal, not by the SDP", calls: []string{n1}, relay3: relay3, j3: offer("n1"),
			want: "not in block b2"},
		{name: "a call on block 1 out of block 1", calls: []string{n2}, relay3: relay3, j1: offer("n2"), want: "not in block b1"},
		{name: "in no journal", calls: []string{n1}, relay3: relay3, want: "no relay's journal has the offer"},
		{name: "on block 1, relay-1's journal cut", calls: []string{n1}, relay3: relay3, cut1: cut, want: "the journal read has no offer", void: true},
		{name: "on block 1, relay-3's journal cut", calls: []string{n1}, relay3: relay3, cut3: cut, want: "no relay's journal has the offer"},
		{name: "on block 1, relay-1's journal cut after its seal", calls: []string{n1}, relay3: relay3, j1: []journal.Record{{Kind: journal.Seal}}, cut1: cut,
			want: "no relay's journal has the offer"},
		{name: "on block 2, relay-3's journal cut", calls: []string{n2}, relay3: relay3, cut3: cut, want: "the journal read has no offer", void: true},
		{name: "on block 2, relay-1's journal cut", calls: []string{n2}, relay3: relay3, cut1: cut, want: "no relay's journal has the offer"},
		{name: "a failing call on block 2, relay-3's journal cut", calls: []string{lab2}, relay3: relay3, cut3: cut, want: "does not hear"},
		{name: "on block 1, relay-1's journal cut, then a failing call on block 2", calls: []string{n1, lab2}, relay3: relay3, j3: offer("n2"),
			cut1: cut, want: "does not hear"},
		{name: "relay-3 on another block", calls: []string{n2}, relay3: other, j3: offer("n2"), want: "on block b9"},
		{name: "relay-3 not Registrable", calls: []string{n2}, relay3: pending, j3: offer("n2"), want: `"Starting", want b2 and Registrable`},
		{name: "the lab's call between ua-a and ua-b", calls: []string{lab}, relay3: relay3, j3: offer("n2")},
		{name: "the lab's call, g0run exited 1", calls: []string{failed}, relay3: relay3, j3: offer("n2"),
			want: "call-failed: g0run exited 1", void: true},
		{name: "the lab's call, g0run ended by SIGTERM", calls: []string{killed}, relay3: relay3, j3: offer("n2"),
			want: "call-killed: g0run exited 143", void: true},
		{name: "no UA logs, g0run exited 1", calls: []string{filepath.Join(dir, "call-nologs")}, relay3: relay3,
			want: "UA logs missing: open " + filepath.Join(dir, "call-nologs-controlterms.json"), void: true},
		{name: "no UA logs, admission Closed", calls: []string{closed, n2}, relay3: relay3, j3: offer("n2"), want: `call-closed: not placed: the ControlTerms' admission after it is ["kamailio-0 Closed"]`},
		{name: "no UA logs, admission Unknown when g0run read it", calls: []string{reopened}, relay3: relay3, want: `call-reopened: not placed: execution/workload: ControlTerm kamailio-0 has admission "Unknown"`},
		{name: "no UA logs, no ControlTerm", calls: []string{noTerm}, relay3: relay3, want: "call-noterm: not placed: the ControlTerms' admission after it is []"},
		{name: "no UA logs, no Pod of relay-1", calls: []string{noPod}, relay3: relay3, want: "call-nopod: not placed: precondition/image-id: no Pod"},
		{name: "no UA logs, relay-3 not started", calls: []string{noID}, relay3: relay3, want: "call-notstarted: not placed: precondition/image-id: voip-ns1/relay-3: relay-3/relay has no container ID yet"},
		{name: "no UA logs, relay-3's image not pulled", calls: []string{noImage}, relay3: relay3, want: "relay-3/relay has no container ID yet: ErrImagePull: call-noimage: g0run exited 1: void", void: true},
		{name: "no UA logs, stopped by the lab", calls: []string{byLab}, relay3: relay3, want: "UA logs missing: " + ssh + ": call-bylab: g0run exited 1: void", void: true},
		{name: "only the caller's log, with a 503", calls: []string{oneLog}, relay3: relay3, want: "call-onelog: INVITE refused with 503"},
		{name: "only the callee's log, with a 503", calls: []string{oneLog2}, relay3: relay3, want: "call-onelog2: INVITE refused with 503"},
		{name: "both logs cut, the caller's with a 503", calls: []string{cutLogs}, relay3: relay3, want: "call-cutlogs: INVITE refused with 503"},
		{name: "no UA logs, g0run exited 1, then a failing call on block 2", calls: []string{filepath.Join(dir, "call-nologs"), lab2}, relay3: relay3,
			j3: offer("n2"), want: "does not hear"},
		{name: "no UA logs, g0run exited 0", calls: []string{filepath.Join(dir, "call-lost")}, relay3: relay3, want: "pjsua.log: no such file", void: true},
		{name: "on block 2, relay-3's RelayEpoch lost", calls: []string{n2}, lost: gone, j3: offer("n2"), want: "gone", void: true},
		{name: "relay-3's journal lost", calls: []string{n2}, relay3: relay3, cut3: gone, want: "call-n2: the journal read has no offer", void: true},
		{name: "relay-1's journal lost, on block 2", calls: []string{n2}, relay3: relay3, cut1: gone, j3: offer("n2")},
		{name: "relay-1's journal lost, on block 1", calls: []string{n1}, relay3: relay3, cut1: gone, want: "call-n1: the journal read has no offer", void: true},
		{name: "not heard, everything else lost", calls: []string{lab2}, lost: gone, cut3: gone, cut1: gone, want: "does not hear"},
		{name: "refused, everything else lost", calls: []string{oneLog}, lost: gone, cut3: gone, cut1: gone, want: "INVITE refused with 503"},
		{name: "a recording missing", calls: []string{unrecorded}, relay3: relay3, j3: offer("n2"), want: "call-unrecorded: ua-c does not hear ua-d: no recording", void: true},
		{name: "a recording missing, audio not in block 2", calls: []string{unrecorded}, relay3: relay3, j1: offer("n2"), want: "not in block b1"},
		{name: "a UA log cut", calls: []string{cutLog}, relay3: relay3, j3: offer("n2"), want: "call-cutlog: a UA's log ends before pjsua did", void: true},
		{name: "the callee's log cut", calls: []string{cutCallee}, relay3: relay3, j3: offer("n2"), want: "call-cutcallee: a UA's log ends before pjsua did", void: true},
		{name: "a UA log cut, its recording silent", calls: []string{cutSilent}, relay3: relay3, j3: offer("n2"), want: "does not hear", void: true},
		{name: "a UA log cut before the 200", calls: []string{noAnswer}, relay3: relay3, j3: offer("n2"), want: "call-noanswer: caller: caller got no 200", void: true},
		{name: "never answered", calls: []string{unanswered}, relay3: relay3, j3: offer("n2"), want: "call-unanswered: caller: caller got no 200"},
		{name: "a call on block 1 with g0run's exit 1, then one on block 2", calls: []string{served, n2}, relay3: relay3,
			j1: offer("n1"), j3: offer("n2"), want: "call-served: g0run exited 1", void: true},
		{name: "a call on block 1 with g0run's exit 1, then a failing one on block 2", calls: []string{served, lab2}, relay3: relay3,
			j1: offer("n1"), j3: offer("n2"), want: "does not hear"},
		{name: "a call on block 2, then a refused one", calls: []string{n2, oneLog}, relay3: relay3, j3: offer("n2"), want: "call-onelog: INVITE refused with 503"},
		{name: "a call on block 2, then one that is not heard", calls: []string{n2, lab2}, relay3: relay3, j3: offer("n2"), want: "does not hear"},
		{name: "a call on block 2, then one with a UA log cut", calls: []string{n2, cutLog}, relay3: relay3, j3: offer("n2"),
			want: "call-cutlog: a UA's log ends before pjsua did", void: true},
		{name: "a call on block 2, then one on block 1", calls: []string{n2, n1}, relay3: relay3, j1: offer("n1"), j3: offer("n2")},
		{name: "ua-c's tone in ua-a's directory", calls: []string{lab2}, relay3: relay3, j3: offer("n2"), want: "does not hear"},
		{name: "first call on relay-2's block", calls: []string{n2, n1}, relay3: relay3, j1: offer("x"), j2: offer("n2"), j3: offer("n1"),
			want: "not in block w"},
	} {
		err := NewCall(tc.calls, true, tc.relay3, tc.lost, Served{tc.j3, tc.cut3, block2}, Served{tc.j1, tc.cut1, block1}, Served{tc.j2, nil, blockW})
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) || errors.Is(err, ErrVoid) != tc.void {
			t.Errorf("%s: NewCall() = %v, want %q, void %v", tc.name, err, tc.want, tc.void)
		}
	}
	// Call N1's caller got port 1100 and its callee 1102.
	narrow := block1
	narrow.MediaLast = 1101
	for _, tc := range []struct {
		on1  Served
		want string
	}{
		{Served{offer("n1"), nil, narrow}, "ua-d got audio at 10.89.0.3 port 1102"},
		{Served{nil, cut, narrow}, "no relay's journal has the offer"},
	} {
		err := NewCall([]string{n1}, true, relay3, nil, Served{nil, nil, block2}, tc.on1)
		if err == nil || errors.Is(err, ErrVoid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("NewCall() with block 1 up to port 1101 and its journal cut %v = %v, want %q", tc.on1.Cut, err, tc.want)
		}
	}
	// Without relay-3's RelayEpoch its block, which may have the call, is not known.
	err := NewCall([]string{n2}, true, v1alpha1.RelayEpoch{}, gone, Served{Cut: cut}, Served{Block: block1})
	if !errors.Is(err, ErrVoid) {
		t.Errorf("NewCall() with relay-3's RelayEpoch lost and its journal cut = %v, want void", err)
	}
}

// The run in testdata/run, a kind run judged PASS: the Call-IDs of call A
// and of call N1, and block 2.
const (
	runA, runN1 = "WV-m9PpMV.aRi6AJvRFLKYTg4nRztAoh", "IjZl5tN7sVnsecAnBo2Ko9kkLH9-RsuB"
	runBlock2   = "ep-07a36548a47372911d23e6c6"
)

// fullRun copies testdata/run to a new directory and adds what is too
// large to keep there: the relays' journals with the offers of call A
// and call N1 answered ok, and the calls' recordings. It also adds the
// settings of g2.cfg, which only a lab run reads back.
func fullRun(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/run")); err != nil {
		t.Fatal(err)
	}
	offers(t, filepath.Join(dir, "ng-relay-1.journal"), runA)
	offers(t, filepath.Join(dir, "ng-relay-3.journal"), runN1)
	record(t, filepath.Join(dir, "call-a"), CallA)
	record(t, filepath.Join(dir, "call-n1"), CallN)
	for _, at := range []string{"g2-start", "g2"} {
		if err := os.CopyFS(filepath.Join(dir, "record", at, "kamailio"), os.DirFS("../../g1/testdata/g2record/record/g2/kamailio")); err != nil {
			t.Fatal(err)
		}
	}
	if err := g2.WriteCfgReads(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// runB is fullRun for testdata/runb, a kind run of WorkerB judged PASS.
// There N1 went to relay-1 and N2 to relay-3, on block 2.
func runB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/runb")); err != nil {
		t.Fatal(err)
	}
	offers(t, filepath.Join(dir, "ng-relay-1.journal"), "I7NkfKRYpMPjao9tYLsvLgFrlKKNU5by", "ABpQx8HeZt5.V6xQGOr4QM9Kh8sqsccd")
	offers(t, filepath.Join(dir, "ng-relay-2.journal"))
	offers(t, filepath.Join(dir, "ng-relay-3.journal"), "2d3Y4H-fsouMF35Zej64RzEINOLwC64W")
	record(t, filepath.Join(dir, "call-a"), CallA)
	record(t, filepath.Join(dir, "call-n1"), CallN)
	record(t, filepath.Join(dir, "call-n2"), CallN)
	return dir
}

func TestCounted(t *testing.T) {
	dir := fullRun(t)
	r, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	av, _ := r.Available(runBlock2)
	b, err := os.ReadFile(filepath.Join(dir, "counts.txt"))
	if err != nil {
		t.Fatal(err)
	}
	counts, err := g2.ReadCounts(b)
	if err != nil {
		t.Fatal(err)
	}
	flat := slices.Clone(counts)
	for i := range flat {
		if c := flat[i]; c.At.After(r.Add) && c.At.Before(av) {
			flat[i].Packets = flat[i-1].Packets
		}
	}
	early := slices.DeleteFunc(slices.Clone(counts), func(c g2.Count) bool { return c.At.After(av.Add(5 * time.Second)) })
	before := slices.DeleteFunc(slices.Clone(counts), func(c g2.Count) bool { return c.At.After(r.Add.Add(-2 * Margin)) })
	late := slices.DeleteFunc(slices.Clone(counts), func(c g2.Count) bool { return c.At.Before(r.Add) })
	for _, tc := range []struct {
		name   string
		counts []g2.Count
		want   string // in the error; "" for none
		void   bool
	}{
		{name: "passes", counts: counts},
		{name: "counts stop rising in the step", counts: flat, want: "packets a second"},
		{name: "counts end before 10 s after Available", counts: early, want: "the counts go from ", void: true},
		{name: "counts start after the addition", counts: late, want: "the counts go from ", void: true},
		{name: "counts end before the addition", counts: before, want: "the counts go from ", void: true},
		{name: "counts stop rising and end early", counts: slices.DeleteFunc(slices.Clone(flat), func(c g2.Count) bool { return c.At.After(av) }), want: "packets a second"},
		{name: "no counts", want: "no counts", void: true},
	} {
		if err := Counted(tc.counts, r.Add, av.Add(10*time.Second)); tc.want == "" && err != nil ||
			tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) || errors.Is(err, ErrVoid) != tc.void {
			t.Errorf("%s: Counted() = %v, want %q, void %v", tc.name, err, tc.want, tc.void)
		}
	}
}
