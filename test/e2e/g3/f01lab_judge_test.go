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

package g3

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labMedia is a packet of relay-a's to a UA's port at second s.
func labMedia(to string, s float64) capture.UDP {
	return capture.UDP{At: at(s), Src: netip.MustParseAddrPort("10.77.0.11:30000"), Dst: netip.MustParseAddrPort(to), Payload: make([]byte, 12)}
}

// labEvents is the log of dra-voip-node with block's moves.
func labEvents(t *testing.T, block string, moves ...string) string {
	t.Helper()
	var log strings.Builder
	for i, m := range moves {
		var s float64
		var from, to string
		if _, err := fmt.Sscan(m, &s, &from, &to); err != nil {
			t.Fatal(err)
		}
		e := state(block, s, from, to)
		e.Seq = uint64(i + 1)
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(&log, "dravoip-event %s\n", b)
	}
	return log.String()
}

// writeF01Lab writes a run of f01lab.sh whose relay-a was killed at 20 s
// and whose block then went to Quarantined, and returns its capture. The
// call through relay-b has no files.
func writeF01Lab(t *testing.T, dir string) []capture.UDP {
	t.Helper()
	pod := func(p corev1.Pod) string {
		p.Namespace, p.ResourceVersion = "voip-ns1", "1"
		b, err := json.Marshal(map[string]any{"type": "MODIFIED", "object": p})
		if err != nil {
			t.Fatal(err)
		}
		return at(21).Format(time.RFC3339Nano) + " " + string(b) + "\n"
	}
	claim := `{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "%s"}]}}}}`
	files := map[string]string{
		"held.json": "{}", "watch-whole": "", "labcap.exit": "0\n",
		"capture/bridge.json":   `{"Stop": {"ExitCode": 0, "Signaled": true, "DropsKnown": true, "KernelDrops": 0}}`,
		"marks.tsv":             "kill\t1020.0\nkilled\t1020.1\nhangup\t1080.0\n",
		"kill.json":             fmt.Sprintf(`{"alive": true, "at": %d}`, at(20.05).UnixNano()),
		"procs-before.txt":      "10 5 voip-relay\n11 6 rtpengine\n",
		"topology.json":         `{"Relays": [{"Name": "relay-1", "IP": "10.77.0.11", "MediaMin": 30000, "MediaMax": 30063}, {"Name": "relay-2", "IP": "10.77.0.12", "MediaMin": 30000, "MediaMax": 30063}]}`,
		"claim-a.json":          fmt.Sprintf(claim, "b1"),
		"claim-b.json":          fmt.Sprintf(claim, "b2"),
		"node-worker-a.log":     labEvents(t, "b1", "5 Starting Serving", "21 Serving Quarantined"),
		"node-worker-b.log":     labEvents(t, "b2", "6 Starting Serving"),
		"relayepochs.json":      `{"items": [{"spec": {"claimUID": "u1"}, "status": {"node": {"endReason": "UnplannedEnd"}}}]}`,
		"blockquarantines.json": `{"kind": "List", "items": [{"spec": {"block": "b1", "reason": "UnplannedEnd"}}]}`,
		"pods-watch.json":       pod(relayA("p1", corev1.PodFailed, &corev1.ContainerStateTerminated{ExitCode: 1, Message: "rtpengine exited: signal: killed"})),
	}
	set := func(s float64, version, spec string) string {
		return fmt.Sprintf("%s {\"type\": \"MODIFIED\", \"object\": {\"metadata\": {\"name\": \"set-1\", \"uid\": \"s1\", \"resourceVersion\": \"%s\"}, \"spec\": {\"setID\": 1, %s}}}\n",
			at(s).Format(time.RFC3339Nano), version, spec)
	}
	files["setauthorities-watch.json"] = set(15, "1", `"claimUID": "u1", "candidate": true`) + set(23, "2", `"claimUID": "u1"`)
	sample := func(s float64, call string) string {
		return fmt.Sprintf("at %d\n{\n\tcall-id: %s\n}\nend\n", at(s).UnixNano(), call)
	}
	files["dialogs.log"] = sample(19, "c1") + sample(79, "c1") + sample(80, "c2") + sample(81, "c0")
	files["other.json"] = `{"call": [], "new-0": [], "new-1": [], "new-2": [], "new-3": []}`
	for i, result := range []string{"SIP/2.0 503 Media Relay Timeout", "SIP/2.0 200 OK", "SIP/2.0 200 OK", "SIP/2.0 200 OK"} {
		call := fmt.Sprintf("other/calls/new-%d", i)
		files[call+"/ua-c/out/steps.jsonl"] = fmt.Sprintf(`{"id": "call", "start": %q, "result": %q}`+"\n", at(20.5+float64(i)).Format(time.RFC3339Nano), result)
		if i > 0 {
			writeProbe(t, filepath.Join(dir, call), "10.77.0.12:30004", at(22), at(23), 49+i-1)
		}
	}
	var udps []capture.UDP
	for i, call := range f01Held {
		files[call+"/ua-a/out/steps.jsonl"] = fmt.Sprintf(`{"id": "call", "callID": "c%d", "result": "SIP/2.0 200 OK"}`+"\n"+`{"id": "bye", "start": %q, "result": "SIP/2.0 200 OK"}`+"\n",
			i+1, at(80).Format(time.RFC3339Nano))
		for j, ua := range []string{"ua-a", "ua-b"} {
			to := fmt.Sprintf("10.77.0.%d:%d", 21+j, 4000+2*i)
			files[call+"/"+ua+"/out/rtp-in.tsv"] = packets(at(11), 3, to, "a")
			udps = append(udps, labMedia(to, 11), labMedia(to, 19.9))
		}
	}
	for f, s := range files {
		writeFile(t, filepath.Join(dir, f), s)
	}
	return udps
}

