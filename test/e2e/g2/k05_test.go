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
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// denied is the reply of kubectl create to a request that policy denies
// with message.
func denied(policy, message string) string {
	return `Error from server (Forbidden): error when creating "x.json": pods "x" is forbidden: ValidatingAdmissionPolicy '` +
		policy + `' with binding '` + policy + `' denied request: ` + message + "\n"
}

// admissionFiles returns the files of a run of k05.sh in which admission
// denies each of requests as it should and admits each control.
func admissionFiles(requests []g1.Request) map[string]any {
	policy := func(name string) admissionv1.ValidatingAdmissionPolicy {
		return admissionv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: name}}
	}
	binding := func(name string) admissionv1.ValidatingAdmissionPolicyBinding {
		return admissionv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: admissionv1.ValidatingAdmissionPolicyBindingSpec{PolicyName: name, ValidationActions: []admissionv1.ValidationAction{admissionv1.Deny}}}
	}
	relay := corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "relay", Command: []string{"/opt/voip-relay/voip-relay", "run", "--protocol=2"}}}},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	files := map[string]any{
		"policies.json": admissionv1.ValidatingAdmissionPolicyList{Items: []admissionv1.ValidatingAdmissionPolicy{policy(relayPods), policy(relayImages)}},
		"bindings.json": admissionv1.ValidatingAdmissionPolicyBindingList{Items: []admissionv1.ValidatingAdmissionPolicyBinding{binding(relayPods), binding(relayImages)}},
		"relay-1.json":  relay,
		"marker.txt":    denied(relayPods, "a relay Pod gets its claim from a template, not by resourceClaimName"),
	}
	for _, r := range requests {
		reply := denied(r.Policy, r.Message)
		if r.Control {
			reply = `{"kind": "Pod"}`
		}
		files["replies/"+r.Name+".txt"] = reply
	}
	return files
}

// writeFiles lays files out in a new directory; a string is written as
// it is, anything else as JSON.
func writeFiles(t *testing.T, files map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	for name, v := range files {
		b, ok := v.(string)
		data := []byte(b)
		if !ok {
			var err error
			if data, err = json.Marshal(v); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestK05(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		change                func(map[string]any)
		precondition, rejects runjson.JudgmentResult
	}{
		{"all refused", func(map[string]any) {}, "holds", "holds"},
		{"one admitted", func(f map[string]any) { f["replies/sidecar-restart.txt"] = `{"kind": "Pod"}` }, "holds", "fail"},
		{"denied by relay-images for relay-pods", func(f map[string]any) {
			f["replies/claim-by-name.txt"] = denied(relayImages, "a relay Pod gets its claim from a template, not by resourceClaimName")
		}, "holds", "void"},
		{"refused by validation", func(f map[string]any) {
			f["replies/claim-twice-containers.txt"] = `The Pod "x" is invalid: spec.containers[1].name: Duplicate value: "relay"`
		}, "holds", "void"},
		{"control denied", func(f map[string]any) { f["replies/controller-copy.txt"] = denied(relayPods, "x") }, "holds", "void"},
		{"marker admitted", func(f map[string]any) { f["marker.txt"] = `{"kind": "Pod"}` }, "void", "holds"},
		{"policy unbound", func(f map[string]any) { f["bindings.json"] = admissionv1.ValidatingAdmissionPolicyBindingList{} }, "void", "holds"},
		{"relay-1 not Ready", func(f map[string]any) { f["relay-1.json"] = corev1.Pod{} }, "void", "holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := admissionFiles(k05Requests)
			tc.change(files)
			obs, err := K05(writeFiles(t, files))
			if err != nil {
				t.Fatalf("K05() = %v", err)
			}
			for i, want := range []runjson.JudgmentResult{tc.precondition, tc.rejects} {
				if obs[i].Result != want {
					t.Errorf("%s: got %s %q, want %s", obs[i].Kind, obs[i].Result, obs[i].Reasons, want)
				}
			}
		})
	}
}

// A run without a reply has nothing to judge, which voids it.
func TestK05MissingReply(t *testing.T) {
	files := admissionFiles(k05Requests)
	delete(files, "replies/image-update.txt")
	if _, err := K05(writeFiles(t, files)); err == nil {
		t.Errorf("K05() with no reply of image-update = nil, want an error")
	}
}
