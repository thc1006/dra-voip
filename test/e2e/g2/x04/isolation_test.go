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
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
)

// t0 is the realtime of boottime 0 in isolationRun's record.
var t0 = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// at is the time sec seconds after boot.
func at(sec float64) time.Time { return t0.Add(time.Duration(sec * float64(time.Second))) }

// event is a worker-a event at sec seconds after boot.
func event(seq uint64, sec float64, kind, data string) events.Event {
	ns := int64(sec * float64(time.Second))
	return events.Event{Seq: seq, Process: "p1", BootID: "b1", Boottime: ns, Realtime: t0.UnixNano() + ns, Kind: kind, Data: []byte(data)}
}

// cleaningAt and windowAt are A's block entering Cleaning, and its quiet
// window, of A's epoch, which starts a second before the event.
func cleaningAt(seq uint64, sec float64) events.Event {
	return event(seq, sec, "block-state", `{"block": "b-1", "from": "Draining", "to": "Cleaning"}`)
}

func windowAt(seq uint64, sec float64, epoch string) events.Event {
	return restartAt(seq, sec, epoch, "first")
}

// moved is e written by process p of boot b.
func moved(e events.Event, p, b string) events.Event {
	e.Process, e.BootID = p, b
	return e
}

// restartAt is a quiet window that restart started.
func restartAt(seq uint64, sec float64, epoch, restart string) events.Event {
	return event(seq, sec, "quiet-window", fmt.Sprintf(`{"block": "b-1", "epoch": %q, "start": %d, "restart": %q}`,
		epoch, int64((sec-1)*float64(time.Second)), restart))
}

// cleanStop is the stop of a capture that lost nothing.
const cleanStop = `{"ExitCode": 0, "KernelDrops": 0, "DropsKnown": true, "Signaled": true}`

// tapRecord is the record of a tap capture from start to end that
// stopped as stop says.
func tapRecord(start, end time.Time, stop string) string {
	return fmt.Sprintf(`{"Start": %q, "End": %q, "Stop": %s}`, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), stop)
}

// isolationRun writes a run with record whose tap capture of worker-a
// holds udps, from boot to 1000 s, and stopped as it should. The driver's
// last step is at 500 s. Block b-1 has media ports 20000 to 20003.
func isolationRun(t *testing.T, record []events.Event, udps []capture.UDP) string {
	t.Helper()
	dir := writeRun(t, record, nil)
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "labcap.exit"): "0\n",
		filepath.Join(dir, "capture", "tap-lm-worker-a.json"): tapRecord(t0, at(1000), cleanStop),
		filepath.Join(dir, "steps.txt"):                       at(500).Format(time.RFC3339Nano) + " row 20\n",
		filepath.Join(dir, "endpointownerships.json"):         `{"items": [{"spec": {"blocks": [{"name": "b-1", "mediaFirst": 20000, "mediaLast": 20003}]}}]}`})
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "tap-lm-worker-a.pcap"), udps)
	return dir
}

func udp(sec float64, src, dst string) capture.UDP {
	return capture.UDP{At: at(sec), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: []byte("rtp")}
}

