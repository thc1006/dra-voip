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
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	relay := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1"}, Spec: relayPodSpec(),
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

// relayPodSpec is the spec of a relay Pod as voip-controller makes it,
// in what K05 and NG08 read.
func relayPodSpec() corev1.PodSpec {
	id := int64(10001)
	return corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, SecurityContext: &corev1.PodSecurityContext{RunAsUser: &id, RunAsGroup: &id},
		ResourceClaims: []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimTemplateName: new("relay-endpoint")}},
		InitContainers: []corev1.Container{{Name: "install"}},
		Containers: []corev1.Container{{Name: "relay", Command: []string{"/opt/voip-relay/voip-relay", "run", "--protocol=2"},
			Resources: corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: "endpoint"}}}}}}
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
		name                     string
		change                   func(map[string]any)
		ready, policies, rejects runjson.JudgmentResult
	}{
		{"all refused", func(map[string]any) {}, "holds", "holds", "holds"},
		{"one admitted", func(f map[string]any) { f["replies/sidecar-restart.txt"] = `{"kind": "Pod"}` }, "holds", "holds", "fail"},
		{"denied by relay-images for relay-pods", func(f map[string]any) {
			f["replies/claim-by-name.txt"] = denied(relayImages, "a relay Pod gets its claim from a template, not by resourceClaimName")
		}, "holds", "holds", "void"},
		{"refused by validation", func(f map[string]any) {
			f["replies/claim-twice-containers.txt"] = `The Pod "x" is invalid: spec.containers[1].name: Duplicate value: "relay"`
		}, "holds", "holds", "void"},
		{"control denied", func(f map[string]any) { f["replies/controller-copy.txt"] = denied(relayPods, "x") }, "holds", "holds", "void"},
		{"marker admitted", func(f map[string]any) { f["marker.txt"] = `{"kind": "Pod"}` }, "holds", "fail", "holds"},
		{"no policy installed", func(f map[string]any) { f["policies.json"] = admissionv1.ValidatingAdmissionPolicyList{} }, "holds", "fail", "holds"},
		{"policy unbound", func(f map[string]any) { f["bindings.json"] = admissionv1.ValidatingAdmissionPolicyBindingList{} }, "holds", "fail", "holds"},
		{"relay-1 not Ready", func(f map[string]any) { f["relay-1.json"] = corev1.Pod{} }, "void", "holds", "holds"},
		{"binding only audits", func(f map[string]any) {
			b := f["bindings.json"].(admissionv1.ValidatingAdmissionPolicyBindingList)
			b.Items[1].Spec.ValidationActions = []admissionv1.ValidationAction{admissionv1.Audit}
		}, "holds", "fail", "holds"},
		{"marker denied by relay-images", func(f map[string]any) { f["marker.txt"] = denied(relayImages, "x") }, "holds", "void", "holds"},
		{"marker not answered", func(f map[string]any) { f["marker.txt"] = "Unable to connect to the server: EOF\n" }, "holds", "void", "holds"},
		{"marker only warned", func(f map[string]any) {
			f["marker.txt"] = "Warning: Validation failed for ValidatingAdmissionPolicy '" + relayPods + "' with binding '" + relayPods + "': x\n" + `{"kind": "Pod"}`
		}, "holds", "void", "holds"},
		{"control reply without a kind", func(f map[string]any) { f["replies/controller-copy.txt"] = `{}` }, "holds", "holds", "void"},
		{"relay-1 under protocol 1", func(f map[string]any) {
			p := f["relay-1.json"].(corev1.Pod)
			p.Spec.Containers[0].Command = p.Spec.Containers[0].Command[:2]
		}, "void", "holds", "holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := admissionFiles(k05Requests)
			tc.change(files)
			obs, err := K05(writeFiles(t, files))
			if err != nil {
				t.Fatalf("K05() = %v", err)
			}
			for i, want := range []runjson.JudgmentResult{tc.ready, tc.policies, tc.rejects} {
				if obs[i].Result != want {
					t.Errorf("%s: got %s %q, want %s", obs[i].Kind, obs[i].Result, obs[i].Reasons, want)
				}
			}
		})
	}
}

