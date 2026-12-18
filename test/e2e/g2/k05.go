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
	"slices"
	"strings"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

const (
	relayPods   = "relay-pods.dra.voip"
	relayImages = "relay-images.dra.voip"
)

// k05Requests are the requests of test/e2e/g2/k05.sh, each with the
// policy and message that should deny it.
var k05Requests = []g1.Request{
	{Name: "claim-twice-containers", Policy: relayPods, Message: "exactly one container of a relay Pod, init containers included, uses a claim"},
	{Name: "claim-by-name", Policy: relayPods, Message: "a relay Pod gets its claim from a template, not by resourceClaimName"},
	{Name: "sidecar-restart", Policy: relayPods, Message: "a relay Pod has restartPolicy Never, and no container restartPolicy"},
	{Name: "sidecar-command", Policy: relayImages, Message: "every container of a relay Pod runs an image, command, args and readiness probe that relayContainers lists"},
	{Name: "image-update", Policy: relayImages, Message: "the images of a relay Pod do not change"},
	{Name: "controller-copy", Control: true},
}

// K05 judges the run of test/e2e/g2/k05.sh in dir.
func K05(dir string) ([]g1.Observation, error) {
	var policies admissionv1.ValidatingAdmissionPolicyList
	var bindings admissionv1.ValidatingAdmissionPolicyBindingList
	var relay corev1.Pod
	for name, v := range map[string]any{"policies.json": &policies, "bindings.json": &bindings, "relay-1.json": &relay} {
		if err := readJSON(dir, name, v); err != nil {
			return nil, err
		}
	}
	marker, err := os.ReadFile(filepath.Join(dir, "marker.txt"))
	if err != nil {
		return nil, err
	}
	requests, err := replies(dir, k05Requests)
	if err != nil {
		return nil, err
	}
	return []g1.Observation{
		g1.NewObservation("k05-precondition", nil, admissionSetup(policies.Items, bindings.Items, string(marker), relay)),
		g1.RejectsAs("k05-admission-rejects", requests),
	}, nil
}

// replies returns requests with the replies that dir's replies/NAME.txt
// hold. A reply that is an object was admitted.
func replies(dir string, requests []g1.Request) ([]g1.Request, error) {
	out := slices.Clone(requests)
	for i, r := range out {
		b, err := os.ReadFile(filepath.Join(dir, "replies", r.Name+".txt"))
		if err != nil {
			return nil, err
		}
		var obj struct{ Kind string }
		out[i].Reply, out[i].Allowed = string(b), json.Unmarshal(b, &obj) == nil && obj.Kind != ""
	}
	return out, nil
}

// admissionSetup returns why the relay Pod policies did not hold as the
// chart installs them while the requests were sent: each policy bound
// with Deny, the marker denied by relay-pods, and relay-1 Ready under
// protocol 2.
func admissionSetup(policies []admissionv1.ValidatingAdmissionPolicy, bindings []admissionv1.ValidatingAdmissionPolicyBinding, marker string, relay corev1.Pod) []string {
	var voids []string
	for _, p := range []string{relayPods, relayImages} {
		if !slices.ContainsFunc(policies, func(v admissionv1.ValidatingAdmissionPolicy) bool { return v.Name == p }) ||
			!slices.ContainsFunc(bindings, func(b admissionv1.ValidatingAdmissionPolicyBinding) bool {
				return b.Spec.PolicyName == p && slices.Contains(b.Spec.ValidationActions, admissionv1.Deny)
			}) {
			voids = append(voids, fmt.Sprintf("%s is not installed with a Deny binding", p))
		}
	}
	if !strings.Contains(marker, "ValidatingAdmissionPolicy '"+relayPods+"'") || !strings.Contains(marker, "denied request: ") {
		voids = append(voids, "the marker was not denied by "+relayPods+": "+marker)
	}
	ready := slices.ContainsFunc(relay.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
	i := slices.IndexFunc(relay.Spec.Containers, func(c corev1.Container) bool { return c.Name == "relay" })
	if !ready || i < 0 || !slices.Contains(relay.Spec.Containers[i].Command, "--protocol=2") {
		voids = append(voids, fmt.Sprintf("relay-1 is not Ready under protocol 2 (Ready %v)", ready))
	}
	return voids
}
