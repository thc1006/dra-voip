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

package g2

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// sharedRun is a run of M03 that holds: relay-1 and relay-2 on worker-a
// with blocks b1 and b2 on 10.77.0.31, and the sockets each holds idle
// and with its offer open.
func sharedRun() Shared {
	s := Shared{Scans: map[string]Scan{}}
	var idle, offers []string
	for i := range 2 {
		n := i + 1
		r := &s.Relays[i]
		r.Pod = corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("relay-%d", n)}, Spec: corev1.PodSpec{NodeName: "worker-a"},
			Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
		r.Claim = resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("claim-%d", n)},
			Status: resourceapi.ResourceClaimStatus{Allocation: &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
				Results: []resourceapi.DeviceRequestAllocationResult{{Pool: "worker-a", Device: fmt.Sprintf("b%d", n)}}}}}}
		r.Block = v1alpha1.BlockEntry{Name: fmt.Sprintf("b%d", n), MediaFirst: int64(30000 + 8*i), MediaLast: int64(30003 + 8*i),
			GateIngress:  v1alpha1.ListenerSpec{Transport: "UDP", BindIP: "10.77.0.31", Port: int32(25003 + i)},
			RelayBackend: v1alpha1.ListenerSpec{Transport: "TCP", BindIP: "127.0.0.1", Port: int32(26003 + i)}}
		r.LocalIP = "10.77.0.31"
		r.Block.AdvertisedIP = "192.0.2.31"
		r.Argv = []string{"rtpengine", "--config-file=none", "--foreground", "--log-stderr", "--table=-1", "--interface=10.77.0.31!192.0.2.31",
			fmt.Sprintf("--port-min=%d", 30000+8*i), fmt.Sprintf("--port-max=%d", 30003+8*i), fmt.Sprintf("--listen-tcp-ng=127.0.0.1:%d", 26003+i)}
		r.Before = []Process{{PID: 10 * n, Ticks: 7, Comm: "voip-relay"}, {PID: 10*n + 1, Ticks: 8, Comm: "rtpengine"}}
		r.After = append(r.Before, Process{PID: 10*n + 2, Ticks: 9, Comm: "voip-relay"})
		gate := fmt.Sprintf(`udp UNCONN 0 0 10.77.0.31:%d 0.0.0.0:* users:(("voip-relay",pid=%d,fd=7))`, 25003+i, 10*n)
		backend := fmt.Sprintf(`tcp LISTEN 0 5 127.0.0.1:%d 0.0.0.0:* users:(("rtpengine",pid=%d,fd=9))`, 26003+i, 10*n+1)
		media := fmt.Sprintf(`udp UNCONN 0 0 10.77.0.31:%d 0.0.0.0:* users:(("rtpengine",pid=%d,fd=20))`, 30000+8*i, 10*n+1)
		idle = append(idle, gate, backend)
		offers = append(offers, gate, backend, media)
	}
	for name, lines := range map[string][]string{"idle": idle, "offers": offers} {
		k, err := parseSockets(strings.Join(lines, "\n"))
		if err != nil {
			panic(err)
		}
		s.Scans[name] = Scan{Sockets: k}
	}
	return s
}

