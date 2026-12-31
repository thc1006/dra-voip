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
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		"steps.txt": at(10).Format(time.RFC3339Nano) + " row 2\n" + at(14).Format(time.RFC3339Nano) + " row 6\n" +
			at(95).Format(time.RFC3339Nano) + " row 19\n" + at(300).Format(time.RFC3339Nano) + " done\n",
		"endpointownerships.json": `{"items": [{"spec": {"blocks": [{"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 20000, "mediaLast": 20003},
			{"name": "b2", "advertisedIP": "10.77.0.11", "mediaFirst": 20004, "mediaLast": 20007}]}}]}`,
	}
	maps.Copy(all, files)
	for name, content := range all {
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
	}
	udps = slices.Clone(udps)
	slices.SortStableFunc(udps, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
	for _, call := range []string{"a", "b", "c"} {
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "calls", call, "exit"): "0\n"})
		writeCall(t, dir, call, 400)
	}
	return dir
}

// media is the RTP of call from one second to another, a packet a second
// from its block to each UA and one from its caller to the block.
func media(call string, from, to int) []capture.UDP {
	p := map[string][3]string{
		"a": {"10.77.0.11:20000", "10.77.0.21:4000", "10.77.0.22:4000"},
		"b": {"10.77.0.11:20004", "10.77.0.23:4000", "10.77.0.24:4000"},
		"c": {"10.77.0.11:20002", "10.77.0.21:4100", "10.77.0.22:4100"},
	}[call]
	var out []capture.UDP
	for sec := float64(from); sec <= float64(to); sec++ {
		out = append(out, udp(sec, p[0], p[1]), udp(sec+0.1, p[0], p[2]), udp(sec+0.2, p[1], p[0]))
	}
	return out
}

// threeCalls is the calls' media, call a with a hold.
func threeCalls() []capture.UDP {
	return slices.Concat(media("a", 11, 13), media("a", 33, 60), media("b", 20, 200), media("c", 100, 190))
}

