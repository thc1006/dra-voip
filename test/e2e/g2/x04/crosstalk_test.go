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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
)

// crosstalkRun writes a run whose bridge capture runs from 5 s to 400 s
// and holds udps, with call a placed at 10 s and the last step at 300 s.
// Block b1 has media ports 20000 to 20003, block b2 20004 to 20007. files
// take the place of the run's. In each call each UA heard its peer.
func crosstalkRun(t *testing.T, udps []capture.UDP, files map[string]string) string {
	t.Helper()
	dir := routeRun(t, nil, nil)
	all := map[string]string{
		filepath.Join("capture", "bridge.json"): tapRecord(at(5), at(400), cleanStop),
		"steps.txt":                             at(10).Format(time.RFC3339Nano) + " row 2\n" + at(300).Format(time.RFC3339Nano) + " done\n",
		"endpointownerships.json": `{"items": [{"spec": {"blocks": [{"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 20000, "mediaLast": 20003},
			{"name": "b2", "advertisedIP": "10.77.0.11", "mediaFirst": 20004, "mediaLast": 20007}]}}]}`,
	}
	maps.Copy(all, files)
	for name, content := range all {
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
	}
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
	for _, call := range []string{"a", "b", "c"} {
		writeCall(t, dir, call, 400)
	}
	return dir
}

// threeCalls is media of call a from 11 s to 60 s, of call b from 20 s to
// 200 s and of call c from 100 s to 190 s, each on its own block.
func threeCalls() []capture.UDP {
	return []capture.UDP{
		udp(11, "10.77.0.11:20000", "10.77.0.21:4000"), udp(12, "10.77.0.21:4000", "10.77.0.11:20000"),
		udp(20, "10.77.0.11:20004", "10.77.0.23:4000"), udp(21, "10.77.0.24:4001", "10.77.0.11:20007"),
		udp(60, "10.77.0.11:20002", "10.77.0.22:4000"),
		udp(100, "10.77.0.11:20000", "10.77.0.21:4100"), udp(101, "10.77.0.22:4100", "10.77.0.11:20002"),
		udp(190, "10.77.0.11:20003", "10.77.0.22:4101"), udp(200, "10.77.0.11:20006", "10.77.0.24:4000"),
	}
}

func TestCrosstalkMedia(t *testing.T) {
	late := map[string]string{filepath.Join("capture", "bridge.json"): tapRecord(at(11), at(400), cleanStop)}
	for _, tc := range []struct {
		name, variant string
		udps          []capture.UDP
		files         map[string]string
		want          string
	}{
		{"three calls", "main", threeCalls(), nil, "holds"},
		{"without call c", "refuse", threeCalls()[:5], nil, "void the capture does not show call b's media beside call a's"},
		{"call b goes on, without call c", "refuse", append(threeCalls()[:5], udp(61, "10.77.0.11:20004", "10.77.0.23:4000")), nil, "holds"},
		{"block b1 to ua-c", "main", append(threeCalls(), udp(30, "10.77.0.11:20000", "10.77.0.23:4000")), nil, "fail block b1 sent media to 10.77.0.23:4000"},
		{"block b2 to call c's port of ua-a", "main", append(threeCalls(), udp(150, "10.77.0.11:20005", "10.77.0.21:4100")), nil, "fail block b2 sent media to 10.77.0.21:4100"},
		{"block b1 to no UA's port", "main", append(threeCalls(), udp(30, "10.77.0.11:20000", "10.77.0.21:4002")), nil, "fail block b1 sent media to 10.77.0.21:4002"},
		{"ua-d to block b1", "main", append(threeCalls(), udp(30, "10.77.0.24:4000", "10.77.0.11:20001")), nil, "fail 10.77.0.24:4000 of call b sent media"},
		{"ua-b's call c to block b2", "main", append(threeCalls(), udp(150, "10.77.0.22:4100", "10.77.0.11:20004")), nil, "fail 10.77.0.22:4100 of call c sent media"},
		{"call b ended 4 s into call c", "main", append(threeCalls()[:8], udp(104, "10.77.0.11:20006", "10.77.0.24:4000")), nil, "void the capture does not show call b's media beside call c's"},
		{"no media of call b", "main", append(threeCalls()[:2], threeCalls()[4:8]...), nil, "void the capture does not show call b's media beside call a's"},
		{"a capture from after row 2", "main", threeCalls(), late, "void the bridge capture does not cover"},
		{"a capture that ended before the last step", "main", threeCalls(), map[string]string{filepath.Join("capture", "bridge.json"): tapRecord(at(5), at(299), cleanStop)},
			"void the bridge capture does not cover"},
		{"a crossed packet in that capture", "main", append(threeCalls(), udp(30, "10.77.0.24:4000", "10.77.0.11:20001")), late, "fail 10.77.0.24:4000 of call b"},
		{"kernel drops", "main", threeCalls(), map[string]string{filepath.Join("capture", "bridge.json"): tapRecord(at(5), at(400), `{"KernelDrops": 2, "DropsKnown": true, "Signaled": true}`)},
			"void the bridge capture's tcpdump"},
		{"no RelayEpoch", "main", threeCalls(), map[string]string{"watch-relayepochs.json": ""}, "void the calls' media is not judged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := crosstalkRun(t, tc.udps, tc.files)
			if o, err := Crosstalk(dir, tc.variant); err != nil || !first(o, "x04-crosstalk", tc.want) {
				t.Errorf("Crosstalk() = %+v, %v; want %q", o, err, tc.want)
			}
		})
	}
	lackingFiles(t, func() string { return crosstalkRun(t, threeCalls(), nil) }, func(dir string) (g1.Observation, error) { return Crosstalk(dir, "main") },
		"capture/bridge.pcap", "capture/bridge.json", "labcap.exit", "steps.txt", "claims.json", "watch-relayepochs.json", "endpointownerships.json")
}

// lackingFiles wants judge to void what run writes, or to return an
// error, without each of files and with each empty.
func lackingFiles(t *testing.T, run func() string, judge func(dir string) (g1.Observation, error), files ...string) {
	t.Helper()
	for _, f := range files {
		for how, change := range map[string]func(string) error{"without": os.Remove, "with an empty": func(p string) error { return os.Truncate(p, 0) }} {
			dir := run()
			if err := change(filepath.Join(dir, f)); err != nil {
				t.Fatal(err)
			}
			if o, err := judge(dir); err == nil && o.Result != "void" {
				t.Errorf("a run %s %s = %+v, want void", how, f, o)
			}
		}
	}
}