func TestM03Rows(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*Shared)
		judge func(Shared) g1.Observation
		want  string
	}{
		{"placement holds", func(*Shared) {}, SharedPlacement, "holds"},
		{"another node", func(s *Shared) { s.Relays[1].Pod.Spec.NodeName = "worker-b" }, SharedPlacement, "void"},
		{"no node", func(s *Shared) { s.Relays[0].Pod.Spec.NodeName, s.Relays[1].Pod.Spec.NodeName = "", "" }, SharedPlacement, "void"},
		{"not Ready", func(s *Shared) { s.Relays[0].Pod.Status.Conditions = nil }, SharedPlacement, "void"},
		{"one block", func(s *Shared) { s.Relays[1].Block = s.Relays[0].Block }, SharedOwners, "fail"},
		{"one device", func(s *Shared) { s.Relays[1].Claim.Status.Allocation = s.Relays[0].Claim.Status.Allocation }, SharedOwners, "fail"},
		{"one block name on two nodes", func(s *Shared) {
			s.Relays[1].Block, s.Relays[1].Pod.Spec.NodeName = s.Relays[0].Block, "worker-b"
		}, SharedOwners, "holds"},
		{"owners hold", func(*Shared) {}, SharedOwners, "holds"},
		{"no block and no device of either relay", func(s *Shared) {
			for i := range s.Relays {
				s.Relays[i].Block, s.Relays[i].Claim.Status.Allocation = v1alpha1.BlockEntry{}, nil
			}
		}, SharedOwners, "holds"},
		{"no block", func(s *Shared) { s.Relays[1].Block = v1alpha1.BlockEntry{} }, SharedPlacement, "void"},
		{"no device", func(s *Shared) { s.Relays[0].Claim.Status.Allocation = nil }, SharedPlacement, "void"},
		{"scans hold", func(*Shared) {}, SharedScans, "holds"},
		{"rtpengine restarted", func(s *Shared) { s.Relays[0].After[1].Ticks++ }, SharedScans, "fail"},
		{"no voip-relay", func(s *Shared) { s.Relays[0].After = s.Relays[0].After[1:2] }, SharedScans, "fail"},
		{"an rtpengine of neither relay", func(s *Shared) {
			addSocket(s, "offers", `udp UNCONN 0 0 0.0.0.0:2223 0.0.0.0:* users:(("rtpengine",pid=99,fd=5))`)
		}, SharedScans, "fail"},
		{"an rtpengine of neither relay, a listing cut", func(s *Shared) {
			s.Relays[0].Unlisted, s.Relays[0].Cut = []string{"procs-relay-1-after.txt was cut"}, true
			addSocket(s, "offers", `udp UNCONN 0 0 0.0.0.0:2223 0.0.0.0:* users:(("rtpengine",pid=99,fd=5))`)
		}, SharedScans, "void"},
		{"no voip-relay, an rtpengine without its argv", func(s *Shared) {
			s.Relays[0].After, s.Relays[0].Unlisted = s.Relays[0].After[1:2], []string{"no argv"}
		}, SharedScans, "fail"},
		{"the first listing's rtpengine without its argv", func(s *Shared) {
			s.Relays[0].Before, s.Relays[0].Unlisted = s.Relays[0].Before[:1], []string{"no argv"}
		}, SharedScans, "void"},
		{"no socket of an rtpengine, another without its argv", func(s *Shared) {
			s.Relays[1].Unlisted, s.Scans["idle"].Sockets[1].Holders = []string{"no argv"}, nil
			s.Relays[0].Unlisted = []string{"no argv"}
		}, SharedScans, "fail"},
		{"media above the range, an rtpengine without its argv", func(s *Shared) {
			s.Relays[0].Unlisted, s.Relays[1].Unlisted = []string{"no argv"}, []string{"no argv"}
			s.Scans["offers"].Sockets[5].Local = "10.77.0.31:30012"
		}, SharedScans, "fail"},
		{"no socket of an rtpengine, the second listing cut", func(s *Shared) {
			s.Scans["idle"].Sockets[1].Holders = nil
			for i := range s.Relays {
				s.Relays[i].After, s.Relays[i].Unlisted, s.Relays[i].Cut = nil, []string{"cut"}, true
			}
		}, SharedScans, "fail"},
		{"no socket of an rtpengine, no listing read", func(s *Shared) {
			s.Scans["idle"].Sockets[1].Holders = nil
			for i := range s.Relays {
				s.Relays[i].Before, s.Relays[i].After, s.Relays[i].Unlisted, s.Relays[i].Cut = nil, nil, []string{"cut"}, true
			}
		}, SharedScans, "void"},
		{"ss failed", func(s *Shared) { s.Scans["idle"] = Scan{Sockets: s.Scans["idle"].Sockets, RC: 1} }, SharedScans, "void"},
		{"scan missing", func(s *Shared) { delete(s.Scans, "offers") }, SharedScans, "void"},
		{"relay-2 on another node", func(s *Shared) {
			s.Relays[1].Pod.Spec.NodeName = "worker-b"
			for name, sc := range s.Scans {
				sc.Sockets = slices.DeleteFunc(sc.Sockets, func(k Socket) bool { return s.Relays[1].holds(k, "rtpengine") })
				s.Scans[name] = sc
			}
		}, SharedScans, "void"},
		{"relay-1 without a socket and relay-2 on another node", func(s *Shared) {
			s.Relays[1].Pod.Spec.NodeName, s.Scans["idle"].Sockets[1].Holders = "worker-b", nil
		}, SharedScans, "fail"},
		{"media over tcp", func(s *Shared) { s.Scans["offers"].Sockets[5].Netid = "tcp" }, SharedScans, "fail"},
		{"media above the range", func(s *Shared) { s.Scans["offers"].Sockets[5].Local = "10.77.0.31:30012" }, SharedScans, "fail"},
		{"no pids", func(s *Shared) {
			sc := s.Scans["idle"]
			for i := range sc.Sockets {
				sc.Sockets[i].Holders = nil
			}
		}, SharedScans, "void"},
		{"no holder of a media socket", func(s *Shared) {
			addSocket(s, "offers", "udp UNCONN 0 0 10.77.0.31:30009 0.0.0.0:*")
		}, SharedScans, "void"},
		{"no holder of a socket to a gate", func(s *Shared) {
			addSocket(s, "idle", "udp ESTAB 0 0 10.77.0.31:41000 10.77.0.31:25004")
		}, SharedScans, "void"},
		{"no holder of a backend's listener", func(s *Shared) {
			addSocket(s, "idle", "tcp LISTEN 0 5 127.0.0.1:26004 0.0.0.0:*")
		}, SharedScans, "void"},
		{"no holder of a socket off the ports", func(s *Shared) {
			addSocket(s, "offers", "udp UNCONN 0 0 0.0.0.0:8472 0.0.0.0:*")
		}, SharedScans, "holds"},
		{"a closed connection to a backend", func(s *Shared) {
			addSocket(s, "offers", "tcp TIME-WAIT 0 0 127.0.0.1:41000 127.0.0.1:26004")
		}, SharedScans, "holds"},
		{"no argv", func(s *Shared) { s.Relays[0].Argv = []string{""} }, SharedScans, "void"},
		{"no media socket", func(s *Shared) { s.Relays[1].Block.MediaFirst = 40000 }, SharedScans, "fail"},
		{"no media socket and no offer", func(s *Shared) { s.Relays[1].Block.MediaFirst, s.Relays[1].Unknown = 40000, "not sent" }, SharedScans, "void"},
		{"no socket of an rtpengine", func(s *Shared) { s.Scans["idle"].Sockets[1].Holders = nil }, SharedScans, "fail"},
	} {
		s := sharedRun()
		tc.edit(&s)
		if o := tc.judge(s); string(o.Result) != tc.want {
			t.Errorf("%s: %s is %s, want %s: %v", tc.name, o.Kind, o.Result, tc.want, o.Reasons)
		}
	}
}

// sockets returns the observation of kind that SharedSockets gives s.
func sockets(kind string) func(Shared) g1.Observation {
	return func(s Shared) g1.Observation {
		for _, o := range SharedSockets(s) {
			if o.Kind == kind {
				return o
			}
		}
		return g1.Observation{}
	}
}