func TestCrosstalkMedia(t *testing.T) {
	t.Parallel()
	a, b := slices.Concat(media("a", 11, 13), media("a", 33, 60)), media("b", 20, 200)
	rtcp := udp(110, "10.77.0.11:20005", "10.77.0.23:4001")
	late := map[string]string{filepath.Join("capture", "bridge.json"): tapRecord(at(11), at(400), cleanStop)}
	for _, tc := range []struct {
		name, variant string
		udps          []capture.UDP
		files         map[string]string
		want          string
	}{
		{"three calls", "main", threeCalls(), nil, "holds"},
		{"without call c", "refuse", slices.Concat(a, b), nil, "holds"},
		{"block b1 to call c's port before row 19", "main", append(threeCalls(), udp(94, "10.77.0.11:20000", "10.77.0.21:4100")), nil, "fail block b1 sent media to 10.77.0.21:4100"},
		{"block b1 to call a's port in call c", "main", append(threeCalls(), udp(150, "10.77.0.11:20000", "10.77.0.21:4000")), nil, "holds"},
		{"block b1 to ua-c", "main", append(threeCalls(), udp(30, "10.77.0.11:20000", "10.77.0.23:4000")), nil, "fail block b1 sent media to 10.77.0.23:4000"},
		{"block b2 to call c's port of ua-a", "main", append(threeCalls(), udp(150, "10.77.0.11:20005", "10.77.0.21:4100")), nil, "fail block b2 sent media to 10.77.0.21:4100"},
		{"block b1 to no UA's port", "main", append(threeCalls(), udp(30, "10.77.0.11:20000", "10.77.0.21:4002")), nil, "fail block b1 sent media to 10.77.0.21:4002"},
		{"ua-d to block b1", "main", append(threeCalls(), udp(30, "10.77.0.24:4000", "10.77.0.11:20001")), nil, "fail 10.77.0.24:4000 of call b sent media"},
		{"ua-b's call c to block b2", "main", append(threeCalls(), udp(150, "10.77.0.22:4100", "10.77.0.11:20004")), nil, "fail 10.77.0.22:4100 of call c sent media"},
		{"call b ended 5 s into call c", "main", slices.Concat(a, media("b", 20, 104), media("c", 100, 190)), nil, "holds"},
		{"call b ended 4 s into call c", "main", slices.Concat(a, media("b", 20, 103), media("c", 100, 190)), nil, "void the capture shows RTP of both call b and call c in 4 seconds"},
		{"call b's RTP stopped, not its RTCP", "main", slices.Concat(a, media("b", 20, 103), media("c", 100, 190), []capture.UDP{rtcp}), nil, "void the capture shows RTP of both call b and call c in 4 seconds"},
		{"call b silent but for its ends", "main", slices.Concat(a, media("b", 20, 21), media("b", 199, 200), media("c", 100, 190)), nil,
			"void the capture shows RTP of both call b and call a in 0 seconds"},
		{"call b only in call a's hold", "main", slices.Concat(a, media("b", 20, 30), media("b", 100, 200), media("c", 100, 190)), nil,
			"void the capture shows RTP of both call b and call a in 0 seconds"},
		{"no row 19", "main", threeCalls(), map[string]string{"steps.txt": at(10).Format(time.RFC3339Nano) + " row 2\n" + at(14).Format(time.RFC3339Nano) + " row 6\n"}, "void steps.txt has no row 19"},
		{"a capture from after row 2", "main", threeCalls(), late, "void the bridge capture does not cover"},
		{"a capture that ended before the last step", "main", threeCalls(), map[string]string{filepath.Join("capture", "bridge.json"): tapRecord(at(5), at(299), cleanStop)},
			"void the bridge capture does not cover"},
		{"a crossed packet in that capture", "main", append(threeCalls(), udp(30, "10.77.0.24:4000", "10.77.0.11:20001")), late, "fail 10.77.0.24:4000 of call b"},
		{"kernel drops", "main", threeCalls(), map[string]string{filepath.Join("capture", "bridge.json"): tapRecord(at(5), at(400), `{"KernelDrops": 2, "DropsKnown": true, "Signaled": true}`)},
			"void the bridge capture's tcpdump"},
		{"stopped before relay C, block b1 to ua-c", "main", append(slices.Concat(a, b), udp(30, "10.77.0.11:20000", "10.77.0.23:4000")),
			map[string]string{"claims.json": `{"a": "ua", "b": "ub"}`}, "fail block b1 sent media to 10.77.0.23:4000"},
		{"call c with no claim", "main", threeCalls(), map[string]string{"claims.json": `{"a": "ua", "b": "ub"}`}, "void the calls' media is not judged: the relay of call c has no RelayEpoch"},
		{"no RelayEpoch", "main", threeCalls(), map[string]string{"watch-relayepochs.json": ""}, "void the calls' media is not judged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := crosstalkRun(t, tc.udps, tc.files)
			if o, err := Crosstalk(dir, tc.variant); err != nil || !first(o, "x04-crosstalk", tc.want) {
				t.Errorf("Crosstalk() = %+v, %v; want %q", o, err, tc.want)
			}
		})
	}
	stillFails(t, func() string {
		return crosstalkRun(t, append(threeCalls(), udp(30, "10.77.0.11:20000", "10.77.0.23:4000")), nil)
	}, func(dir string) (g1.Observation, error) { return Crosstalk(dir, "main") }, "capture/bridge.json", "labcap.exit", "steps.txt", "ua/a-caller/recv.wav")
	lackingFiles(t, func() string { return crosstalkRun(t, threeCalls(), nil) }, func(dir string) (g1.Observation, error) { return Crosstalk(dir, "main") },
		"capture/bridge.pcap", "capture/bridge.json", "labcap.exit", "steps.txt", "claims.json", "watch-relayepochs.json", "endpointownerships.json")
}

// lackingFiles wants judge to void what run writes, or to return an
// error, without each of files, with each empty and with each cut short.
func lackingFiles(t *testing.T, run func() string, judge func(dir string) (g1.Observation, error), files ...string) {
	t.Helper()
	for _, f := range files {
		for how, change := range map[string]func(string) error{"without": os.Remove, "with an empty": func(p string) error { return os.Truncate(p, 0) }, "with a cut": cut} {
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

// cut drops the last third of the file at p, and at least 2 bytes.
func cut(p string) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	b = bytes.TrimRight(b[:len(b)-max(len(b)/3, 2)], "\n")
	return os.WriteFile(p, b[:max(len(b)-1, 0)], 0o644) // within a line
}

// stillFails wants judge to fail what run writes with each of files cut
// short, steps.txt in its last line, and to say there what it could not
// judge.
func stillFails(t *testing.T, run func() string, judge func(dir string) (g1.Observation, error), files ...string) {
	t.Helper()
	for _, f := range files {
		dir := run()
		short := cut
		if f == "steps.txt" {
			short = func(p string) error {
				b, err := os.ReadFile(p)
				return errors.Join(err, os.Truncate(p, int64(len(b)-6)))
			}
		}
		if err := short(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
		if o, err := judge(dir); err != nil || o.Result != "fail" || !strings.Contains(fmt.Sprint(o.Reasons), "observation-requirement/") {
			t.Errorf("a run with a violation and a cut %s = %+v, %v; want fail, with a void reason", f, o, err)
		}
	}
}