func TestF01LabJudge(t *testing.T) {
	t.Parallel()
	const good = "f01-precondition holds, f01-kill holds, f01-one-rtpengine holds, f01-media-stopped holds, f01-other-call void, f01-relay-end holds, f01-block-end holds, f01-record holds"
	with := func(kind, result string) string {
		i := strings.Index(good, kind)
		_, rest, _ := strings.Cut(good[i+len(kind)+1:], ",")
		if rest != "" {
			rest = "," + rest
		}
		return good[:i] + kind + " " + result + rest
	}
	noRecord := func(want string) string { return strings.Replace(want, "f01-record holds", "f01-record void", 1) }
	file := func(name, s string) func(*testing.T, string) {
		return func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, name), s) }
	}
	late := labMedia("10.77.0.21:4000", 20.7)
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, dir string)
		more []capture.UDP
		want string
	}{
		{name: "as F01 expects", want: good},
		{name: "relay-a goes on", more: []capture.UDP{late}, want: with("f01-media-stopped", "fail")},
		{name: "labcap failed", edit: file("labcap.exit", "1\n"), want: noRecord(with("f01-media-stopped", "void"))},
		{name: "relay-a goes on, and packets dropped", edit: file("capture/bridge.json", `{"Stop": {"Signaled": true, "DropsKnown": true, "KernelDrops": 3}}`), more: []capture.UDP{late},
			want: noRecord(with("f01-media-stopped", "fail"))},
		{name: "media only from the kill on", edit: file("marks.tsv", "kill\t1010.0\nkilled\t1010.1\nhangup\t1080.0\n"),
			want: noRecord(strings.Replace(with("f01-media-stopped", "fail"), "f01-kill holds", "f01-kill void", 1))},
		{name: "two RTPengines", edit: file("procs-before.txt", "11 6 rtpengine\n12 7 rtpengine\n"), want: with("f01-one-rtpengine", "fail")},
		{name: "an rtpengine without its argv", edit: file("procs-before.txt", "11 6 rtpengine\n12 7 rtpengine?Z\n"), want: with("f01-one-rtpengine", "void")},
		{name: "no RTPengine listed", edit: file("procs-before.txt", "10 5 voip-relay\n"), want: with("f01-one-rtpengine", "void")},
		{name: "a call without media", edit: file(f01Held[1]+"/ua-b/out/rtp-in.tsv", ""), want: noRecord(with("f01-kill", "void"))},
		{name: "relay-b's block moves", edit: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "node-worker-b.log"), labEvents(t, "b2", "6 Starting Serving", "30 Serving Quarantined"))
		}, want: with("f01-other-call", "fail")},
		{name: "relay-b's block moves, and a call's log is cut", edit: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "node-worker-b.log"), labEvents(t, "b2", "6 Starting Serving", "30 Serving Quarantined"))
			writeFile(t, filepath.Join(dir, f01Held[0], "ua-a/out/rtp-in.tsv"), packets(at(11), 3, "10.77.0.21:4000", "a")+"x")
		}, want: strings.Replace(with("f01-other-call", "fail"), "f01-kill holds", "f01-kill void", 1)},
		{name: "a block cleaned, and no quarantines read", edit: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "node-worker-a.log"), labEvents(t, "b1", "5 Starting Serving", "21 Serving Cleaning"))
			writeFile(t, filepath.Join(dir, "blockquarantines.json"), "{")
		}, want: with("f01-block-end", "fail")},
		{name: "no BlockQuarantine", edit: file("blockquarantines.json", `{"kind": "List", "items": []}`), want: with("f01-block-end", "fail")},
		{name: "quarantines without items", edit: file("blockquarantines.json", "{}"), want: with("f01-block-end", "void")},
		{name: "quarantines not read", edit: file("blockquarantines.json", "{"), want: with("f01-block-end", "void")},
		{name: "epochs not read", edit: file("relayepochs.json", ""), want: noRecord(with("f01-block-end", "void"))},
		{name: "another end reason", edit: file("relayepochs.json", `{"items": [{"spec": {"claimUID": "u1"}, "status": {"node": {"endReason": "PlannedEnd"}}}]}`), want: with("f01-block-end", "fail")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			udps := append(writeF01Lab(t, dir), tc.more...)
			pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
			if tc.edit != nil {
				tc.edit(t, dir)
			}
			obs, err := F01(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := labKinds(obs); got != tc.want {
				t.Errorf("F01() = %s, want %s\n%+v", got, tc.want, obs)
			}
		})
	}
}