// addSocket adds a line of ss to scan name of s.
func addSocket(s *Shared, name, line string) {
	k, err := parseSockets(line)
	if err != nil {
		panic(err)
	}
	sc := s.Scans[name]
	sc.Sockets = append(sc.Sockets, k...)
	s.Scans[name] = sc
}

func TestM03Sockets(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*Shared)
		judge func(Shared) g1.Observation
		want  string
	}{
		{"config holds", func(*Shared) {}, SharedConfig, "holds"},
		{"media ranges overlap", func(s *Shared) { s.Relays[1].Block.MediaFirst, s.Relays[1].Argv[6] = 30002, "--port-min=30002" }, SharedConfig, "fail"},
		{"one gate", func(s *Shared) { s.Relays[1].Block.GateIngress = s.Relays[0].Block.GateIngress }, SharedConfig, "fail"},
		{"one backend", func(s *Shared) {
			s.Relays[1].Block.RelayBackend.Port = 26003
			s.Relays[1].Argv[8] = "--listen-tcp-ng=127.0.0.1:26003"
		}, SharedConfig, "fail"},
		{"no argv", func(s *Shared) { s.Relays[0].Argv = []string{""} }, SharedConfig, "holds"},
		{"one backend port on two nodes", func(s *Shared) {
			s.Relays[1].Pod.Spec.NodeName, s.Relays[1].Block.RelayBackend.Port = "worker-b", 26003
			s.Relays[1].Argv[8] = "--listen-tcp-ng=127.0.0.1:26003"
		}, SharedConfig, "void"},
		{"cli listener on another node", func(s *Shared) {
			s.Relays[1].Pod.Spec.NodeName, s.Relays[1].Argv = "worker-b", append(s.Relays[1].Argv, "--listen-cli=127.0.0.1:9900")
		}, SharedConfig, "fail"},
		{"config file", func(s *Shared) { s.Relays[0].Argv[1] = "--config-file=/etc/rtpengine/rtpengine.conf" }, SharedConfig, "fail"},
		{"second config file", func(s *Shared) {
			s.Relays[0].Argv = append(s.Relays[0].Argv, "--config-file=/etc/rtpengine/rtpengine.conf")
		}, SharedConfig, "fail"},
		{"cli listener", func(s *Shared) { s.Relays[1].Argv = append(s.Relays[1].Argv, "--listen-cli=127.0.0.1:9900") }, SharedConfig, "fail"},
		{"another interface", func(s *Shared) { s.Relays[1].Argv[5] = "--interface=10.77.0.32!192.0.2.31" }, SharedConfig, "fail"},
		{"ranges in either order", func(s *Shared) {
			r := &s.Relays[1]
			r.Block.MediaFirst, r.Block.MediaLast, r.Argv[6], r.Argv[7] = 29990, 29993, "--port-min=29990", "--port-max=29993"
		}, SharedConfig, "holds"},
		{"one range on two addresses", func(s *Shared) {
			r := &s.Relays[1]
			r.LocalIP, r.Argv[5] = "10.77.0.32", "--interface=10.77.0.32!192.0.2.31"
			r.Block.MediaFirst, r.Block.MediaLast, r.Argv[6], r.Argv[7] = 30000, 30003, "--port-min=30000", "--port-max=30003"
		}, SharedConfig, "holds"},
		{"gate on the other's first media port", func(s *Shared) { s.Relays[0].Block.GateIngress.Port = 30008 }, SharedConfig, "fail"},
		{"gate on the other's last media port", func(s *Shared) { s.Relays[0].Block.GateIngress.Port = 30011 }, SharedConfig, "fail"},
		{"gate on the other's media port, on another address", func(s *Shared) {
			s.Relays[0].Block.GateIngress.BindIP, s.Relays[0].Block.GateIngress.Port = "10.77.0.32", 30009
		}, SharedConfig, "holds"},
		{"second port-max", func(s *Shared) { s.Relays[0].Argv = append(s.Relays[0].Argv, "--port-max=40000") }, SharedConfig, "fail"},
		{"short ng listener", func(s *Shared) { s.Relays[1].Argv = append(s.Relays[1].Argv, "-n", "127.0.0.1:2223") }, SharedConfig, "fail"},
		{"a second rtpengine before the scans", func(s *Shared) {
			s.Relays[0].Before = append(s.Relays[0].Before, Process{PID: 13, Ticks: 6, Comm: "rtpengine"})
		}, SharedConfig, "fail"},
		{"disjoint holds", func(*Shared) {}, sockets("m03-disjoint"), "holds"},
		{"listeners hold", func(*Shared) {}, sockets("m03-listeners"), "holds"},
		{"a process gone by the second listing", func(s *Shared) {
			s.Relays[0].Before = append(s.Relays[0].Before, Process{PID: 14, Ticks: 6, Comm: "voip-relay"})
			addSocket(s, "idle", `udp UNCONN 0 0 10.77.0.31:30009 0.0.0.0:* users:(("voip-relay",pid=14,fd=3))`)
		}, sockets("m03-disjoint"), "fail"},
		{"one socket for both", func(s *Shared) {
			addSocket(s, "offers", `udp UNCONN 0 0 10.77.0.31:30001 0.0.0.0:* users:(("rtpengine",pid=11,fd=21),("rtpengine",pid=21,fd=21))`)
		}, sockets("m03-disjoint"), "fail"},
		{"media in the other's range", func(s *Shared) {
			addSocket(s, "offers", `udp UNCONN 0 0 10.77.0.31:30009 0.0.0.0:* users:(("rtpengine",pid=11,fd=22))`)
		}, sockets("m03-disjoint"), "fail"},
		{"gate to the other's backend", func(s *Shared) {
			addSocket(s, "idle", `tcp ESTAB 0 0 127.0.0.1:41000 127.0.0.1:26004 users:(("voip-relay",pid=10,fd=8))`)
		}, sockets("m03-disjoint"), "fail"},
		{"own backend connection", func(s *Shared) {
			addSocket(s, "idle", `tcp ESTAB 0 0 127.0.0.1:41000 127.0.0.1:26003 users:(("voip-relay",pid=10,fd=8))`)
		}, sockets("m03-disjoint"), "holds"},
		{"one socket off the ports", func(s *Shared) {
			addSocket(s, "idle", `u_str ESTAB 0 0 * 5601 * 5602 users:(("voip-relay",pid=10,fd=9),("voip-relay",pid=20,fd=9))`)
		}, sockets("m03-disjoint"), "fail"},
		{"the other's port on any address", func(s *Shared) {
			addSocket(s, "offers", `udp UNCONN 0 0 0.0.0.0:30009 0.0.0.0:* users:(("voip-relay",pid=10,fd=10))`)
		}, sockets("m03-disjoint"), "fail"},
		{"the other's port on another address", func(s *Shared) {
			addSocket(s, "offers", `udp UNCONN 0 0 10.77.0.99:30009 0.0.0.0:* users:(("voip-relay",pid=10,fd=10))`)
		}, sockets("m03-disjoint"), "holds"},
		{"socket to the other's gate", func(s *Shared) {
			addSocket(s, "idle", `udp ESTAB 0 0 10.77.0.31:41000 10.77.0.31:25004 users:(("voip-relay",pid=10,fd=11))`)
		}, sockets("m03-disjoint"), "fail"},
		{"the other's backend port on any address", func(s *Shared) {
			addSocket(s, "idle", `tcp LISTEN 0 5 0.0.0.0:26004 0.0.0.0:* users:(("voip-relay",pid=10,fd=12))`)
		}, sockets("m03-disjoint"), "fail"},
		{"udp on the other's backend port", func(s *Shared) {
			addSocket(s, "idle", `udp UNCONN 0 0 127.0.0.1:26004 0.0.0.0:* users:(("voip-relay",pid=10,fd=13))`)
		}, sockets("m03-disjoint"), "holds"},
		{"tcp on the other's media port", func(s *Shared) {
			addSocket(s, "offers", `tcp ESTAB 0 0 10.77.0.31:30009 192.0.2.9:80 users:(("voip-relay",pid=10,fd=14))`)
		}, sockets("m03-disjoint"), "holds"},
		{"the other's backend port on another address", func(s *Shared) {
			addSocket(s, "idle", `tcp ESTAB 0 0 10.77.0.31:26004 192.0.2.9:5060 users:(("voip-relay",pid=10,fd=16))`)
		}, sockets("m03-disjoint"), "holds"},
		{"connected socket", func(s *Shared) {
			addSocket(s, "offers", `udp ESTAB 0 0 10.77.0.31:45000 192.0.2.53:53 users:(("rtpengine",pid=11,fd=24))`)
		}, sockets("m03-listeners"), "holds"},
		{"tcp listener on a media port", func(s *Shared) {
			addSocket(s, "offers", `tcp LISTEN 0 5 10.77.0.31:30001 0.0.0.0:* users:(("rtpengine",pid=11,fd=25))`)
		}, sockets("m03-listeners"), "fail"},
		{"udp on the backend", func(s *Shared) {
			addSocket(s, "idle", `udp UNCONN 0 0 127.0.0.1:26003 0.0.0.0:* users:(("rtpengine",pid=11,fd=27))`)
		}, sockets("m03-listeners"), "fail"},
		{"media above the range", func(s *Shared) {
			addSocket(s, "offers", `udp UNCONN 0 0 10.77.0.31:30004 0.0.0.0:* users:(("rtpengine",pid=11,fd=26))`)
		}, sockets("m03-listeners"), "fail"},
		{"image's ng listener", func(s *Shared) {
			addSocket(s, "idle", `udp UNCONN 0 0 127.0.0.1:2223 0.0.0.0:* users:(("rtpengine",pid=21,fd=5))`)
		}, sockets("m03-listeners"), "fail"},
		{"cli listener open", func(s *Shared) {
			addSocket(s, "offers", `tcp LISTEN 0 5 127.0.0.1:9900 0.0.0.0:* users:(("rtpengine",pid=11,fd=6))`)
		}, sockets("m03-listeners"), "fail"},
		{"media on any address", func(s *Shared) {
			addSocket(s, "offers", `udp UNCONN 0 0 0.0.0.0:30001 0.0.0.0:* users:(("rtpengine",pid=11,fd=23))`)
		}, sockets("m03-listeners"), "fail"},
		{"relay listeners hold", func(*Shared) {}, sockets("m03-relay-listeners"), "holds"},
		{"ready socket", func(s *Shared) {
			addSocket(s, "idle", `u_str LISTEN 0 4096 /run/voip-relay/ready.sock 5501 * 0 users:(("voip-relay",pid=10,fd=6))`)
		}, sockets("m03-relay-listeners"), "holds"},
		{"relay's other unix listener", func(s *Shared) {
			addSocket(s, "idle", `u_str LISTEN 0 4096 /run/voip-relay/debug.sock 5503 * 0 users:(("voip-relay",pid=20,fd=11))`)
		}, sockets("m03-relay-listeners"), "fail"},
		{"relay's tcp listener", func(s *Shared) {
			addSocket(s, "offers", `tcp LISTEN 0 4096 127.0.0.1:6060 0.0.0.0:* users:(("voip-relay",pid=10,fd=12))`)
		}, sockets("m03-relay-listeners"), "fail"},
		{"relay's tcp listener on the gate's port", func(s *Shared) {
			addSocket(s, "idle", `tcp LISTEN 0 4096 10.77.0.31:25003 0.0.0.0:* users:(("voip-relay",pid=10,fd=15))`)
		}, sockets("m03-relay-listeners"), "fail"},
		{"gate on any address", func(s *Shared) {
			addSocket(s, "offers", `udp UNCONN 0 0 0.0.0.0:25003 0.0.0.0:* users:(("voip-relay",pid=10,fd=13))`)
		}, sockets("m03-relay-listeners"), "fail"},
		{"ready socket as a datagram socket", func(s *Shared) {
			addSocket(s, "idle", `u_dgr UNCONN 0 0 /run/voip-relay/ready.sock 5506 * 0 users:(("voip-relay",pid=10,fd=17))`)
		}, sockets("m03-relay-listeners"), "fail"},
		{"relay's connection", func(s *Shared) {
			addSocket(s, "idle", `u_str ESTAB 0 0 * 5504 * 5505 users:(("voip-relay",pid=10,fd=14))`)
		}, sockets("m03-relay-listeners"), "holds"},
		{"another process's listener", func(s *Shared) {
			addSocket(s, "idle", `udp UNCONN 0 0 127.0.0.1:2223 0.0.0.0:* users:(("rtpengine",pid=99,fd=5))`)
		}, sockets("m03-listeners"), "holds"},
	} {
		s := sharedRun()
		tc.edit(&s)
		if o := tc.judge(s); string(o.Result) != tc.want {
			t.Errorf("%s: %s is %s, want %s: %v", tc.name, o.Kind, o.Result, tc.want, o.Reasons)
		}
	}
}

