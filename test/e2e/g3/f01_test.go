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
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// at is second s of F01's test run.
func at(s float64) time.Time {
	return time.Unix(1000, 0).Add(time.Duration(s * float64(time.Second))).UTC()
}

// fromRelay is a datagram that relay-1 sent to ua at second s.
func fromRelay(ua string, s float64) capture.UDP {
	src, dst := "10.0.0.9:20000", "10.0.0.2:4000"
	if ua == "ua-b" {
		src, dst = "10.0.0.9:20002", "10.0.0.3:4000"
	}
	return capture.UDP{At: at(s), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst)}
}

// loss is the direction from one UA to another, lost of its 100 packets lost.
func loss(from, to string, lost int) runjson.Direction {
	return runjson.Direction{From: runjson.Name(from), To: runjson.Name(to), Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Lost: lost, Denominator: 100}}}
}

var errUnread = errors.New("event line 3: unexpected end of JSON input")

// killed is an F01 run in which relay-a's RTPengine was killed at 20 s
// of two calls from 10 s to 40 s, and relay-a's media stopped then.
func killed() Killed {
	return Killed{
		Calls: runjson.Run{
			UAs: []runjson.UA{{Name: "ua-a", Argv: []string{"--ip-addr=10.0.0.2"}}, {Name: "ua-b", Argv: []string{"--ip-addr=10.0.0.3"}}},
			Resolved: runjson.Resolved{RelayPorts: []runjson.RelayPort{
				{Relay: "relay-1", UA: "ua-a", Component: "rtp", Port: 20000}, {Relay: "relay-1", UA: "ua-b", Component: "rtp", Port: 20002},
				{Relay: "relay-2", UA: "ua-c", Component: "rtp", Port: 20000}}},
			NGRequests: []runjson.NGRequest{
				{At: at(10), Relay: "relay-1", Command: "answer"}, {At: at(10), Relay: "relay-2", Command: "answer"},
				{At: at(40), Relay: "relay-1", Command: "delete"}, {At: at(40), Relay: "relay-2", Command: "delete"}},
			Directions:    []runjson.Direction{loss("ua-a", "ua-b", 1000), loss("ua-b", "ua-a", 1000), loss("ua-c", "ua-d", 0), loss("ua-d", "ua-c", 0)},
			Smoke:         []runjson.SmokeCheck{{Name: "capture drops", OK: true}, {Name: "rtp relay-1 to ua-b", OK: false}, {Name: "ua-c's call rtp relay-2 to ua-d", OK: true}},
			CaptureHealth: []runjson.CaptureHealth{{Capture: "bridge", Ready: runjson.Ready{OK: true}, Stop: runjson.StopHealth{OK: true}, Drops: runjson.Drops{OK: true}}},
		},
		UDPs:       []capture.UDP{fromRelay("ua-a", 11), fromRelay("ua-b", 11), fromRelay("ua-a", 20.1), fromRelay("ua-b", 20.2)},
		Marks:      map[string]time.Time{"kill": at(20), "killed": at(20.1)},
		RTPengines: 1,
		Record:     []events.Event{{Kind: "block-state", Realtime: at(5).UnixNano(), Data: []byte(`{"block":"b2","from":"","to":"Starting"}`)}},
		BlockA:     "b1",
		BlockB:     "b2",
	}
}