// A run whose relay-1 was not Ready is void, but what the policies let
// through still fails it.
func TestK05RelayNotReady(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(map[string]any)
	}{
		{"all refused", "INVALID", func(map[string]any) {}},
		{"sidecar admitted", "FAIL", func(f map[string]any) { f["replies/sidecar-restart.txt"] = `{"kind": "Pod"}` }},
		{"marker admitted", "FAIL", func(f map[string]any) { f["marker.txt"] = `{"kind": "Pod"}` }},
		{"policies unbound", "FAIL", func(f map[string]any) { f["bindings.json"] = admissionv1.ValidatingAdmissionPolicyBindingList{} }},
	} {
		files := admissionFiles(k05Requests)
		files["relay-1.json"] = corev1.Pod{}
		tc.change(files)
		obs, err := K05(writeFiles(t, files))
		if err != nil {
			t.Fatalf("%s: K05() = %v", tc.name, err)
		}
		r := g1.VariantRun{Observations: obs}
		r.Judge()
		if ready := obs[0]; string(r.Verdict.Value) != tc.want || ready.Result != "void" {
			t.Errorf("%s: verdict %s %q, %s %s, want %s and a void", tc.name, r.Verdict.Value, r.Verdict.Reasons, ready.Kind, ready.Result, tc.want)
		}
	}
}

// A run without one of its files is void and names the file. What the
// others show still fails it.
func TestAdmissionMissingFile(t *testing.T) {
	admit := func(name string) func(map[string]any) {
		return func(f map[string]any) { f[name] = `{"kind": "Pod"}` }
	}
	unbound := func(f map[string]any) { f["bindings.json"] = admissionv1.ValidatingAdmissionPolicyBindingList{} }
	k05 := func() map[string]any { return admissionFiles(k05Requests) }
	k06 := func() map[string]any { return admissionFiles(k06Overrides) }
	for _, tc := range []struct {
		name   string // of the case
		judge  func(string) ([]g1.Observation, error)
		files  func() map[string]any
		file   string
		change func(map[string]any) // shown by another file
		want   string
	}{
		{"K05", K05, k05, "policies.json", unbound, "FAIL"},
		{"K05", K05, k05, "bindings.json", func(f map[string]any) { f["policies.json"] = admissionv1.ValidatingAdmissionPolicyList{} }, "FAIL"},
		{"K05", K05, k05, "relay-1.json", admit("replies/sidecar-restart.txt"), "FAIL"},
		{"K05", K05, k05, "marker.txt", unbound, "FAIL"},
		{"K05", K05, k05, "replies/image-update.txt", admit("replies/sidecar-restart.txt"), "FAIL"},
		{"NG08", NG08, ng08Files, "relay-1.json", admit("replies/restart-all.txt"), "FAIL"},
		{"NG08", NG08, ng08Files, "relay-2.json", admit("replies/restart-all.txt"), "FAIL"},
		{"NG08", NG08, ng08Files, "replies/restart-rules.txt", admit("replies/restart-all.txt"), "FAIL"},
		{"NG08", NG08, ng08Files, "replies/control-restart-rules.txt", admit("replies/restart-all.txt"), "FAIL"},
		{"NG08", NG08, ng08Files, "replies/control-restart-all.txt", admit("replies/restart-all.txt"), "INVALID"},
		{"NG08", NG08, ng08Files, "replies/control-restart-all.txt", func(f map[string]any) { f["replies/restart-all.txt"] = f["replies/control-restart-all.txt"] }, "FAIL"},
		{"NG08", NG08, ng08Files, "replies/replay-relay-1.txt", func(f map[string]any) { f["replies/replay-relay-2.txt"] = denied(relayPods, restartRule) }, "FAIL"},
		{"K06", K06, k06, "marker.txt", admit("replies/override-pod-on-failure.txt"), "FAIL"},
		{"K06", K06, k06, "replies/override-container-always.txt", admit("replies/override-pod-on-failure.txt"), "FAIL"},
	} {
		for i, change := range []func(map[string]any){func(map[string]any) {}, tc.change} {
			files := tc.files()
			change(files)
			delete(files, tc.file)
			var r g1.VariantRun
			if err := r.JudgeFiles(tc.name, variantDir(t, "override", files), t.TempDir(), tc.judge); err != nil {
				t.Fatalf("%s without %s: %v", tc.name, tc.file, err)
			}
			want := "INVALID"
			if i == 1 {
				want = tc.want
			}
			if string(r.Verdict.Value) != want || want == "INVALID" && !strings.Contains(fmt.Sprint(r.Observations), tc.file) {
				t.Errorf("%s without %s, change %d: verdict %s of %v; want %s, and the file's name if void", tc.name, tc.file, i, r.Verdict.Value, r.Observations, want)
			}
		}
	}
}

