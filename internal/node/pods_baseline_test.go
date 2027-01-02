//go:build linux && dravoip_baseline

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

package node

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// gatedPod is testPod, which asks worker-a for grant testUID of block.
func gatedPod(block string) *corev1.Pod {
	dir := func(name, path string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: path}}}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-demo", UID: testPod, Labels: map[string]string{endpoint.NodeLabel: "worker-a"},
			Annotations: map[string]string{endpoint.BlockAnnotation: block, endpoint.GrantAnnotation: testUID}},
		Spec: corev1.PodSpec{SchedulingGates: []corev1.PodSchedulingGate{{Name: endpoint.GrantGate}},
			Volumes: []corev1.Volume{{Name: "run"}, dir("config", files.ClaimsDir+"/"+testUID), dir("journal", files.JournalDir+"/"+testUID)},
			Containers: []corev1.Container{{Name: "relay", VolumeMounts: []corev1.VolumeMount{
				{Name: "config", MountPath: files.MountDir, ReadOnly: true}, {Name: "journal", MountPath: files.JournalDir}}}}},
	}
}

// baselineNode returns a started node whose record has testBlock, of the
// other authority, and a block of this build's, whose name it returns.
func baselineNode(t *testing.T) (*testNode, string) {
	t.Helper()
	tn := newStartNode(t)
	blocks := tn.api.eo.Spec.Blocks
	blocks[0].Authority = string(endpoint.BuildAuthority)
	b := grow(t, &tn.api.eo, 20512, 1)
	tn.api.eo.Spec.Blocks[0].Authority = string(otherAuthority)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	return tn, endpoint.DeviceName(b)
}