// A run whose kill hit no RTPengine, and whose relay-a runs on, is INVALID,
// and a fault that no kill explains still fails it.
func TestF01LabNoKillVerdict(t *testing.T) {
	const rest = "f01-media-stopped void, f01-other-call %s, f01-relay-end void, f01-block-end void, f01-record holds"
	for _, tc := range []struct{ name, file, s, want, verdict string }{
		{"no fault", "", "", "f01-precondition void, f01-kill holds, f01-one-rtpengine holds, " + fmt.Sprintf(rest, "void"), "INVALID"},
		{"two RTPengines", "procs-before.txt", "11 6 rtpengine\n12 7 rtpengine\n", "f01-killed void, f01-kill holds, f01-one-rtpengine fail, " + fmt.Sprintf(rest, "void"), "FAIL"},
		{"relay-b's block moves", "node-worker-b.log", labEvents(t, "b2", "6 Starting Serving", "30 Serving Quarantined"),
			"f01-killed void, f01-kill holds, f01-one-rtpengine holds, " + fmt.Sprintf(rest, "fail"), "FAIL"},
	} {
		dir := t.TempDir()
		udps := append(writeF01Lab(t, dir), labMedia("10.77.0.21:4000", 20.7))
		pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
		p := relayA("p1", corev1.PodRunning, nil)
		p.Namespace, p.ResourceVersion = "voip-ns1", "1"
		running, err := json.Marshal(map[string]any{"type": "MODIFIED", "object": p})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "pods-watch.json"), at(21).Format(time.RFC3339Nano)+" "+string(running)+"\n")
		writeFile(t, filepath.Join(dir, "kill.json"), fmt.Sprintf(`{"alive": false, "at": %d}`, at(20.05).UnixNano()))
		writeFile(t, filepath.Join(dir, "node-worker-a.log"), labEvents(t, "b1", "5 Starting Serving"))
		writeFile(t, filepath.Join(dir, "blockquarantines.json"), `{"kind": "List", "items": []}`)
		if tc.file != "" {
			writeFile(t, filepath.Join(dir, tc.file), tc.s)
		}
		obs, err := F01(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := labKinds(obs); got != tc.want || verdict(obs) != tc.verdict {
			t.Errorf("%s: F01() = %s %s, want %s %s\n%+v", tc.name, verdict(obs), got, tc.verdict, tc.want, obs)
		}
	}
}

