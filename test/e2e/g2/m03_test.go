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
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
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
		{"one block", func(s *Shared) { s.Relays[1].Block = s.Relays[0].Block }, SharedPlacement, "void"},
		{"one device", func(s *Shared) { s.Relays[1].Claim.Status.Allocation = s.Relays[0].Claim.Status.Allocation }, SharedPlacement, "void"},
		{"no block", func(s *Shared) { s.Relays[1].Block = v1alpha1.BlockEntry{} }, SharedPlacement, "void"},
		{"no device", func(s *Shared) { s.Relays[0].Claim.Status.Allocation = nil }, SharedPlacement, "void"},
		{"scans hold", func(*Shared) {}, SharedScans, "holds"},
		{"rtpengine restarted", func(s *Shared) { s.Relays[0].After[1].Ticks++ }, SharedScans, "void"},
		{"offer refused", func(s *Shared) { s.Relays[1].NoOffer = "the journal has no ok reply to m03-2" }, SharedScans, "void"},
		{"ss failed", func(s *Shared) { s.Scans["idle"] = Scan{Sockets: s.Scans["idle"].Sockets, RC: 1} }, SharedScans, "void"},
		{"scan missing", func(s *Shared) { delete(s.Scans, "offers") }, SharedScans, "void"},
		{"media over tcp", func(s *Shared) { s.Scans["offers"].Sockets[5].Netid = "tcp" }, SharedScans, "void"},
		{"media above the range", func(s *Shared) { s.Scans["offers"].Sockets[5].Local = "10.77.0.31:30012" }, SharedScans, "void"},
		{"no pids", func(s *Shared) {
			sc := s.Scans["idle"]
			for i := range sc.Sockets {
				sc.Sockets[i].Holders = nil
			}
		}, SharedScans, "void"},
		{"no argv", func(s *Shared) { s.Relays[0].Argv = []string{""} }, SharedScans, "void"},
		{"no media socket", func(s *Shared) { s.Relays[1].Block.MediaFirst = 40000 }, SharedScans, "void"},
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
		{"disjoint holds", func(*Shared) {}, sockets("m03-disjoint"), "holds"},
		{"listeners hold", func(*Shared) {}, sockets("m03-listeners"), "holds"},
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