func TestIsolationPackets(t *testing.T) {
	// A's block enters Cleaning at 100 s and its window starts at 109 s.
	run := []events.Event{cleaningAt(1, 100), windowAt(2, 110, epochA)}
	quiet := []capture.UDP{udp(99.9, "10.77.0.11:20000", "10.77.0.21:4000"), udp(108.9, "10.77.0.22:4001", "10.77.0.11:20003"),
		udp(150, "10.77.0.21:4100", "10.77.0.11:20000"), udp(150, "10.77.0.11:20000", "10.77.0.21:4100"), udp(150, "10.77.0.21:4000", "10.77.0.11:20004"),
		udp(150, "10.77.0.21:4000", "10.77.0.11:19999"), udp(150, "10.77.0.11:20004", "10.77.0.21:4000")}
	for _, tc := range []struct {
		name, variant string
		record        []events.Event
		extra         capture.UDP
		want          string
	}{
		{"quiet", "main", run, quiet[0], "holds"},
		{"from ua-a at the window's start", "main", run, udp(109, "10.77.0.21:4000", "10.77.0.11:20001"), "fail"},
		{"from ua-b's RTCP before the window's event", "main", run, udp(109.5, "10.77.0.22:4001", "10.77.0.11:20003"), "fail"},
		{"to ua-b in Cleaning", "main", run, udp(100, "10.77.0.11:20002", "10.77.0.22:4000"), "fail"},
		{"forged from ua-b", "stale-sender", run, udp(120, "10.77.0.22:4000", "10.77.0.11:20000"), "holds"},
		{"to ua-a after a forge", "stale-sender", run, udp(120, "10.77.0.11:20000", "10.77.0.21:4001"), "fail"},
		{"after the first window", "main", append(run, windowAt(3, 130, epochA)), udp(120, "10.77.0.21:4000", "10.77.0.11:20000"), "fail"},
		{"after the first Cleaning", "main", []events.Event{cleaningAt(1, 100), windowAt(2, 110, epochA), cleaningAt(3, 140)},
			udp(120, "10.77.0.11:20000", "10.77.0.21:4000"), "fail"},
		{"another epoch's window", "main", []events.Event{cleaningAt(1, 100), windowAt(2, 110, "fedcba9876543210fedcba9876543210")}, quiet[0], "void"},
		{"another block's Cleaning", "main", []events.Event{event(1, 50, "block-state", `{"block": "b-2", "to": "Cleaning"}`), cleaningAt(2, 100), windowAt(3, 110, epochA)},
			udp(60, "10.77.0.11:20000", "10.77.0.21:4000"), "holds"},
		{"a window after a lost one", "main", []events.Event{cleaningAt(1, 100), restartAt(3, 130, epochA, "counter")},
			udp(120, "10.77.0.21:4000", "10.77.0.11:20000"), "void"},
		{"from ua-a after a window that follows a lost one", "main", []events.Event{cleaningAt(1, 100), restartAt(3, 130, epochA, "counter")},
			udp(140, "10.77.0.21:4000", "10.77.0.11:20000"), "fail"},
		{"a Cleaning after a lost one", "main", []events.Event{windowAt(2, 110, epochA), cleaningAt(5, 300)},
			udp(200, "10.77.0.11:20000", "10.77.0.21:4000"), "void"},
		{"a Cleaning after a lost event", "main", []events.Event{event(1, 50, "stop", `{}`), cleaningAt(3, 100), windowAt(4, 110, epochA)},
			udp(95, "10.77.0.11:20000", "10.77.0.21:4000"), "void"},
		{"a Cleaning after a process with no stop", "main", []events.Event{event(1, 50, "start", `{}`), moved(cleaningAt(1, 100), "p2", "b1"), moved(windowAt(2, 110, epochA), "p2", "b1")},
			udp(95, "10.77.0.11:20000", "10.77.0.21:4000"), "void"},
		{"a second boot", "main", []events.Event{cleaningAt(1, 100), event(2, 101, "stop", `{}`), moved(windowAt(1, 110, epochA), "p2", "b2")},
			udp(105, "10.77.0.21:4000", "10.77.0.11:20000"), "void"},
		{"a restarted window", "main", []events.Event{cleaningAt(1, 100), restartAt(2, 110, epochA, "counter")},
			udp(105, "10.77.0.21:4000", "10.77.0.11:20000"), "void"},
		{"from ua-a after a restarted window", "main", []events.Event{cleaningAt(1, 100), restartAt(2, 110, epochA, "counter")},
			udp(120, "10.77.0.21:4000", "10.77.0.11:20000"), "fail"},
		{"no Cleaning", "main", []events.Event{windowAt(1, 110, epochA)}, quiet[0], "void"},
		{"no window in stale-sender", "stale-sender", run[:1], quiet[0], "holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolationRun(t, tc.record, append(quiet, tc.extra))
			if o, err := Isolation(dir, tc.variant); err != nil || string(o.Result) != tc.want {
				t.Errorf("Isolation(%s) = %+v, %v; want %s", tc.variant, o, err, tc.want)
			}
		})
	}
}