// sharedDir writes s to a directory as M03 reads a run, with a reply
// of result in each relay's journal, none if result is "", and unsent
// as the reason the driver gives for not sending the offer.
func sharedDir(t *testing.T, s Shared, unsent, result string) string {
	t.Helper()
	files := map[string]any{}
	var epochs v1alpha1.RelayEpochList
	offers := map[string]map[string]string{}
	eo := v1alpha1.EndpointOwnership{Spec: v1alpha1.EndpointOwnershipSpec{LocalIP: s.Relays[0].LocalIP}}
	for i, r := range s.Relays {
		name := r.Pod.Name
		r.Claim.UID = types.UID(fmt.Sprintf("uid-%d", i))
		files[name+".json"], files["claim-"+name+".json"] = r.Pod, r.Claim
		epochs.Items = append(epochs.Items, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{ClaimUID: string(r.Claim.UID), Block: r.Block.Name}})
		eo.Spec.Blocks = append(eo.Spec.Blocks, r.Block)
		for when, ps := range map[string][]Process{"before": r.Before, "after": r.After} {
			var b strings.Builder
			for _, p := range ps {
				fmt.Fprintf(&b, "100 %d %d %s\n", p.PID, p.Ticks, p.Comm)
			}
			files["procs-"+name+"-"+when+".txt"] = b.String() + "# at 100 rc 0\n"
		}
		files["cmdline-"+name] = strings.Join(r.Argv, "\x00") + "\x00end\n"
		offers[name] = map[string]string{"offerID": "m03-offer-" + name, "unsent": unsent}
		var reply []byte
		if result != "" {
			reply = []byte("c1 d6:result" + result + "e")
		}
		sent, err := json.Marshal(map[string]any{"name": "offer", "reply": reply})
		if err != nil {
			t.Fatal(err)
		}
		files["ngsend-offer-"+name+".jsonl"] = string(sent)
	}
	files["relayepochs.json"], files["endpointownerships.json"] = epochs, v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{eo}}
	files["offers.json"] = offers
	for name, sc := range s.Scans {
		var b strings.Builder
		for _, k := range sc.Sockets {
			fmt.Fprintf(&b, "%s %s 0 0 %s %s", k.Netid, k.State, k.Local, k.Peer)
			for _, p := range k.Holders {
				fmt.Fprintf(&b, ` users:(("%s",pid=%d,fd=3))`, p.Comm, p.PID)
			}
			b.WriteString("\n")
		}
		files["sockets-"+name+".txt"] = fmt.Sprintf("%s# rc %d\n", b.String(), sc.RC)
	}
	dir := writeFiles(t, files)
	for _, r := range s.Relays {
		id := "m03-offer-" + r.Pod.Name
		recs := []journal.Record{{Kind: journal.Request, ID: id}}
		if result != "" {
			recs = append(recs, journal.Record{Kind: journal.Reply, ID: id, Result: result})
		}
		writeJournal(t, filepath.Join(dir, "ng-"+r.Pod.Name+".journal"), recs...)
	}
	return dir
}