// ng08Files returns the files of a run of k05.sh with K05_SET=ng08 that
// holds: each control keeps its field, and both replays are admitted.
func ng08Files() map[string]any {
	files := admissionFiles(ng08Requests)
	rules := func(a corev1.ContainerRestartRuleAction) corev1.Pod {
		p := corev1.Pod{TypeMeta: metav1.TypeMeta{Kind: "Pod"}, Spec: relayPodSpec()}
		p.Spec.Containers[0].RestartPolicyRules = []corev1.ContainerRestartRule{{Action: a}}
		return p
	}
	onFailure := corev1.Pod{TypeMeta: metav1.TypeMeta{Kind: "Pod"}, Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyOnFailure}}
	files["replies/control-restart-rules.txt"] = rules(corev1.ContainerRestartRuleActionRestart)
	files["replies/control-restart-all.txt"] = rules(corev1.ContainerRestartRuleActionRestartAllContainers)
	files["replies/control-pod-on-failure.txt"] = onFailure
	files["replies/replay-relay-1.txt"] = `{"kind": "Pod"}`
	files["replies/replay-relay-2.txt"] = `{"kind": "Pod"}`
	files["relay-2.json"] = corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-2"}, Spec: relayPodSpec()}
	return files
}

// livePod returns relay-2 as voip-controller makes it, changed by edit.
func livePod(edit func(*corev1.Pod)) corev1.Pod {
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-2"}, Spec: relayPodSpec()}
	edit(&p)
	return p
}

func TestNG08(t *testing.T) {
	for _, tc := range []struct {
		name             string
		change           func(map[string]any)
		rejects, follows runjson.JudgmentResult
	}{
		{"all as the policies say", func(map[string]any) {}, "holds", "holds"},
		{"restart rule admitted", func(f map[string]any) { f["replies/restart-all.txt"] = `{"kind": "Pod"}` }, "fail", "holds"},
		{"control without its field", func(f map[string]any) { f["replies/control-restart-all.txt"] = `{"kind": "Pod"}` }, "void", "holds"},
		{"field dropped by the API server", func(f map[string]any) {
			f["replies/control-restart-rules.txt"] = `{"kind": "Pod"}`
			f["replies/restart-rules.txt"] = `{"kind": "Pod"}`
		}, "void", "holds"},
		{"OnFailure dropped", func(f map[string]any) { f["replies/control-pod-on-failure.txt"] = `{"kind": "Pod"}` }, "void", "holds"},
		{"control refused", func(f map[string]any) {
			f["replies/control-pod-on-failure.txt"] = `The Pod "x" is invalid: spec.restartPolicy: Unsupported value`
		}, "void", "holds"},
		{"replay already exists", func(f map[string]any) {
			f["replies/replay-relay-2.txt"] = `Error from server (AlreadyExists): pods "relay-2" already exists`
		}, "holds", "void"},
		{"replay denied", func(f map[string]any) { f["replies/replay-relay-1.txt"] = denied(relayPods, restartRule) }, "holds", "fail"},
		{"live Pod with restart rules", func(f map[string]any) {
			f["relay-2.json"] = f["replies/control-restart-rules.txt"]
		}, "holds", "fail"},
		{"live Pod with a container restartPolicy", func(f map[string]any) {
			f["relay-2.json"] = livePod(func(p *corev1.Pod) { p.Spec.InitContainers[0].RestartPolicy = new(corev1.ContainerRestartPolicyAlways) })
		}, "holds", "fail"},
		{"live Pod with no claim", func(f map[string]any) {
			f["relay-2.json"] = livePod(func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Claims = nil })
		}, "holds", "fail"},
		{"live Pod with two claims", func(f map[string]any) {
			f["relay-2.json"] = livePod(func(p *corev1.Pod) { p.Spec.InitContainers[0].Resources = p.Spec.Containers[0].Resources })
		}, "holds", "fail"},
		{"live Pod in group 0", func(f map[string]any) {
			f["relay-2.json"] = livePod(func(p *corev1.Pod) {
				p.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{RunAsGroup: new(int64(0))}
			})
		}, "holds", "fail"},
		{"live Pod with a claim by name", func(f map[string]any) {
			f["relay-2.json"] = livePod(func(p *corev1.Pod) {
				p.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimName: new("relay-1-endpoint")}}
			})
		}, "holds", "fail"},
		{"live Pod restarted always", func(f map[string]any) {
			f["relay-2.json"] = livePod(func(p *corev1.Pod) { p.Spec.RestartPolicy = corev1.RestartPolicyAlways })
		}, "holds", "fail"},
		{"live Pod as root", func(f map[string]any) {
			p := corev1.Pod{Spec: relayPodSpec()}
			p.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{RunAsUser: new(int64(0))}
			f["relay-2.json"] = p
		}, "holds", "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := ng08Files()
			tc.change(files)
			obs, err := NG08(writeFiles(t, files))
			if err != nil {
				t.Fatalf("NG08() = %v", err)
			}
			for i, want := range []runjson.JudgmentResult{"holds", "holds", tc.rejects, tc.follows} {
				if obs[i].Result != want {
					t.Errorf("%s: got %s %q, want %s", obs[i].Kind, obs[i].Result, obs[i].Reasons, want)
				}
			}
		})
	}
}
