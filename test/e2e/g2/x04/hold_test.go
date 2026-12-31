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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// TestHold has row 7 at 12.5 s, row 8 at 15 s and row 9 at 32 s.
func TestHold(t *testing.T) {
	t.Parallel()
	ng := func(sec float64, call, cmd, gate string) capture.UDP {
		u := ngRequest(call, cmd, gate)
		u.At = at(sec)
		return u
	}
	row := func(sec float64, name string) string { return at(sec).Format(time.RFC3339Nano) + " " + name + "\n" }
	steps := row(10, "row 2") + row(12.5, "row 7") + row(15, "row 8") + row(32, "row 9") + row(40, "row 20") + row(41, "done")
	talk := []capture.UDP{udp(11, "10.77.0.21:4000", "10.77.0.11:20000"), udp(12.9, "10.77.0.11:20002", "10.77.0.22:4000"), udp(33, "10.77.0.11:20000", "10.77.0.21:4000")}
	asked := append(invite(13, 2, "inactive", 4000), talk...)
	offer, answer := ng(13.015, "a", "offer", "a"), ng(13.025, "a", "answer", "a")
	all := append(slices.Clone(asked), offer, answer)
	fromRelay, fromUA := udp(20, "10.77.0.11:20000", "10.77.0.21:4000"), udp(20, "10.77.0.22:4000", "10.77.0.11:20002")
	notNG := udp(13.02, "10.77.0.10:22222", "10.77.0.11:2001")
	refused := slices.Clone(asked)
	for i, u := range refused {
		refused[i].Payload = []byte(strings.Replace(string(u.Payload), "200 OK", "488 Not Acceptable Here", 1))
	}
	with := func(more ...capture.UDP) []capture.UDP { return append(slices.Clone(asked), more...) }
	stopped := row(10, "row 2") + row(12.5, "row 7") + row(15, "row 8") + row(25, "missed row 8")
	run := func(udps []capture.UDP, steps, stop string) string {
		files := map[string]string{"steps.txt": steps, "heartbeat.txt": beats(0, 0),
			filepath.Join("capture", "bridge.json"): tapRecord(at(5), at(400), stop),
			"ua/a-caller/steps.jsonl":               `{"id": "invite", "callID": "call-a"}` + "\n",
			"endpointownerships.json": `{"items": [{"spec": {"blocks": [{"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 20000, "mediaLast": 20003,
				"gateIngress": {"bindIP": "10.77.0.11", "port": 2001}}, {"name": "b2", "advertisedIP": "10.77.0.11", "mediaFirst": 20004, "mediaLast": 20007}]}}]}`}
		if !strings.Contains(steps, "row 20") {
			maps.Copy(files, beforeC)
		}
		return crosstalkRun(t, udps, files)
	}
	drops := strings.Replace(cleanStop, `"KernelDrops": 0`, `"KernelDrops": 2`, 1)
	for _, tc := range []struct {
		name, want  string
		udps        []capture.UDP
		steps, stop string
	}{
		{"held", "holds", all, steps, cleanStop},
		{"no offer", "fail Kamailio sent A's gate no offer of the hold", with(answer), steps, cleanStop},
		{"no answer", "fail Kamailio sent A's gate no answer of the hold", with(offer), steps, cleanStop},
		{"the offer to B's gate", "fail Kamailio sent A's gate no offer", with(ng(13.015, "a", "offer", "b"), answer), steps, cleanStop},
		{"another call's offer", "fail Kamailio sent A's gate no offer", with(ng(13.015, "b", "offer", "a"), answer), steps, cleanStop},
		{"the offer before row 7", "fail Kamailio sent A's gate no offer", with(ng(12, "a", "offer", "a"), answer), steps, cleanStop},
		{"no offer, with drops", "void the bridge capture has no offer of the hold to A's gate, but may lack it", with(answer), steps, drops},
		{"no hold", "void the bridge capture has no SDP of the hold from ua-a", talk, steps, cleanStop},
		{"ua-b refused the hold", "void the bridge capture has no SDP of the hold from ua-b", append(refused, offer), steps, cleanStop},
		{"not an NG request", "void the hold's offer and answer are not judged", with(offer, answer, notNG), steps, cleanStop},
		{"not an NG request, RTP from the relay", "fail during the hold", with(offer, answer, notNG, fromRelay), steps, cleanStop},
		{"RTP from the relay", "fail during the hold A's block sent the UAs 1 RTP packets and got 0", with(offer, answer, fromRelay), steps, cleanStop},
		{"RTP from the relay, with drops", "void during the hold", with(offer, answer, fromRelay), steps, drops},
		{"RTP from ua-b", "void during the hold A's block sent the UAs 0 RTP packets and got 1", with(offer, answer, fromUA), steps, cleanStop},
		{"RTP from ua-b, passed on", "void during the hold A's block sent the UAs 1 RTP packets and got 1", with(offer, answer, fromUA, fromRelay), steps, cleanStop},
		{"RTP of B's block and RTCP", "holds", with(offer, answer, udp(20, "10.77.0.11:20004", "10.77.0.23:4000"), udp(20, "10.77.0.11:20001", "10.77.0.21:4001")), steps, cleanStop},
		{"RTP from the relay, stopped in row 8", "fail during the hold", with(offer, answer, fromRelay), stopped, cleanStop},
		{"stopped in row 8", "void steps.txt has no row 9", all, stopped, cleanStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if o, err := Hold(run(tc.udps, tc.steps, tc.stop), "main"); err != nil || !first(o, "x04-a-hold", tc.want) {
				t.Errorf("Hold() = %+v, %v; want %q", o, err, tc.want)
			}
		})
	}
	judge := func(dir string) (g1.Observation, error) { return Hold(dir, "main") }
	noID := run(with(offer, answer, fromRelay), steps, cleanStop)
	if err := os.Remove(filepath.Join(noID, "ua", "a-caller", "steps.jsonl")); err != nil {
		t.Fatal(err)
	}
	if o, err := judge(noID); err != nil || !first(o, "x04-a-hold", "fail during the hold") {
		t.Errorf("Hold() of RTP from the relay without the Call-ID = %+v, %v; want fail", o, err)
	}
	lackingFiles(t, func() string { return run(all, steps, cleanStop) }, judge, "capture/bridge.pcap", "capture/bridge.json", "labcap.exit",
		"steps.txt", "ua/a-caller/steps.jsonl", "claims.json", "watch-relayepochs.json", "endpointownerships.json")
}