func TestIsolationCapture(t *testing.T) {
	for _, tc := range []struct{ name, file, content string }{
		{"started in Cleaning", "capture/tap-lm-worker-a.json", tapRecord(at(100.5), at(1000), cleanStop)},
		{"ended before the window", "capture/tap-lm-worker-a.json", tapRecord(t0, at(50), cleanStop)},
		{"ended before the last step", "capture/tap-lm-worker-a.json", tapRecord(t0, at(500), cleanStop)},
		{"no steps.txt", "steps.txt", ""},
		{"kernel drops", "capture/tap-lm-worker-a.json", tapRecord(t0, at(1000), `{"ExitCode": 0, "KernelDrops": 1, "DropsKnown": true, "Signaled": true}`)},
		{"no record", "capture/tap-lm-worker-a.json", ""},
		{"no capture", "capture/tap-lm-worker-a.pcap", ""},
		{"no media ports", "endpointownerships.json", `{"items": [{"spec": {"blocks": [{"name": "b-1"}]}}]}`},
		{"no media range", "endpointownerships.json", `{"items": [{"spec": {"blocks": [{"name": "b-2", "mediaFirst": 20000, "mediaLast": 20003}]}}]}`},
		{"no endpointownerships.json", "endpointownerships.json", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolationRun(t, []events.Event{cleaningAt(1, 100), windowAt(2, 110, epochA)}, nil)
			if tc.content == "" {
				if err := os.Remove(filepath.Join(dir, tc.file)); err != nil {
					t.Fatal(err)
				}
			} else {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, tc.file): tc.content})
			}
			if o, err := Isolation(dir, "main"); err != nil || o.Result != "void" {
				t.Errorf("Isolation() = %+v, %v; want void", o, err)
			}
		})
	}
	// A tap started late still shows what came after its start.
	dir := isolationRun(t, []events.Event{cleaningAt(1, 100), windowAt(2, 110, epochA)}, []capture.UDP{
		udp(120, "10.77.0.21:4000", "10.77.0.11:20000"), udp(120, "10.77.0.11:20000", "10.77.0.21:4000")})
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "capture", "tap-lm-worker-a.json"): tapRecord(at(115), at(1000), cleanStop)})
	if o, err := Isolation(dir, "main"); err != nil || o.Result != "fail" ||
		!strings.Contains(fmt.Sprint(o), "quiet window") || !strings.Contains(fmt.Sprint(o), "Cleaning of A's block") {
		t.Errorf("Isolation() with a late tap and call a's packets = %+v, %v; want fail on both parts", o, err)
	}
	// Without a window or the capture's start, a's last packets are not judged.
	dir = isolationRun(t, []events.Event{cleaningAt(1, 100)}, []capture.UDP{udp(50, "10.77.0.21:4000", "10.77.0.11:20000")})
	if err := os.Remove(filepath.Join(dir, "capture", "tap-lm-worker-a.json")); err != nil {
		t.Fatal(err)
	}
	if o, err := Isolation(dir, "main"); err != nil || o.Result != "void" {
		t.Errorf("Isolation() with no window and no capture record = %+v, %v; want void", o, err)
	}
	dir = isolationRun(t, nil, nil)
	if err := os.WriteFile(filepath.Join(dir, "handover.json"), []byte(`{"block": "b-1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if o, err := Isolation(dir, "main"); err == nil {
		t.Errorf("Isolation() with no epoch of A in handover.json = %+v, nil; want an error", o)
	}
}

// TestJudgeX04UnreadLog has a second log without an event beside one that
// shows a violation.
func TestJudgeX04UnreadLog(t *testing.T) {
	early := event(2, 105, "prepare-result", `{"claim": "c", "cdiID": "x"}`)
	for _, log := range []string{"", events.Prefix + "{\n"} {
		dir := isolationRun(t, []events.Event{cleaningAt(1, 100), early, windowAt(3, 110, epochA)}, []capture.UDP{udp(120, "10.77.0.11:20000", "10.77.0.21:4000")})
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "node-worker-a-node-2.log"): log})
		obs, err := JudgeX04(dir, "main")
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"x04-order", "x04-a-c-isolation"} {
			i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == kind })
			if i < 0 || obs[i].Result != "fail" || !strings.Contains(fmt.Sprint(obs[i].Reasons), "node-worker-a-node-2.log has no event") {
				t.Errorf("%s with a second log %q: %+v; want fail beside the unread log", kind, log, obs)
			}
		}
	}
}
