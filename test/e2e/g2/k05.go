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
	setup, err := readSetup("k05", dir)
	if err != nil {
		return nil, err
	}
	requests, err := replies(dir, k05Requests)
	if err != nil {
		return nil, err
	}
	return append(setup, g1.RejectsAs("k05-admission-rejects", requests)), nil
}

// readSetup judges what the requests of case c's run in dir rest on:
// c-relay-ready as relayReady does and c-policies as policiesDeny does.
func readSetup(c, dir string) ([]g1.Observation, error) {
	var policies admissionv1.ValidatingAdmissionPolicyList
	var bindings admissionv1.ValidatingAdmissionPolicyBindingList
	var relay corev1.Pod
	for name, v := range map[string]any{"policies.json": &policies, "bindings.json": &bindings, "relay-1.json": &relay} {
		if err := ReadJSON(dir, name, v); err != nil {
			return nil, err
		}
	}
	marker, err := os.ReadFile(filepath.Join(dir, "marker.txt"))
	if err != nil {
		return nil, err
	}
	return []g1.Observation{relayReady(c+"-relay-ready", relay), policiesDeny(c+"-policies", policies.Items, bindings.Items, string(marker))}, nil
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
		out[i].Reply, out[i].Allowed = string(b), admitted(string(b))
	}
	return out, nil
}

// admitted reports whether reply is an object, not an error.
func admitted(reply string) bool {
	var obj struct{ Kind string }
	return json.Unmarshal([]byte(reply), &obj) == nil && obj.Kind != ""
}

// podAdmitted reports whether reply is the Pod sent, not a Status or an
// error.
func podAdmitted(reply string) bool {
	var obj struct{ Kind string }
	return json.Unmarshal([]byte(reply), &obj) == nil && obj.Kind == "Pod"
}

// relayReady judges kind, such as k05-relay-ready: relay-1, which the
// requests copy, was Ready under protocol 2. It only voids.
func relayReady(kind string, relay corev1.Pod) g1.Observation {
	var voids []string
	ready := podReady(relay)
	i := slices.IndexFunc(relay.Spec.Containers, func(c corev1.Container) bool { return c.Name == "relay" })
	if !ready || i < 0 || !slices.Contains(relay.Spec.Containers[i].Command, "--protocol=2") {
		voids = append(voids, fmt.Sprintf("relay-1 is not Ready under protocol 2 (Ready %v)", ready))
	}
	return g1.NewObservation(kind, nil, voids)
}

// policiesDeny judges kind, such as k05-policies: the chart installed each
// relay Pod policy with a Deny binding, and relay-pods denied the marker,
// as markerDenied judges.
func policiesDeny(kind string, policies []admissionv1.ValidatingAdmissionPolicy, bindings []admissionv1.ValidatingAdmissionPolicyBinding, marker string) g1.Observation {
	var fails, voids []string
	for _, p := range []string{relayPods, relayImages} {
		if !slices.ContainsFunc(policies, func(v admissionv1.ValidatingAdmissionPolicy) bool { return v.Name == p }) ||
			!slices.ContainsFunc(bindings, func(b admissionv1.ValidatingAdmissionPolicyBinding) bool {
				return b.Spec.PolicyName == p && slices.Contains(b.Spec.ValidationActions, admissionv1.Deny)
			}) {
			fails = append(fails, fmt.Sprintf("%s is not installed with a Deny binding", p))
		}
	}
	f, v := markerDenied("the marker", marker)
	return g1.NewObservation(kind, append(fails, f...), append(voids, v...))
}

// markerDenied judges reply, the last one to the marker name, which the
// driver sends for up to 60 s or until relay-pods denies it: a marker
// admitted fails, and one refused by something else voids.
func markerDenied(name, reply string) (fails, voids []string) {
	switch {
	case podAdmitted(reply):
		fails = append(fails, fmt.Sprintf("%s did not deny %s within 60 s", relayPods, name))
	case !strings.Contains(reply, "ValidatingAdmissionPolicy '"+relayPods+"'") || !strings.Contains(reply, "denied request: "):
		voids = append(voids, fmt.Sprintf("%s was not denied by %s: %s", name, relayPods, reply))
	}
	return fails, voids
}

const restartRule = "a relay Pod has restartPolicy Never, and no container restartPolicy"

// ng08Requests are NG08's restart requests in voip-ns1. The driver sends
// each again as control-NAME to a namespace where no relay policy is
// bound.
var ng08Requests = []g1.Request{
	{Name: "restart-rules", Policy: relayPods, Message: restartRule},
	{Name: "restart-all", Policy: relayPods, Message: restartRule},
	{Name: "pod-on-failure", Policy: relayPods, Message: restartRule},
}