// TestF01LabBlockEnd: a log of worker-a that lacks events fails relay-a's
// block only for a move that it has.
func TestF01LabBlockEnd(t *testing.T) {
	// lossy is the log of moves without its first event.
	lossy := func(moves ...string) string {
		_, rest, _ := strings.Cut(labEvents(t, "b1", moves...), "\n")
		return rest
	}
	right := labEvents(t, "b1", "5 Starting Serving", "21 Serving Quarantined")
	wrong := labEvents(t, "b1", "5 Starting Serving", "21 Serving Cleaning")
	for _, tc := range []struct{ name, log, want, why string }{
		{"whole", right, "holds", ""},
		{"empty", "", "void", "node-worker-a.log: "},
		{"without the state at the kill", lossy("5 Starting Serving", "21 Serving Quarantined"), "void", "node-worker-a.log: process "},
		{"without the move after the kill", lossy("4 Free Starting", "5 Starting Serving"), "void", "node-worker-a.log: process "},
		{"without the move to Serving", lossy("4 Cleaning Free", "5 Free Starting", "21 Serving Quarantined"), "void", "node-worker-a.log: process "},
		{"with a wrong move", lossy("4 Free Starting", "5 Starting Serving", "21 Serving Cleaning"), "fail", `from "Serving" to "Cleaning"`},
		{"cut after the right move", right + "dravoip", "void", "node-worker-a.log: "},
		{"cut after a wrong move", wrong + "dravoip", "fail", `from "Serving" to "Cleaning"`},
		{"with a broken line for the move", labEvents(t, "b1", "5 Starting Serving") + "dravoip-event {\n", "void", "node-worker-a.log: "},
		{"with a broken line after the right move", right + "dravoip-event {\n", "void", "node-worker-a.log: "},
		{"with a broken line after a wrong move", wrong + "dravoip-event {\n", "fail", `from "Serving" to "Cleaning"`},
	} {
		dir := t.TempDir()
		writeF01Lab(t, dir)
		writeFile(t, filepath.Join(dir, "node-worker-a.log"), tc.log)
		o := readF01Lab(dir).blockEnd()
		if got := strings.Join(reasons(o), "\n"); string(o.Result) != tc.want || !strings.Contains(got, tc.why) {
			t.Errorf("a log %s: %s %s, want %s for %q", tc.name, o.Result, got, tc.want, tc.why)
		}
	}
}

// f01-other-call needs worker-b's log to show that relay-b's block did not
// move.
func TestF01LabOtherBlock(t *testing.T) {
	serving := labEvents(t, "b2", "5 Free Starting", "6 Starting Serving")
	for _, tc := range []struct{ name, log, want string }{
		{"whole", serving, ""},
		{"empty", "", "node-worker-b.log"},
		{"of a process that started after the kill", labEvents(t, "b1", "30 Free Starting"), `in state "" at the kill, not Serving`},
		{"without its first event", serving[strings.Index(serving, "\n")+1:], "node-worker-b.log: process "},
		{"cut", serving + "dravoip", "node-worker-b.log: the log ends in"},
	} {
		dir := t.TempDir()
		writeF01Lab(t, dir)
		writeFile(t, filepath.Join(dir, "node-worker-b.log"), tc.log)
		got := strings.Join(reasons(readF01Lab(dir).otherCall(sip.Run{})), "\n")
		if tc.want == "" && strings.Contains(got, "node-worker-b.log") || !strings.Contains(got, tc.want) {
			t.Errorf("a log %s: %s, want %q in it", tc.name, got, tc.want)
		}
	}
}

