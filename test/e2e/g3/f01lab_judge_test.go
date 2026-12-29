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
	"encoding/json"
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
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
		"blockquarantines.json": `{"items": [{"spec": {"block": "b1", "reason": "UnplannedEnd"}}]}`,
		"pods-watch.json":       pod(relayA("p1", corev1.PodFailed, &corev1.ContainerStateTerminated{ExitCode: 1, Message: "rtpengine exited: signal: killed"})),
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
	const good = "f01-precondition holds, f01-kill holds, f01-one-rtpengine holds, f01-media-stopped holds, f01-other-call void, f01-relay-end holds, f01-block-end holds"
	with := func(kind, result string) string {
		i := strings.Index(good, kind)
		_, rest, _ := strings.Cut(good[i+len(kind)+1:], ",")
		if rest != "" {
			rest = "," + rest
		}
		return good[:i] + kind + " " + result + rest
	}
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
		{name: "labcap failed", edit: file("labcap.exit", "1\n"), want: with("f01-media-stopped", "void")},
		{name: "relay-a goes on, and packets dropped", edit: file("capture/bridge.json", `{"Stop": {"Signaled": true, "DropsKnown": true, "KernelDrops": 3}}`), more: []capture.UDP{late},
			want: with("f01-media-stopped", "fail")},
		{name: "relay-a goes on with no RTPengine killed", edit: file("kill.json", `{"alive": false, "at": 1020050000000}`), more: []capture.UDP{late},
			want: strings.Replace(with("f01-media-stopped", "fail"), "f01-precondition holds", "f01-precondition void", 1)},
		{name: "media only from the kill on", edit: file("marks.tsv", "kill\t1010.0\nkilled\t1010.1\nhangup\t1080.0\n"),
			want: strings.Replace(with("f01-media-stopped", "fail"), "f01-kill holds", "f01-kill void", 1)},
		{name: "two RTPengines", edit: file("procs-before.txt", "11 6 rtpengine\n12 7 rtpengine\n"), want: with("f01-one-rtpengine", "fail")},
		{name: "no RTPengine listed", edit: file("procs-before.txt", "10 5 voip-relay\n"), want: with("f01-one-rtpengine", "void")},
		{name: "a call without media", edit: file(f01Held[1]+"/ua-b/out/rtp-in.tsv", ""), want: with("f01-kill", "void")},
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
		{name: "no BlockQuarantine", edit: file("blockquarantines.json", `{"items": []}`), want: with("f01-block-end", "fail")},
		{name: "quarantines not read", edit: file("blockquarantines.json", "{"), want: with("f01-block-end", "void")},
		{name: "epochs not read", edit: file("relayepochs.json", ""), want: with("f01-block-end", "void")},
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
