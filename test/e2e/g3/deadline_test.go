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
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestStartDeadline(t *testing.T) {
	pod := func(name, app string, args ...string) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"app.kubernetes.io/name": app}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Args: args}}}}
	}
	// Only voip-controller's flag counts.
	node, relay := pod("node-1", "dra-voip-node", "--relay-start-deadline=120s"), pod("relay-1", "voip-relay", "--relay-start-deadline=5s")
	for _, tc := range []struct {
		name string
		pods []corev1.Pod
		want []runjson.Reason
	}{
		{"zero", []corev1.Pod{node, relay, pod("vc-1", "voip-controller", "--leader-elect", "--relay-start-deadline=0s")}, nil},
		{"no flag", []corev1.Pod{pod("vc-1", "voip-controller", "--leader-elect")}, nil},
		{"default", []corev1.Pod{pod("vc-1", "voip-controller", "--relay-start-deadline=0s"), pod("vc-2", "voip-controller", "--relay-start-deadline=120s")},
			[]runjson.Reason{"execution/g3-start-deadline: vc-2 runs with --relay-start-deadline=120s"}},
		{"unparsed", []corev1.Pod{pod("vc-1", "voip-controller", "--relay-start-deadline=soon")},
			[]runjson.Reason{"execution/g3-start-deadline: vc-1 runs with --relay-start-deadline=soon"}},
		{"no controller", []corev1.Pod{node, relay}, []runjson.Reason{"execution/g3-start-deadline: no voip-controller Pod was seen"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := StartDeadline(tc.pods)
			want := runjson.JudgmentResult("holds")
			if tc.want != nil {
				want = "void"
			}
			if o.Kind != "g3-start-deadline" || o.Result != want || !slices.Equal(o.Reasons, tc.want) {
				t.Errorf("StartDeadline() = %+v, want %s %q", o, want, tc.want)
			}
		})
	}
}