func TestM03(t *testing.T) {
	for _, tc := range []struct {
		name, unsent, result string
		want                 map[string]string
	}{
		{"holds", "", "ok", map[string]string{}},
		{"unsent", "no ngsend in the stage", "ok", map[string]string{"m03-scan": "void"}},
		{"refused", "", "error", map[string]string{"m03-scan": "fail"}},
		{"no reply", "", "", map[string]string{"m03-scan": "fail"}},
	} {
		obs, err := M03(sharedDir(t, sharedRun(), tc.unsent, tc.result))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var kinds []string
		for _, o := range obs {
			kinds = append(kinds, o.Kind)
			want := cmp.Or(tc.want[o.Kind], "holds")
			if string(o.Result) != want {
				t.Errorf("%s: %s is %s, want %s: %v", tc.name, o.Kind, o.Result, want, o.Reasons)
			}
		}
		if want := []string{"m03-placement", "m03-scan", "m03-config", "m03-owners", "m03-disjoint", "m03-listeners", "m03-relay-listeners"}; !slices.Equal(kinds, want) {
			t.Errorf("%s: kinds %q, want %q", tc.name, kinds, want)
		}
	}
}

// A file that the driver did not read to its end voids the run.
func TestM03CutFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, file, from, to string }{
		{"a cut listing", "procs-relay-2-after.txt", "# at 100 rc 0\n", ""},
		{"a failed listing", "procs-relay-1-before.txt", "rc 0", "rc 4"},
		{"an empty listing", "procs-relay-1-after.txt", "", ""},
		{"an rtpengine without its argv", "procs-relay-1-after.txt", "# at 100 rc 0\n", "100 13 12 rtpengine?Z\n# at 100 rc 0\n"},
		{"an argv cut inside an argument", "cmdline-relay-1", "26003\x00end\n", "26"},
		{"an argv cut between arguments", "cmdline-relay-1", "--listen-tcp-ng=127.0.0.1:26003\x00end\n", ""},
		{"no argv", "cmdline-relay-1", "", ""},
		{"a scan cut inside a line", "sockets-idle.txt", " 0.0.0.0:* users:((\"rtpengine\",pid=21,fd=3))\n# rc 0\n", ""},
	} {
		dir := sharedDir(t, sharedRun(), "", "ok")
		file := filepath.Join(dir, tc.file)
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		cut := ""
		if tc.from != "" {
			cut = strings.Replace(string(b), tc.from, tc.to, 1)
		}
		if err := os.WriteFile(file, []byte(cut), 0o644); err != nil {
			t.Fatal(err)
		}
		obs, err := M03(dir)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for _, o := range obs {
			if (o.Result == "void") != (o.Kind == "m03-scan") || o.Result == "fail" {
				t.Errorf("%s: %s is %s, want only m03-scan void: %v", tc.name, o.Kind, o.Result, o.Reasons)
			}
		}
	}
}