// NG08 judges the run of test/e2e/g2/k05.sh with K05_SET=ng08 in dir. A
// control counts as admitted only if its reply keeps the field it tests;
// otherwise the API server dropped the field before admission, so the
// request it controls is not judged and the control voids the judgment.
func NG08(dir string) ([]g1.Observation, error) {
	setup, err := readSetup("ng08", dir)
	if err != nil {
		return nil, err
	}
	sent, err := replies(dir, ng08Requests)
	if err != nil {
		return nil, err
	}
	var requests []g1.Request
	for i, r := range sent {
		c, err := replies(dir, []g1.Request{{Name: "control-" + r.Name, Control: true}})
		if err != nil {
			return nil, err
		}
		var p corev1.Pod
		c[0].Allowed = c[0].Allowed && json.Unmarshal([]byte(c[0].Reply), &p) == nil && kept(ng08Requests[i].Name, p)
		if c[0].Allowed {
			requests = append(requests, r)
		}
		requests = append(requests, c[0])
	}
	replays, err := replies(dir, []g1.Request{{Name: "replay-relay-1"}, {Name: "replay-relay-2"}})
	if err != nil {
		return nil, err
	}
	pods := make([]corev1.Pod, 2)
	for i, name := range []string{"relay-1.json", "relay-2.json"} {
		if err := ReadJSON(dir, name, &pods[i]); err != nil {
			return nil, err
		}
	}
	return append(setup, g1.RejectsAs("ng08-admission-rejects", requests), followed(replays, pods)), nil
}

// kept reports whether p, the reply to NG08's request name, keeps the
// restart field that request sets.
func kept(name string, p corev1.Pod) bool {
	if name == "pod-on-failure" {
		return p.Spec.RestartPolicy == corev1.RestartPolicyOnFailure
	}
	action := corev1.ContainerRestartRuleActionRestart
	if name == "restart-all" {
		action = corev1.ContainerRestartRuleActionRestartAllContainers
	}
	return slices.ContainsFunc(p.Spec.Containers, func(c corev1.Container) bool {
		return slices.ContainsFunc(c.RestartPolicyRules, func(r corev1.ContainerRestartRule) bool { return r.Action == action })
	})
}

// followed judges ng08-created-pods-follow: each replay of a running
// relay Pod is admitted, and each of pods has restartPolicy Never, no
// container restart policy or rules, one container with a claim, claims
// only from a template, and runs as user and group 10001. A replay
// denied by a policy fails it; one refused otherwise voids it.
func followed(replays []g1.Request, pods []corev1.Pod) g1.Observation {
	var fails, voids []string
	for _, r := range replays {
		switch {
		case r.Allowed:
		case strings.Contains(r.Reply, "ValidatingAdmissionPolicy '"):
			fails = append(fails, fmt.Sprintf("a relay policy denied %s: %s", r.Name, r.Reply))
		default:
			voids = append(voids, fmt.Sprintf("%s was refused, not by a policy: %s", r.Name, r.Reply))
		}
	}
	for _, p := range pods {
		containers := slices.Concat(p.Spec.Containers, p.Spec.InitContainers)
		claims := 0
		for _, c := range containers {
			if len(c.Resources.Claims) > 0 {
				claims++
			}
			if c.RestartPolicy != nil || len(c.RestartPolicyRules) > 0 {
				fails = append(fails, fmt.Sprintf("%s: container %s has a restart policy or rules", p.Name, c.Name))
			}
			if user, group := runAs(p, c); user != 10001 || group != 10001 {
				fails = append(fails, fmt.Sprintf("%s: container %s runs as %d:%d", p.Name, c.Name, user, group))
			}
		}
		if p.Spec.RestartPolicy != corev1.RestartPolicyNever || claims != 1 ||
			slices.ContainsFunc(p.Spec.ResourceClaims, func(r corev1.PodResourceClaim) bool { return r.ResourceClaimTemplateName == nil }) {
			fails = append(fails, fmt.Sprintf("%s: restartPolicy %q, %d containers with a claim, claims %v", p.Name, p.Spec.RestartPolicy, claims, p.Spec.ResourceClaims))
		}
	}
	return g1.NewObservation("ng08-created-pods-follow", fails, voids)
}

// runAs returns the user and group container c of p runs as, -1 for one
// that neither sets.
func runAs(p corev1.Pod, c corev1.Container) (user, group int64) {
	user, group = -1, -1
	contexts := []*corev1.SecurityContext{c.SecurityContext}
	if sc := p.Spec.SecurityContext; sc != nil {
		contexts = slices.Insert(contexts, 0, &corev1.SecurityContext{RunAsUser: sc.RunAsUser, RunAsGroup: sc.RunAsGroup})
	}
	for _, sc := range contexts {
		if sc != nil && sc.RunAsUser != nil {
			user = *sc.RunAsUser
		}
		if sc != nil && sc.RunAsGroup != nil {
			group = *sc.RunAsGroup
		}
	}
	return user, group
}
