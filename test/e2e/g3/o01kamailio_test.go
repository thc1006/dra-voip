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
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// kamailioPod is an event of Kamailio's Pod uid at second at, on node.
func kamailioPod(at float64, uid, node string) string {
	return fmt.Sprintf(`{"at": %g, "event": {"type": "MODIFIED", "object": {"metadata": {"uid": %q}, "spec": {"nodeName": %q}}}}`+"\n", at, uid, node)
}

// kamailioFiles is a run of the variant kamailio: the cordon at second 1002
// and the drain at 1004 of a call until 1007.98, the uncordon at 1030, and a
// call through relay-1b at 1035.
func kamailioFiles() map[string]string {
	files := map[string]string{
		"marks.tsv":             "cordon\t1002.5\ndrain\t1004.5\nuncordon\t1030.5\n",
		"commands.jsonl":        stepLines("kamailio", -1),
		"kamailio-before.json":  `{"kind": "List", "items": [{"metadata": {"uid": "k1"}, "spec": {"nodeName": "worker-a"}}]}`,
		"pods-watch.jsonl":      kamailioPod(1020, "k1", "worker-a") + kamailioPod(1021, "k2", "") + kamailioPod(1031, "k2", "worker-a"),
		"pods-whole":            "",
		"blockquarantines.json": `{"kind": "List", "items": []}`,
		"claim-1b.json":         `{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}`,
		"claim-2b.json":         `{"metadata": {"uid": "u2"}}`,
		"record-after.json": `{"spec": {"blocks": [{"name": "b0", "advertisedIP": "10.77.0.11", "mediaFirst": 20256, "mediaLast": 20511},
  {"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 20512, "mediaLast": 20767}]}}`,
		"controlterms.json": `{"kind": "List", "items": [{"metadata": {"name": "kamailio-0"}, "status": {"admission": "Open", "fenceAck": {"incarnation": "i2"}}}]}`,
		"relayepochs.json": `{"kind": "List", "items": [
  {"spec": {"node": "worker-a", "claimUID": "u1"}, "status": {"kamailio": {"registered": true, "token": "i2"}}},
  {"spec": {"node": "worker-b", "claimUID": "u2"}, "status": {"kamailio": {"registered": true, "token": "i2"}}}]}`,
	}
	for name, s := range b02Run() {
		if strings.HasPrefix(name, "call/") {
			files[name] = s
		}
	}
	files["call-after/ua-c/out/steps.jsonl"] = inviteAt(34.5)
	for _, way := range [][2]string{{"ua-c", "ua-d"}, {"ua-d", "ua-c"}} {
		files["call-after/"+way[0]+"/out/rtp-out.tsv"] = packets(at(35), 100, "10.77.0.11:20512", way[0][3:])
		files["call-after/"+way[1]+"/out/rtp-in.tsv"] = packets(at(35), 100, "10.77.0.20:4000", way[0][3:])
		files["call-after/"+way[0]+"/out/exit-status"] = "0\n"
	}
	return files
}

// inviteAt is the steps.jsonl of a UA that placed its call at second s.
func inviteAt(s float64) string {
	return fmt.Sprintf(`{"id": "call", "action": "invite", "start": %q}`+"\n", at(s).Format(time.RFC3339Nano))
}