// A second rtpengine that relay-1 starts after its offer, listed only
// after the scans, fails the run with its sockets.
func TestM03SecondRTPengine(t *testing.T) {
	s := sharedRun()
	s.Relays[0].After = append(s.Relays[0].After, Process{PID: 13, Ticks: 12, Comm: "rtpengine"})
	addSocket(&s, "offers", `udp UNCONN 0 0 10.77.0.31:30009 0.0.0.0:* users:(("rtpengine",pid=13,fd=5))`)
	addSocket(&s, "offers", `udp UNCONN 0 0 0.0.0.0:2223 0.0.0.0:* users:(("rtpengine",pid=13,fd=6))`)
	obs, err := M03(sharedDir(t, s, "", "ok"))
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range obs {
		want := "holds"
		if slices.Contains([]string{"m03-config", "m03-disjoint", "m03-listeners"}, o.Kind) {
			want = "fail"
		}
		if string(o.Result) != want {
			t.Errorf("%s is %s, want %s: %v", o.Kind, o.Result, want, o.Reasons)
		}
	}
}

// An RTPengine of relay-1 that ended between the lists fails m03-scan,
// when the second list has it without its argv, and beside a new one that
// has none. So does a socket of an rtpengine that no list has with its argv.
func TestM03EndedRTPengine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, to string
		holder   int // of a socket in the offers scan, or 0
	}{
		{"not started again", "100 11 8 rtpengine?Z\n", 0},
		{"started again", "100 11 8 rtpengine?Z\n100 13 12 rtpengine\n", 0},
		{"both without an argv", "100 11 8 rtpengine?Z\n100 13 12 rtpengine?Z\n", 0},
		{"gone, the new one's unknown", "100 13 12 rtpengine?Z\n", 0},
		{"a socket of the new one", "100 11 8 rtpengine\n100 13 12 rtpengine?Z\n", 13},
		{"a socket of neither relay's", "100 11 8 rtpengine\n100 13 12 rtpengine?Z\n", 99},
	} {
		s := sharedRun()
		if tc.holder > 0 {
			addSocket(&s, "offers", fmt.Sprintf(`udp UNCONN 0 0 0.0.0.0:2223 0.0.0.0:* users:(("rtpengine",pid=%d,fd=5))`, tc.holder))
		}
		dir := sharedDir(t, s, "", "ok")
		file := filepath.Join(dir, "procs-relay-1-after.txt")
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(strings.Replace(string(b), "100 11 8 rtpengine\n", tc.to, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		obs, err := M03(dir)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); obs[1].Result != "fail" || r.Verdict.Value != "FAIL" {
			t.Errorf("%s: m03-scan is %s, the run %+v, want both to fail", tc.name, obs[1].Result, r.Verdict)
		}
	}
}

// The reason of a failure tells an offer that the gate refused from one
// without a reply.
func TestM03Refused(t *testing.T) {
	for result, want := range map[string]string{"error": `the reply was "c1 d6:resulterrore"`, "": "no reply came"} {
		obs, err := M03(sharedDir(t, sharedRun(), "", result))
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(obs[1].Reasons); !strings.Contains(got, want) {
			t.Errorf("result %q: m03-scan's reasons %s, want %q", result, got, want)
		}
	}
}

