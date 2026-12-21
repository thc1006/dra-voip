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
		{"no media socket", func(s *Shared) { s.Relays[1].Block.MediaFirst = 40000 }, SharedScans, "void"},
	} {
		s := sharedRun()
		tc.edit(&s)
		if o := tc.judge(s); string(o.Result) != tc.want {
			t.Errorf("%s: %s is %s, want %s: %v", tc.name, o.Kind, o.Result, tc.want, o.Reasons)
		}
	}
}