// A violation fails its observation with the rest of the evidence whole, and
// also with another file cut. Without its file an observation is void.
func TestO01Kamailio(t *testing.T) {
	const cut = `{"items": [`
	type results = map[string]runjson.JudgmentResult
	good := kamailioFiles()
	edit := func(name, from, to string) string {
		if !strings.Contains(good[name], from) {
			t.Fatalf("%s has no %q", name, from)
		}
		return strings.Replace(good[name], from, to, 1)
	}
	gap := strings.Join(strings.SplitAfter(good["call/ua-b/out/rtp-in.tsv"], "\n")[:250], "")
	elsewhere := packets(at(35), 100, "10.77.0.12:20600", "c")
	otherNode := edit("relayepochs.json", "worker-b", "worker-a")
	otherToken := edit("relayepochs.json", "i2", "i1")
	quarantine := `{"kind": "List", "items": [{"spec": {"node": "worker-b", "block": "b9"}}]}`
	early := kamailioPod(1021, "k2", "") + kamailioPod(1025, "k2", "worker-a")
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  results
	}{
		{"whole", nil, nil},
		{"no commands", map[string]string{"commands.jsonl": "-"}, results{"o01-guide": "void"}},
		{"no marks", map[string]string{"marks.tsv": "-"}, results{"o01-precondition": "void", "o01-call-kept": "void", "o01-waited": "void", "o01-call-after": "void"}},
		{"the drain after the call", map[string]string{"marks.tsv": "cordon\t1002.5\ndrain\t1009.5\nuncordon\t1030.5\n"}, results{"o01-precondition": "void"}},
		{"Kamailio on cp", map[string]string{"kamailio-before.json": edit("kamailio-before.json", "worker-a", "cp")}, results{"o01-precondition": "void"}},
		{"two Kamailio Pods", map[string]string{"kamailio-before.json": edit("kamailio-before.json", `"items": [`, `"items": [{"spec": {"nodeName": "worker-a"}}, `)},
			results{"o01-precondition": "void", "o01-waited": "void"}},
		{"Kamailio's Pod not kept", map[string]string{"kamailio-before.json": "-"}, results{"o01-precondition": "void", "o01-waited": "void"}},
		{"Kamailio's Pod cut", map[string]string{"kamailio-before.json": cut}, results{"o01-precondition": "void", "o01-waited": "void"}},
		{"a gap in the call", map[string]string{"call/ua-b/out/rtp-in.tsv": gap}, results{"o01-call-kept": "fail"}},
		{"a gap in the call, Kamailio's Pod cut", map[string]string{"call/ua-b/out/rtp-in.tsv": gap, "kamailio-before.json": cut},
			results{"o01-precondition": "", "o01-setup": "void", "o01-call-kept": "fail", "o01-waited": "void"}},
		{"no end of the call", map[string]string{"call/until": "-"}, results{"o01-precondition": "void", "o01-call-kept": "void"}},
		{"Kamailio's new Pod placed early", map[string]string{"pods-watch.jsonl": early}, results{"o01-waited": "fail"}},
		{"Kamailio's new Pod placed early, the watch cut", map[string]string{"pods-watch.jsonl": early + cut, "pods-whole": "-"}, results{"o01-waited": "fail"}},
		{"only Kamailio's old Pod", map[string]string{"pods-watch.jsonl": kamailioPod(1020, "k1", "worker-a")}, results{"o01-waited": "void"}},
		{"no watch", map[string]string{"pods-watch.jsonl": "-"}, results{"o01-waited": "void"}},
		{"the watch ended early", map[string]string{"pods-whole": "-"}, results{"o01-waited": "void"}},
		{"a quarantine on worker-b", map[string]string{"blockquarantines.json": quarantine}, results{"o01-blocks-kept": "fail"}},
		{"a quarantine on worker-b, the marks cut", map[string]string{"blockquarantines.json": quarantine, "marks.tsv": "cordon\t1002.5\ndr"},
			results{"o01-precondition": "", "o01-setup": "void", "o01-blocks-kept": "fail", "o01-waited": "void", "o01-call-after": "void"}},
		{"the quarantines cut", map[string]string{"blockquarantines.json": cut}, results{"o01-blocks-kept": "void"}},
		{"no media after the restart", map[string]string{"call-after/ua-c/out/rtp-in.tsv": ""}, results{"o01-call-after": "fail"}},
		{"no media after the restart, relay-1b's claim cut", map[string]string{"call-after/ua-c/out/rtp-in.tsv": "", "claim-1b.json": cut},
			results{"o01-call-after": "fail", "o01-relays": "void"}},
		{"the second call not ended, the caller's log cut", map[string]string{"call-after/ua-d/out/exit-status": "1\n", "call-after/ua-c/out/rtp-in.tsv": "1"}, results{"o01-call-after": "fail"}},
		{"the second call through another relay", map[string]string{"call-after/ua-c/out/rtp-out.tsv": elsewhere}, results{"o01-call-after": "fail"}},
		{"the callee of the second call on another relay", map[string]string{"call-after/ua-d/out/rtp-out.tsv": strings.ReplaceAll(good["call-after/ua-d/out/rtp-out.tsv"], "10.77.0.11:20512", "10.77.0.12:20600")},
			results{"o01-call-after": "fail"}},
		{"the second call before the uncordon", map[string]string{"call-after/ua-c/out/steps.jsonl": inviteAt(20)}, results{"o01-call-after": "void"}},
		{"the second call before the uncordon and through another relay", map[string]string{"call-after/ua-c/out/steps.jsonl": inviteAt(20), "call-after/ua-c/out/rtp-out.tsv": elsewhere},
			results{"o01-call-after": "fail"}},
		{"no steps of the second call", map[string]string{"call-after/ua-c/out/steps.jsonl": "-"}, results{"o01-call-after": "void"}},
		{"an empty list of steps of the second call", map[string]string{"call-after/ua-c/out/steps.jsonl": ""}, results{"o01-call-after": "void"}},
		{"the steps of the second call cut", map[string]string{"call-after/ua-c/out/steps.jsonl": inviteAt(34.5) + cut}, results{"o01-call-after": "void"}},
		{"no second call", map[string]string{"call-after/ua-c/out/rtp-in.tsv": "-"}, results{"o01-call-after": "void"}},
		{"no record", map[string]string{"record-after.json": "-"}, results{"o01-call-after": "void"}},
		{"relay-2b on worker-a", map[string]string{"relayepochs.json": otherNode}, results{"o01-relays": "fail"}},
		{"relay-2b on worker-a, the ControlTerm cut", map[string]string{"relayepochs.json": otherNode, "controlterms.json": cut}, results{"o01-relays": "fail"}},
		{"relay-1b registered before the restart", map[string]string{"relayepochs.json": otherToken}, results{"o01-relays": "fail"}},
		{"relay-1b registered before the restart, relay-2b's claim cut", map[string]string{"relayepochs.json": otherToken, "claim-2b.json": cut}, results{"o01-relays": "fail"}},
		{"relay-1b not registered", map[string]string{"relayepochs.json": edit("relayepochs.json", "true", "false")}, results{"o01-relays": "fail"}},
		{"no incarnation", map[string]string{"controlterms.json": edit("controlterms.json", "i2", "")}, results{"o01-relays": "void"}},
		{"Kamailio closed", map[string]string{"controlterms.json": edit("controlterms.json", "Open", "Closed")}, results{"o01-relays": "fail"}},
		{"Kamailio closed, relay-2b's claim cut", map[string]string{"controlterms.json": edit("controlterms.json", "Open", "ClosedUnconfirmed"), "claim-2b.json": cut}, results{"o01-relays": "fail"}},
		{"Kamailio closed, the RelayEpochs cut", map[string]string{"controlterms.json": edit("controlterms.json", "Open", "Closed"), "relayepochs.json": cut}, results{"o01-relays": "fail"}},
		{"Kamailio not read", map[string]string{"controlterms.json": edit("controlterms.json", "Open", "Unknown")}, results{"o01-relays": "void"}},
		{"no admission", map[string]string{"controlterms.json": edit("controlterms.json", "Open", "")}, results{"o01-relays": "void"}},
		{"no RelayEpochs", map[string]string{"relayepochs.json": "-"}, results{"o01-relays": "void"}},
		{"no RelayEpoch of relay-2b", map[string]string{"claim-2b.json": "{}"}, results{"o01-relays": "void"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := results{"o01-precondition": "holds", "o01-guide": "holds", "o01-call-kept": "holds", "o01-waited": "holds",
				"o01-blocks-kept": "holds", "o01-call-after": "holds", "o01-relays": "holds"}
			maps.Copy(want, tt.want)
			maps.DeleteFunc(want, func(_ string, r runjson.JudgmentResult) bool { return r == "" })
			if got := judgeO01(t, "kamailio", kamailioFiles(), tt.files); !maps.Equal(got, want) {
				t.Errorf("O01() = %v, want %v", got, want)
			}
		})
	}
}