func TestM03ReplyNotRead(t *testing.T) {
	dir := sharedDir(t, sharedRun(), "", "error")
	if err := errors.Join(os.Truncate(filepath.Join(dir, "ngsend-offer-relay-1.jsonl"), 9), os.Remove(filepath.Join(dir, "ngsend-offer-relay-2.jsonl"))); err != nil {
		t.Fatal(err)
	}
	obs, err := M03(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"the reply was not read: ngsend-offer-relay-1.jsonl", "ngsend-offer-relay-2.jsonl was not read"} {
		if got := fmt.Sprint(obs[1].Reasons); !strings.Contains(got, want) {
			t.Errorf("m03-scan's reasons %s, want %q", got, want)
		}
	}
}

func TestM03CutJournal(t *testing.T) {
	for name, cut := range journalCuts {
		dir := sharedDir(t, sharedRun(), "", "ok")
		if err := cut(filepath.Join(dir, "ng-relay-2.journal")); err != nil {
			t.Fatal(err)
		}
		if obs, err := M03(dir); err != nil || len(obs) < 2 || obs[1].Kind != "m03-scan" || obs[1].Result != "void" {
			t.Errorf("%s: M03() = %v, %v; want m03-scan void", name, obs, err)
		}
	}
}

// A placement that does not hold voids the rows that need it, and the
// others still fail the run.
func TestM03Placement(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Shared)
		void []string
	}{
		{"not Ready", func(s *Shared) { s.Relays[1].Pod.Status.Conditions = nil }, []string{"m03-placement"}},
		{"no device", func(s *Shared) { s.Relays[1].Claim.Status.Allocation = nil }, []string{"m03-placement"}},
		{"another node", func(s *Shared) {
			s.Relays[1].Pod.Spec.NodeName, s.Relays[1].Block.RelayBackend.Port = "worker-b", 26003
			s.Relays[1].Argv[8] = s.Relays[0].Argv[8]
			s.Scans["idle"].Sockets[3].Local, s.Scans["offers"].Sockets[4].Local = "127.0.0.1:26003", "127.0.0.1:26003"
		}, []string{"m03-placement", "m03-scan", "m03-config", "m03-disjoint"}},
		{"no block", func(s *Shared) { s.Relays[1].Block, s.Relays[1].LocalIP = v1alpha1.BlockEntry{}, "" },
			[]string{"m03-placement", "m03-scan", "m03-config", "m03-disjoint", "m03-listeners", "m03-relay-listeners"}},
	} {
		s := sharedRun()
		tc.edit(&s)
		r := g1.VariantRun{Observations: judgeShared(s)}
		for _, o := range r.Observations {
			if want := slices.Contains(tc.void, o.Kind); (o.Result == "void") != want || o.Result == "fail" {
				t.Errorf("%s: %s is %s, want void %t: %v", tc.name, o.Kind, o.Result, want, o.Reasons)
			}
		}
		if r.Judge(); r.Verdict.Value != "INVALID" {
			t.Errorf("%s: %+v, want INVALID", tc.name, r.Verdict)
		}
		for what, violate := range map[string]func(*Shared){
			"a second rtpengine": func(s *Shared) {
				s.Relays[0].After = append(s.Relays[0].After, Process{PID: 13, Ticks: 12, Comm: "rtpengine"})
			},
			"a socket of both relays": func(s *Shared) {
				addSocket(s, "idle", `u_str ESTAB 0 0 * 1 * 0 users:(("voip-relay",pid=10,fd=8),("voip-relay",pid=20,fd=8))`)
			},
			"a listener of relay-1": func(s *Shared) {
				addSocket(s, "idle", `tcp LISTEN 0 5 0.0.0.0:9900 0.0.0.0:* users:(("rtpengine",pid=11,fd=6))`)
			},
		} {
			s := sharedRun()
			tc.edit(&s)
			violate(&s)
			r := g1.VariantRun{Observations: judgeShared(s)}
			if r.Judge(); r.Verdict.Value != "FAIL" {
				t.Errorf("%s, %s: %+v, want FAIL", tc.name, what, r.Verdict)
			}
		}
	}
}