// f01-other-call fails on media from outside the call, but for what a relay
// sent on in a run of ua-c's calls that the driver gave up. If that run was
// not read, a relay's media before the call's INVITE leaves it void.
func TestF01LabTried(t *testing.T) {
	// G0b's call from ua-a to ua-b stands for the one judged.
	call, _, err := capture.ReadUDP("../../media/g0b/testdata/m01-20261212T125517Z-5ade/capture/bridge.pcap")
	if err != nil {
		t.Fatal(err)
	}
	var invite time.Time
	var toRelay netip.AddrPort // where ua-a sends its media
	end := call[len(call)-1].At
	for i, u := range call {
		call[i].At = at(80).Add(u.At.Sub(end)) // to the hangup
		if invite.IsZero() && strings.HasPrefix(string(u.Payload), "INVITE ") {
			invite = call[i].At
		}
		if u.Src == netip.MustParseAddrPort("10.77.0.21:4000") {
			toRelay = u.Dst
		}
	}
	const (
		caller, callee  = "10.77.0.21:4000", "10.77.0.22:4000"
		toCaller, relay = "10.77.0.11:30012", "10.77.0.11:30010"
		cLog, dLog      = "other-1/calls/call/ua-c/out/rtp-out.tsv", "other-1/calls/call/ua-d/out/rtp-out.tsv"
		cExit, dExit    = "other-1/calls/call/ua-c/out/exit-status", "other-1/calls/call/ua-d/out/exit-status"
		marks           = "kill\t1020.0\nkilled\t1020.1\nhangup\t1080.0\n"
		outside, noMark = "1 from outside the call", "other-N: no mark of the end of other-1"
		relayB          = "10.77.0.12:30010"
	)
	// sent is the log of a UA at from that sent packet 5 with payload s.
	sent := func(from, to, s string) string {
		return fmt.Sprintf("%s\t%s\t%s\t7\t5\t800\t0\tfalse\t%x\n", at(8).Format(time.RFC3339Nano), from, to, sha256.Sum256([]byte(s)))
	}
	media := func(from, to, payload string) capture.UDP {
		return capture.UDP{At: at(8.1), Src: netip.MustParseAddrPort(from), Dst: netip.MustParseAddrPort(to),
			Payload: append([]byte{0x80, 0, 0, 5, 0, 0, 3, 32, 0, 0, 0, 7}, payload...)}
	}
	good := media(relay, callee, "caller")
	// other is good with another byte i.
	other := func(i int) capture.UDP {
		u := good
		u.Payload = slices.Clone(u.Payload)
		u.Payload[i]++
		return u
	}
	late := func(at time.Time) capture.UDP {
		u := good
		u.At = at
		return u
	}
	file := func(name, s string) func(*testing.T, string) {
		return func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, name), s) }
	}
	remove := func(name string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	gone := remove("other-1")
	type row struct {
		name       string
		edit       func(t *testing.T, dir string)
		seen       []capture.UDP
		fail, void string // a reason of each, "" for none
	}
	rows := []row{
		{name: "both directions", seen: []capture.UDP{good, media(toCaller, caller, "callee")}},
		{name: "both directions, of a call that failed", edit: file(dExit, "1\n"), seen: []capture.UDP{good, media(toCaller, caller, "callee")}},
		{name: "through relay-b, whose media came too late", edit: file(dLog, sent(callee, relayB, "callee")), seen: []capture.UDP{media(relayB, callee, "caller")}},
		{name: "after the run's end", seen: []capture.UDP{good, late(at(9.1))}, fail: outside},
		{name: "another payload type", seen: []capture.UDP{other(1)}, fail: outside},
		{name: "another sequence number", seen: []capture.UDP{good, other(3)}, fail: outside},
		{name: "another timestamp", seen: []capture.UDP{other(7)}, fail: outside},
		{name: "another SSRC", seen: []capture.UDP{other(11)}, fail: outside},
		{name: "another payload", seen: []capture.UDP{other(12)}, fail: outside},
		{name: "not RTP", seen: []capture.UDP{{At: at(8.1), Src: good.Src, Dst: good.Dst, Payload: []byte("x")}}, fail: outside},
		{name: "to the other UA", seen: []capture.UDP{media(relay, caller, "caller")}, fail: outside},
		{name: "from another port of relay-a", seen: []capture.UDP{media("10.77.0.11:30014", callee, "caller")}, fail: outside},
		{name: "straight from the other UA", edit: file(dLog, sent(callee, caller, "callee")),
			seen: []capture.UDP{media(caller, callee, "caller")}, fail: "1 direct between the UAs"},
	}
	for _, r := range []row{
		{name: "a cut log", edit: file(cLog, strings.TrimSuffix(sent(caller, toCaller, "caller"), "\n")), void: "rtp-out.tsv line 1 is cut short"},
		{name: "an empty log of ua-c", edit: file(cLog, ""), void: cLog + " is empty"},
		{name: "an empty log of ua-d", edit: file(dLog, ""), void: dLog + " is empty"},
		{name: "a log of ua-c that lacks a line", edit: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, cLog), sent(caller, toCaller, "another"))
			writeFile(t, filepath.Join(dir, cExit), "3\n")
		}, void: `ua-c/out: exit-status "3\n"`},
		{name: "a log of ua-d that lacks a line", edit: file(dExit, "3\n"), void: `ua-d/out: exit-status "3\n"`},
		{name: "no exit status of ua-c", edit: remove(cExit), void: cExit + ": no such file"},
		{name: "an empty exit status of ua-d", edit: file(dExit, ""), void: `ua-d/out: exit-status ""`},
		{name: "no directory of the run", edit: gone, void: dLog + ": no such file"},
		{name: "no mark of the run's end", edit: file("marks.tsv", marks), void: noMark},
		{name: "a later run alone", edit: func(t *testing.T, dir string) {
			gone(t, dir)
			writeFile(t, filepath.Join(dir, "marks.tsv"), "other-2\t1009.5\n"+marks)
		}, void: noMark},
	} {
		r.seen = []capture.UDP{good}
		rows = append(rows, r)
		for _, stray := range []struct {
			name, fail string
			u          capture.UDP
		}{
			{"a stray at the INVITE", outside, late(invite)},
			{"a stray in the call", outside, late(at(70))},
			{"one straight from the other UA", "1 direct between the UAs", media(caller, callee, "caller")},
			{"one from no media port", outside, media("10.77.0.11:40000", callee, "caller")},
			{"one to the call's relay", outside, media(relay, toRelay.String(), "caller")},
		} {
			rows = append(rows, row{r.name + ", and " + stray.name, r.edit, []capture.UDP{good, stray.u}, stray.fail, r.void})
		}
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeF01Lab(t, dir)
			writeFile(t, filepath.Join(dir, "marks.tsv"), "other-1\t1009.0\n"+marks)
			writeFile(t, filepath.Join(dir, cLog), sent(caller, toCaller, "caller"))
			writeFile(t, filepath.Join(dir, dLog), sent(callee, relay, "callee"))
			writeFile(t, filepath.Join(dir, cExit), "0\n")
			writeFile(t, filepath.Join(dir, dExit), "0\n")
			if tc.edit != nil {
				tc.edit(t, dir)
			}
			r := sip.Run{Topology: topology.G0b(), A: sip.UA{Name: "ua-a"}, B: sip.UA{Name: "ua-b"}, Bridge: slices.Concat(call, tc.seen)}
			o := readF01Lab(dir).otherCall(r)
			got := strings.Join(reasons(o), "\n")
			if (o.Result == "fail") != (tc.fail != "") || !strings.Contains(got, tc.fail) || !strings.Contains(got, tc.void) || tc.void == "" && strings.Contains(got, "other-N") {
				t.Errorf("otherCall() = %s %s, want the failure %q and the void %q", o.Result, got, tc.fail, tc.void)
			}
		})
	}
}