// gates returns how many gates p still has in kube.
func gates(t *testing.T, kube *fake.Clientset, p *corev1.Pod) int {
	t.Helper()
	got, err := kube.CoreV1().Pods(p.Namespace).Get(t.Context(), p.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return len(got.Spec.SchedulingGates)
}

// A Pod gets its block, files and socket before its gate goes, and again
// after a restart that came between the two.
func TestBaselineAdmitPod(t *testing.T) {
	tn, block := baselineNode(t)
	p := gatedPod(block)
	kube := fake.NewClientset(p)
	for range 2 {
		if err := tn.admitPod(t.Context(), kube, p); err != nil {
			t.Fatal(err)
		}
		if b, _ := tn.stored(t, block); b.State != "Prepared" || b.ClaimUID != testUID || b.PodUID != testPod {
			t.Errorf("block %+v, want Prepared for grant %s of Pod %s", b, testUID, testPod)
		}
		for _, f := range []string{files.EndpointName, "node.sock"} {
			if _, err := os.Stat(filepath.Join(tn.Claims, testUID, f)); err != nil {
				t.Error(err)
			}
		}
		if n := gates(t, kube, p); n != 0 {
			t.Errorf("%d gates left, want none", n)
		}
		tn.stopServingAll()
		if _, err := kube.CoreV1().Pods(p.Namespace).Update(t.Context(), p, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

// A Pod that is not as the baseline controller makes one, or asks for what
// it cannot have, keeps its gate and gets no block.
func TestBaselineAdmitPodRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(t *testing.T, tn *testNode, p *corev1.Pod)
		err   string
		retry bool
	}{
		{"a grant that is no UUID", func(_ *testing.T, _ *testNode, p *corev1.Pod) { p.Annotations[endpoint.GrantAnnotation] = "../x" }, "", false},
		{"another namespace", func(_ *testing.T, _ *testNode, p *corev1.Pod) { p.Namespace = "default" }, "not managed", false},
		{"another node", func(_ *testing.T, _ *testNode, p *corev1.Pod) { p.Labels[endpoint.NodeLabel] = "worker-b" }, `for node "worker-b"`, false},
		{"another grant's directory", func(_ *testing.T, _ *testNode, p *corev1.Pod) {
			p.Spec.Volumes[2].HostPath.Path = files.JournalDir + "/" + otherUID
		}, "host paths", false},
		{"a host path more", func(_ *testing.T, _ *testNode, p *corev1.Pod) {
			p.Spec.Volumes[0].HostPath = &corev1.HostPathVolumeSource{Path: "/run"}
		}, "host paths", false},
		{"a host path less", func(_ *testing.T, _ *testNode, p *corev1.Pod) { p.Spec.Volumes = p.Spec.Volumes[:2] }, "host paths", false},
		{"a writable configuration", func(_ *testing.T, _ *testNode, p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[0].ReadOnly = false }, "writable", false},
		{"a writable configuration in an init container", func(_ *testing.T, _ *testNode, p *corev1.Pod) {
			p.Spec.InitContainers = []corev1.Container{{Name: "install", VolumeMounts: []corev1.VolumeMount{{Name: "config"}}}}
		}, "writable", false},
		{"a block of the other authority", func(_ *testing.T, _ *testNode, p *corev1.Pod) { p.Annotations[endpoint.BlockAnnotation] = testBlock }, BlockOtherAuthority, false},
		{"a grant that was released", func(t *testing.T, tn *testNode, _ *corev1.Pod) {
			if err := tn.unprepare(t, testUID); err != nil {
				t.Fatal(err)
			}
		}, ClaimRevoked, false},
		{"another Pod's grant", func(t *testing.T, tn *testNode, p *corev1.Pod) {
			if err := tn.preparePod(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			p.UID = otherUID
		}, "is of Pod " + testPod, false},
		{"a held block", func(t *testing.T, tn *testNode, p *corev1.Pod) {
			first := p.DeepCopy()
			first.UID, first.Annotations[endpoint.GrantAnnotation] = otherUID, otherUID
			first.Spec.Volumes[1].HostPath.Path, first.Spec.Volumes[2].HostPath.Path = files.ClaimsDir+"/"+otherUID, files.JournalDir+"/"+otherUID
			if err := tn.preparePod(t.Context(), first); err != nil {
				t.Fatal(err)
			}
		}, BlockHeld, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tn, block := baselineNode(t)
			p := gatedPod(block)
			tc.edit(t, tn, p)
			before, _ := tn.stored(t, block)
			kube := fake.NewClientset(p)
			if err := tn.admitPod(t.Context(), kube, p); err == nil || !strings.Contains(err.Error(), tc.err) || errors.Is(err, reconcile.ErrRetry) != tc.retry {
				t.Errorf("admitPod = %v, want an error with %q, retry %v", err, tc.err, tc.retry)
			}
			if after, _ := tn.stored(t, block); after.State != before.State || after.ClaimUID != before.ClaimUID || after.PodUID != before.PodUID {
				t.Errorf("block %+v, was %+v", after, before)
			}
			if n := gates(t, kube, p); n != 1 {
				t.Errorf("%d gates, want the one left", n)
			}
		})
	}
}

// The gate stays on a Pod that took the name, or that has another gate.
func TestBaselineAdmitPodChanged(t *testing.T) {
	for _, edit := range []func(*corev1.Pod){
		func(p *corev1.Pod) { p.UID = otherUID },
		func(p *corev1.Pod) {
			p.Spec.SchedulingGates = append([]corev1.PodSchedulingGate{{Name: "example.com/wait"}}, p.Spec.SchedulingGates...)
		},
	} {
		tn, block := baselineNode(t)
		p := gatedPod(block)
		now := p.DeepCopy()
		edit(now)
		kube := fake.NewClientset(now)
		if err := tn.admitPod(t.Context(), kube, p); err == nil {
			t.Error("admitPod of a Pod that changed = nil, want an error")
		}
		if n := gates(t, kube, p); n != len(now.Spec.SchedulingGates) {
			t.Errorf("%d gates, want %d", n, len(now.Spec.SchedulingGates))
		}
	}
}

// The gate stays when the record shows, after the grant or before its
// commit, that the node's state is stale: the Pod's block is Quarantined.
func TestBaselineAdmitPodStale(t *testing.T) {
	for _, open := range []bool{false, true} {
		tn, block := baselineNode(t)
		p := gatedPod(block)
		if open {
			tn.api.lostCAS = 1
		}
		if err := tn.preparePod(t.Context(), p); (err != nil) != open {
			t.Fatalf("open %t: %v", open, err)
		}
		if open {
			tn.confirmOpen(t)
		}
		st := tn.api.eo.Status
		st.Generation += 5
		if open {
			st.TxnID = ids.TxnID{8}.String()
		}
		tn.api.put(st)
		kube := fake.NewClientset(p)
		if err := tn.admitPod(t.Context(), kube, p); err == nil || !strings.Contains(err.Error(), "is Quarantined") {
			t.Errorf("open %t: admitPod = %v, want an error that the block is Quarantined", open, err)
		}
		if b, _ := tn.stored(t, block); b.State != "Quarantined" {
			t.Errorf("open %t: block is %s, want Quarantined", open, b.State)
		}
		if n := gates(t, kube, p); n != 1 {
			t.Errorf("open %t: %d gates, want the one left", open, n)
		}
	}
}

func TestBaselineGated(t *testing.T) {
	now := metav1.Now()
	for _, tc := range []struct {
		edit func(*corev1.Pod)
		want bool
	}{
		{func(*corev1.Pod) {}, true},
		{func(p *corev1.Pod) { p.Spec.SchedulingGates = nil }, false},
		{func(p *corev1.Pod) { p.Spec.SchedulingGates[0].Name = "example.com/wait" }, false},
		{func(p *corev1.Pod) {
			p.Spec.SchedulingGates = append(p.Spec.SchedulingGates, corev1.PodSchedulingGate{Name: "example.com/wait"})
		}, false},
		{func(p *corev1.Pod) { p.DeletionTimestamp = &now }, false},
	} {
		p := gatedPod(testBlock)
		if tc.edit(p); gated(p) != tc.want {
			t.Errorf("gated(%v, deleted %v) = %v, want %v", p.Spec.SchedulingGates, p.DeletionTimestamp, !tc.want, tc.want)
		}
	}
}