func TestF01Calls(t *testing.T) {
	tests := []struct {
		name   string
		judge  func(Killed) g1.Observation
		change func(*Killed)
		want   runjson.JudgmentResult
	}{
		{name: "setup", judge: F01Precondition, change: func(*Killed) {}, want: "holds"},
		{name: "no marks", judge: F01Precondition, change: func(k *Killed) { k.Marks = nil }, want: "void"},
		{name: "two RTPengines", judge: F01Precondition, change: func(k *Killed) { k.RTPengines = 2 }, want: "void"},
		{name: "relay-2 answered after the kill", judge: F01Precondition, change: func(k *Killed) { k.Calls.NGRequests[1].At = at(21) }, want: "void"},
		{name: "a delete before the kill ended", judge: F01Precondition, change: func(k *Killed) { k.Calls.NGRequests[3].At = at(20.05) }, want: "void"},
		{name: "no media to ua-b before the kill", judge: F01Precondition, change: func(k *Killed) { k.UDPs = k.UDPs[2:] }, want: "void"},
		{name: "capture dropped packets", judge: F01Precondition, change: func(k *Killed) { k.Calls.Smoke[0].OK = false }, want: "void"},
		{name: "no smoke check", judge: F01Precondition, change: func(k *Killed) { k.Calls.Smoke = nil }, want: "void"},
		{name: "a check not judged", judge: F01Precondition, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c tone", Error: "not judged"})
		}, want: "void"},
		{name: "media stopped", judge: MediaStopped, change: func(*Killed) {}, want: "holds"},
		{name: "media went on", judge: MediaStopped, change: func(k *Killed) { k.UDPs = append(k.UDPs, fromRelay("ua-b", 20.7)) }, want: "fail"},
		{name: "other call", judge: OtherCall, change: func(*Killed) {}, want: "holds"},
		{name: "other call lost a packet", judge: OtherCall, change: func(k *Killed) { k.Calls.Directions[3].Loss.EndToEnd.Lost = 1 }, want: "fail"},
		{name: "other call lost a packet, bridge capture not ready", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Directions[3].Loss.EndToEnd.Lost, k.Calls.CaptureHealth[0].Ready.OK = 1, false
		}, want: "void"},
		{name: "other call lost a packet, bridge capture not stopped well", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Directions[3].Loss.EndToEnd.Lost, k.Calls.CaptureHealth[0].Stop.OK = 1, false
		}, want: "void"},
		{name: "other call lost a packet, bridge capture with drops", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Directions[3].Loss.EndToEnd.Lost, k.Calls.CaptureHealth[0].Drops.OK = 1, false
		}, want: "void"},
		{name: "other call lost a packet, no bridge capture", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Directions[3].Loss.EndToEnd.Lost, k.Calls.CaptureHealth = 1, nil
		}, want: "void"},
		{name: "other call lost nothing, bridge capture with drops", judge: OtherCall, change: func(k *Killed) {
			k.Calls.CaptureHealth[0].Drops.OK = false
		}, want: "void"},
		{name: "relay-b's block moved, bridge capture with drops", judge: OtherCall, change: func(k *Killed) {
			k.Record = append(k.Record, state("b2", 21, "Starting", "Cleaning"))
			k.Calls.CaptureHealth[0].Drops.OK = false
		}, want: "fail"},
		{name: "ua-c's check failed, bridge capture with drops", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c tone", OK: false})
			k.Calls.CaptureHealth[0].Drops.OK = false
		}, want: "fail"},
		{name: "other call's check failed", judge: OtherCall, change: func(k *Killed) { k.Calls.Smoke[2].OK = false }, want: "fail"},
		{name: "ua-c's check failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c tone", OK: false})
		}, want: "fail"},
		{name: "ua-d's check failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-d crosstalk", OK: false})
		}, want: "fail"},
		{name: "ua-c's call in Kamailio's log", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c's call kamailio log", OK: false})
		}, want: "fail"},
		{name: "relay-b's block moved", judge: OtherCall, change: func(k *Killed) {
			k.Record = append(k.Record, events.Event{Kind: "block-state", Realtime: at(21).UnixNano(), Data: []byte(`{"block":"b2","from":"Starting","to":"Cleaning"}`)})
		}, want: "fail"},
		{name: "node log not read whole", judge: OtherCall, change: func(k *Killed) { k.Unread = errUnread }, want: "void"},
		{name: "relay-b's block moved, node log not read whole", judge: OtherCall, change: func(k *Killed) {
			k.Record, k.Unread = append(k.Record, state("b2", 21, "Starting", "Cleaning")), errUnread
		}, want: "fail"},
		{name: "ua-c's call's Kamailio log not read", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c's call kamailio log", Error: "open out/logs/dravoip-g0a-kamailio.log: no such file or directory"})
		}, want: "void"},
		{name: "ua-c's recording failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c recording", OK: false})
		}, want: "void"},
		{name: "ua-c's check not judged", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c tone", Error: "not judged"})
		}, want: "holds"},
		{name: "other call not estimated", judge: OtherCall, change: func(k *Killed) { k.Calls.Directions[2].Loss.EndToEnd.Denominator = 0 }, want: "void"},
		{name: "other call missing", judge: OtherCall, change: func(k *Killed) { k.Calls.Directions = k.Calls.Directions[:2] }, want: "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := killed()
			tt.change(&k)
			if got := tt.judge(k); got.Result != tt.want {
				t.Errorf("%s = %s %q, want %s", got.Kind, got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// state is the event line of block b going from one state to another at
// second s of F01's test run.
func state(b string, s float64, from, to string) events.Event {
	d, _ := json.Marshal(map[string]string{"block": b, "from": from, "to": to})
	return events.Event{Kind: "block-state", Realtime: at(s).UnixNano(), Data: d}
}

// relayA is relay-a's Pod of uid in phase, with its relay container
// ended as term says, if not nil.
func relayA(uid types.UID, phase corev1.PodPhase, term *corev1.ContainerStateTerminated) corev1.Pod {
	p := corev1.Pod{Status: corev1.PodStatus{Phase: phase, ContainerStatuses: []corev1.ContainerStatus{{Name: "relay", State: corev1.ContainerState{Terminated: term}}}}}
	p.Name, p.UID = "relay-a", uid
	return p
}

// ended is relay-a's end in F01's test run, which then had block b1
// Starting from 5 s, Cleaning at 21 s and Cooling at 22 s.
func ended() Killed {
	k := killed()
	k.Pods = []corev1.Pod{relayA("p1", corev1.PodRunning, nil),
		relayA("p1", corev1.PodFailed, &corev1.ContainerStateTerminated{ExitCode: 1, Message: "rtpengine exited: signal: killed"})}
	k.Whole, k.EndReason = true, "RelayEnded"
	k.Record = append(k.Record, state("b1", 5, "", "Starting"), state("b1", 21, "Starting", "Cleaning"), state("b1", 22, "Cleaning", "Cooling"))
	return k
}

func TestF01End(t *testing.T) {
	serving := func(k *Killed) {
		k.Record = []events.Event{state("b1", 5, "Starting", "Serving"), state("b1", 21, "Serving", "Quarantined")}
		k.EndReason = "UnplannedEnd"
		k.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "UnplannedEnd"}}}
	}
	tests := []struct {
		name   string
		judge  func(Killed) g1.Observation
		change func(*Killed)
		want   runjson.JudgmentResult
	}{
		{name: "relay ended", judge: RelayEnd, change: func(*Killed) {}, want: "holds"},
		{name: "watch cut", judge: RelayEnd, change: func(k *Killed) { k.Whole = false }, want: "void"},
		{name: "no relay-a", judge: RelayEnd, change: func(k *Killed) { k.Pods = nil }, want: "void"},
		{name: "still running", judge: RelayEnd, change: func(k *Killed) { k.Pods = k.Pods[:1] }, want: "fail"},
		{name: "container ended, Pod not failed", judge: RelayEnd, change: func(k *Killed) { k.Pods[1].Status.Phase = corev1.PodRunning }, want: "fail"},
		{name: "restarted", judge: RelayEnd, change: func(k *Killed) { k.Pods[1].Status.ContainerStatuses[0].RestartCount = 1 }, want: "fail"},
		{name: "ended for another cause", judge: RelayEnd, change: func(k *Killed) {
			k.Pods[1].Status.ContainerStatuses[0].State.Terminated.Message = "gate: closed"
		}, want: "fail"},
		{name: "created again", judge: RelayEnd, change: func(k *Killed) { k.Pods = append(k.Pods, relayA("p2", corev1.PodPending, nil)) }, want: "fail"},
		{name: "Starting block cleaned", judge: BlockEnd, change: func(*Killed) {}, want: "holds"},
		{name: "Serving block quarantined", judge: BlockEnd, change: serving, want: "holds"},
		{name: "Serving block without its BlockQuarantine", judge: BlockEnd, change: func(k *Killed) { serving(k); k.Quarantines = nil }, want: "fail"},
		{name: "Serving block cleaned", judge: BlockEnd, change: func(k *Killed) {
			serving(k)
			k.Record[1] = state("b1", 21, "Serving", "Cleaning")
		}, want: "fail"},
		{name: "another end reason", judge: BlockEnd, change: func(k *Killed) { k.EndReason = "PlannedEnd" }, want: "fail"},
		{name: "never left Starting", judge: BlockEnd, change: func(k *Killed) { k.Record = k.Record[:2] }, want: "fail"},
		{name: "never left Starting, node log not read whole", judge: BlockEnd, change: func(k *Killed) {
			k.Record, k.EndReason, k.Unread = k.Record[:2], "PlannedEnd", errUnread
		}, want: "void"},
		{name: "a move not read", judge: BlockEnd, change: func(k *Killed) {
			k.Record[2], k.Unread = state("b1", 21, "Quarantined", "Cleaning"), errUnread
		}, want: "void"},
		{name: "Starting block cleaned, the rest not read", judge: BlockEnd, change: func(k *Killed) { k.Unread = errUnread }, want: "holds"},
		{name: "Starting block quarantined, the rest not read", judge: BlockEnd, change: func(k *Killed) {
			k.Record[2], k.Unread = state("b1", 21, "Starting", "Quarantined"), errUnread
		}, want: "fail"},
		{name: "Draining at the kill", judge: BlockEnd, change: func(k *Killed) {
			k.Record = []events.Event{state("b1", 5, "Serving", "Draining"), state("b1", 21, "Draining", "Quarantined")}
		}, want: "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := ended()
			tt.change(&k)
			if got := tt.judge(k); got.Result != tt.want {
				t.Errorf("%s = %s %q, want %s", got.Kind, got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// writePcap writes udps to the Ethernet pcap at file.
func writePcap(t *testing.T, file string, udps []capture.UDP) {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for _, u := range udps {
		frame := gopacket.NewSerializeBuffer()
		err := gopacket.SerializeLayers(frame, gopacket.SerializeOptions{FixLengths: true},
			&layers.Ethernet{SrcMAC: net.HardwareAddr{2, 0, 0, 0, 0, 1}, DstMAC: net.HardwareAddr{2, 0, 0, 0, 0, 2}, EthernetType: layers.EthernetTypeIPv4},
			&layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: u.Src.Addr().AsSlice(), DstIP: u.Dst.Addr().AsSlice()},
			&layers.UDP{SrcPort: layers.UDPPort(u.Src.Port()), DstPort: layers.UDPPort(u.Dst.Port())}, gopacket.Payload("rtp"))
		n := len(frame.Bytes())
		if err == nil {
			err = w.WritePacket(gopacket.CaptureInfo{Timestamp: u.At, Length: n, CaptureLength: n}, frame.Bytes())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeF01 writes the files of the run of f01.sh that ended() describes.
func writeF01(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	k := ended()
	for _, d := range []string{"calls/capture", "summary"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writePcap(t, filepath.Join(dir, "calls/capture/bridge.pcap"), k.UDPs)
	files := map[string]any{
		"calls/run.json": k.Calls,
		"claim-a.json":   map[string]any{"metadata": map[string]string{"uid": "ca"}, "status": map[string]any{"allocation": map[string]any{"devices": map[string]any{"results": []map[string]string{{"device": "b1", "pool": "w"}}}}}},
		"claim-b.json":   map[string]any{"metadata": map[string]string{"uid": "cb"}, "status": map[string]any{"allocation": map[string]any{"devices": map[string]any{"results": []map[string]string{{"device": "b2", "pool": "w"}}}}}},
		"relayepochs-after.json": v1alpha1.RelayEpochList{Items: []v1alpha1.RelayEpoch{
			{Spec: v1alpha1.RelayEpochSpec{ClaimUID: "cb"}}, {Spec: v1alpha1.RelayEpochSpec{ClaimUID: "ca"}, Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{EndReason: "RelayEnded"}}}}},
		"blockquarantines.json": v1alpha1.BlockQuarantineList{},
	}
	for name, v := range files {
		b, err := json.Marshal(v)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), b, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var log, watch bytes.Buffer
	for _, e := range k.Record {
		b, _ := json.Marshal(e)
		log.WriteString(events.Prefix + string(b) + "\n")
	}
	for _, p := range k.Pods {
		b, _ := json.Marshal(map[string]any{"type": "MODIFIED", "object": p})
		watch.Write(append(b, '\n'))
	}
	for name, s := range map[string]string{"marks.tsv": "kill\t1020.0\nkilled\t1020.1\n", "processes-a.txt": "relay 10\nrtpengine 11\n",
		"summary/node-w.log": log.String(), "pods-watch.json": watch.String(), "watch-whole": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestF01(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, dir string)
		want   []runjson.JudgmentResult
	}{
		{name: "relay-a killed", change: func(*testing.T, string) {}, want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds"}},
		{name: "two RTPengines", change: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "processes-a.txt"), []byte("relay 10\nrtpengine 11\nrtpengine 12\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, want: []runjson.JudgmentResult{"void", "holds", "holds", "holds", "holds"}},
		{name: "watch cut", change: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "watch-whole")); err != nil {
				t.Fatal(err)
			}
		}, want: []runjson.JudgmentResult{"holds", "holds", "holds", "void", "holds"}},
		{name: "relay-b's block moved, then a broken event", change: func(t *testing.T, dir string) {
			file := filepath.Join(dir, "summary", "node-w.log")
			log, err := os.ReadFile(file)
			moved, merr := json.Marshal(state("b2", 23, "Starting", "Cleaning"))
			if err == nil && merr == nil {
				err = os.WriteFile(file, slices.Concat(log, []byte(events.Prefix), moved, []byte("\n"+events.Prefix+"{\n")), 0o644)
			}
			if err != nil || merr != nil {
				t.Fatal(err, merr)
			}
		}, want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds", "holds"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeF01(t)
			tt.change(t, dir)
			obs, err := F01(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != len(tt.want) {
				t.Fatalf("F01() gave %d observations, want %d", len(obs), len(tt.want))
			}
			for i, o := range obs {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

func TestF01MissingFile(t *testing.T) {
	for _, f := range []string{"calls/run.json", "calls/capture/bridge.pcap", "marks.tsv", "processes-a.txt", "summary/node-w.log", "pods-watch.json", "relayepochs-after.json"} {
		t.Run(f, func(t *testing.T) {
			dir := writeF01(t)
			if err := os.Remove(filepath.Join(dir, f)); err != nil {
				t.Fatal(err)
			}
			if _, err := F01(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("F01() of a run without %s = %v, want %v", f, err, fs.ErrNotExist)
			}
		})
	}
}