// f01-record has in its reasons what F01 asks for, also when it is void.
func TestF01LabRecord(t *testing.T) {
	record := func(t *testing.T, name, s string) g1.Observation {
		t.Helper()
		dir := t.TempDir()
		udps := writeF01Lab(t, dir)
		pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
		if name != "" {
			writeFile(t, filepath.Join(dir, name), s)
		}
		return readF01Lab(dir).record(dir)
	}
	const pre = "derivation/f01-record: "
	want := []string{
		pre + `held/calls/held-1: the last media came to ua-a -0.1 s after the kill and to ua-b -0.1 s after the kill; its BYE, sent 60.0 s after the kill, ended with "SIP/2.0 200 OK"; its dialog was last listed 59.0 s after the kill`,
		pre + `held/calls/held-2: the last media came to ua-a -0.1 s after the kill and to ua-b -0.1 s after the kill; its BYE, sent 60.0 s after the kill, ended with "SIP/2.0 200 OK"; its dialog was last listed 60.0 s after the kill`,
		pre + `"SIP/2.0 200 OK without a second of media both ways": new-1`,
		pre + `"SIP/2.0 503 Media Relay Timeout": new-0`,
		pre + `new-2, placed 2.5 s after the kill, was the first of 4 new calls that passed, through set 0 (relay-2); both UAs heard each other 3.0 s after the kill`,
		pre + `relay-a's block b1, whose RelayEpoch ended with "UnplannedEnd", Quarantined 0.9 s after the kill`,
		pre + `voip-controller took set 1 off the candidates 3.0 s after the kill`,
	}
	if o := record(t, "", ""); o.Result != "holds" || !slices.Equal(strings.Split(strings.Join(reasons(o), "\n"), "\n"), want) {
		t.Errorf("record() = %s\n%s\nwant\n%s", o.Result, strings.Join(reasons(o), "\n"), strings.Join(want, "\n"))
	}
	for _, tc := range []struct{ file, s, void, note string }{
		{"dialogs.log", "", "dialogs.log: the samples do not go", "its dialog was last listed never"},
		{"dialogs.log", "at 1019000000000\nend\n", "dialogs.log: the samples do not go", "its dialog was last listed never"},
		{"dialogs.log", "at 1019000000000\nend\nat 1081000000000\n\tcall-id: c1\nend\n", "", "its dialog was still listed in the last sample, 61.0 s after the kill"},
		{"dialogs.log", "at 1021000000000\nend\nat 1081000000000\nend\n", "dialogs.log: the samples do not go", ""},
		{f01Held[1] + "/ua-b/out/rtp-in.tsv", "", "held-2: no packet at ua-b", "to ua-a -0.1 s after the kill and to ua-b at a time not known; its BYE"},
		{"relayepochs.json", "", "relayepochs.json: ", "relay-a's block b1"},
		{"node-worker-a.log", "", "node-worker-a.log: the record has no events", "relay-a's block b1"},
		{"other/calls/new-2/ua-d/out/rtp-in.tsv", "x\n", "new-2: ", "new-3, placed"},
		{"other/calls/new-0/ua-c/out/steps.jsonl", "", "new-0: its steps cannot be read", "new-2, placed"},
		{"other.json", `{"call": []}`, "no call was placed after the kill", "relay-a's block b1"},
		{"setauthorities-watch.json", "", "the watch never saw relay-a's set as a candidate", "relay-a's block b1"},
	} {
		o := record(t, tc.file, tc.s)
		got := strings.Join(reasons(o), "\n")
		if (o.Result == "void") != (tc.void != "") || !strings.Contains(got, tc.void) || !strings.Contains(got, tc.note) {
			t.Errorf("record() with %s %q = %s %s, want void for %q and the note %q", tc.file, tc.s, o.Result, got, tc.void, tc.note)
		}
	}

	// Only watches that ran throughout show that the set stayed.
	dir := t.TempDir()
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), writeF01Lab(t, dir))
	sets := filepath.Join(dir, "setauthorities-watch.json")
	b, err := os.ReadFile(sets)
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(b), "\n")
	writeFile(t, sets, first+"\n")
	if o := readF01Lab(dir).record(dir); o.Result != "holds" || !strings.Contains(strings.Join(reasons(o), "\n"), "relay-a's set stayed a candidate") {
		t.Errorf("record() with a set that stayed = %+v", o)
	}
	if err := os.Remove(filepath.Join(dir, "watch-whole")); err != nil {
		t.Fatal(err)
	}
	if o := readF01Lab(dir).record(dir); o.Result != "void" || !strings.Contains(strings.Join(reasons(o), "\n"), "a watch ended early") {
		t.Errorf("record() with a set that stayed, and a watch that ended = %+v", o)
	}
}

func reasons(o g1.Observation) (s []string) {
	for _, r := range o.Reasons {
		s = append(s, string(r))
	}
	return s
}

// labKinds lists each observation's kind and result.
func labKinds(obs []g1.Observation) string {
	var s []string
	for _, o := range obs {
		s = append(s, o.Kind+" "+string(o.Result))
	}
	return strings.Join(s, ", ")
}