// An argv or a listener that no block explains fails the run also when its
// relay has no block, with that void beside it.
func TestM03NoBlock(t *testing.T) {
	engine := func(k string) func(*Shared) {
		return func(s *Shared) { addSocket(s, "idle", k+` users:(("rtpengine",pid=21,fd=6))`) }
	}
	relay := func(k string) func(*Shared) {
		return func(s *Shared) { addSocket(s, "idle", k+` users:(("voip-relay",pid=20,fd=6))`) }
	}
	for _, tc := range []struct {
		name, kind, want string
		edit             func(*Shared)
	}{
		{"a config file", "m03-config", "fail", func(s *Shared) { s.Relays[1].Argv[1] = "--config-file=/etc/x" }},
		{"a config file named like none", "m03-config", "fail", func(s *Shared) { s.Relays[1].Argv[1] = "--config-file=none.conf" }},
		{"a cli listener", "m03-config", "fail", func(s *Shared) { s.Relays[1].Argv = append(s.Relays[1].Argv, "--listen-cli=0.0.0.0:9900") }},
		{"no port-max", "m03-config", "fail", func(s *Shared) { s.Relays[1].Argv = slices.Delete(s.Relays[1].Argv, 7, 8) }},
		{"a backend on every address", "m03-config", "fail", func(s *Shared) { s.Relays[1].Argv[8] = "--listen-tcp-ng=0.0.0.0:26004" }},
		{"only fixed arguments", "m03-config", "fail", func(s *Shared) { s.Relays[1].Argv = s.Relays[1].Argv[:3] }},
		{"no argv", "m03-config", "void", func(s *Shared) { s.Relays[1].Argv = []string{""} }},
		{"rtpengine on every address, tcp", "m03-listeners", "fail", engine("tcp LISTEN 0 5 0.0.0.0:9900 0.0.0.0:*")},
		{"rtpengine on every address, udp", "m03-listeners", "fail", engine("udp UNCONN 0 0 0.0.0.0:2223 0.0.0.0:*")},
		{"rtpengine on every IPv6 address", "m03-listeners", "fail", engine("udp UNCONN 0 0 [::]:2223 [::]:*")},
		{"rtpengine on the node's address, tcp", "m03-listeners", "fail", engine("tcp LISTEN 0 5 10.77.0.31:9900 0.0.0.0:*")},
		{"voip-relay on every address", "m03-relay-listeners", "fail", relay("udp UNCONN 0 0 0.0.0.0:25004 0.0.0.0:*")},
		{"voip-relay on tcp", "m03-relay-listeners", "fail", relay("tcp LISTEN 0 5 127.0.0.1:9901 0.0.0.0:*")},
		{"voip-relay's ready.sock", "m03-relay-listeners", "void", relay("u_str LISTEN 0 5 /run/voip-relay/ready.sock 7 * 0")},
	} {
		s := sharedRun()
		s.Relays[1].Block, s.Relays[1].LocalIP = v1alpha1.BlockEntry{}, ""
		tc.edit(&s)
		r := g1.VariantRun{Observations: judgeShared(s)}
		for _, o := range r.Observations {
			if o.Kind == tc.kind && (string(o.Result) != tc.want || !strings.Contains(fmt.Sprint(o.Reasons), "no block of relay-2's claim")) {
				t.Errorf("%s: %s is %s, want %s with the missing block: %v", tc.name, o.Kind, o.Result, tc.want, o.Reasons)
			}
			if o.Kind == "m03-config" && o.Result == "fail" && !strings.Contains(fmt.Sprint(o.Reasons), "not the argv of any block") {
				t.Errorf("%s: m03-config's reasons %v", tc.name, o.Reasons)
			}
		}
		want := map[string]runjson.VerdictValue{"fail": "FAIL", "void": "INVALID"}[tc.want]
		if r.Judge(); r.Verdict.Value != want {
			t.Errorf("%s: %+v, want %s", tc.name, r.Verdict, want)
		}
	}
}

// Relays that share a device fail the run even when one is not Ready.
func TestM03SharedDevice(t *testing.T) {
	s := sharedRun()
	s.Relays[1].Claim.Status.Allocation, s.Relays[1].Pod.Status.Conditions = s.Relays[0].Claim.Status.Allocation, nil
	obs, err := M03(sharedDir(t, s, "", "ok"))
	r := g1.VariantRun{Observations: obs}
	r.Judge()
	if err != nil || r.Verdict.Value != "FAIL" {
		t.Errorf("%+v, %v; want FAIL", r.Verdict, err)
	}
}

// m03.sh keeps only the objects when relay-2 does not become Ready.
func TestM03ObjectsOnly(t *testing.T) {
	for want, claim := range map[runjson.VerdictValue]int{"FAIL": 0, "INVALID": 1} {
		s := sharedRun()
		s.Relays[1].Claim.Status.Allocation, s.Relays[1].Pod.Status.Conditions = s.Relays[claim].Claim.Status.Allocation, nil
		dir := sharedDir(t, s, "", "ok")
		for _, glob := range []string{"procs-*", "cmdline-*", "sockets-*", "offers.json", "ng-*", "ngsend-*"} {
			lost, err := filepath.Glob(filepath.Join(dir, glob))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range lost {
				if err := os.Remove(f); err != nil {
					t.Fatal(err)
				}
			}
		}
		obs, err := M03(dir)
		r := g1.VariantRun{Observations: obs}
		r.Judge()
		if err != nil || r.Verdict.Value != want {
			t.Errorf("relay-2 with relay-%d's device: %+v, %v; want %s", claim+1, r.Verdict, err, want)
		}
	}
}

// Without a file of relay-2, or with a part of it, a good run is void and
// one with a second rtpengine on relay-1 still fails.
func TestM03LostFiles(t *testing.T) {
	t.Parallel()
	second := sharedRun()
	second.Relays[0].After = append(second.Relays[0].After, Process{PID: 13, Ticks: 12, Comm: "rtpengine"})
	addSocket(&second, "offers", `udp UNCONN 0 0 0.0.0.0:2223 0.0.0.0:* users:(("rtpengine",pid=13,fd=6))`)
	for _, name := range []string{"procs-relay-2-before.txt", "procs-relay-2-after.txt", "cmdline-relay-2", "sockets-idle.txt", "offers.json", "ng-relay-2.journal"} {
		for how, change := range map[string]func(file string, b []byte) error{
			"missing": func(file string, _ []byte) error { return os.Remove(file) },
			"empty":   func(file string, _ []byte) error { return os.WriteFile(file, nil, 0o644) },
			"cut":     func(file string, b []byte) error { return os.WriteFile(file, b[:len(b)-9], 0o644) },
		} {
			for want, s := range map[runjson.VerdictValue]Shared{"INVALID": sharedRun(), "FAIL": second} {
				unsent := ""
				if want == "FAIL" && !strings.HasSuffix(name, ".journal") {
					unsent = "not sent" // M03 then skips the journals, slow to read with -race
				}
				file := filepath.Join(sharedDir(t, s, unsent, "ok"), name)
				b, err := os.ReadFile(file)
				if err == nil {
					err = change(file, b)
				}
				if err != nil {
					t.Fatal(err)
				}
				obs, err := M03(filepath.Dir(file))
				r := g1.VariantRun{Observations: obs}
				r.Judge()
				if err != nil || r.Verdict.Value != want {
					t.Errorf("%s %s: %+v, %v; want %s", name, how, r.Verdict, err, want)
				}
			}
		}
	}
}
