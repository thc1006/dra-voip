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

package controller

import (
	"path"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/relay"
)

// readyDir holds voip-relay's ready socket.
var readyDir = path.Dir(relay.ReadySocket)

var images = RelayPod{RelayImage: "relay@sha256:01", RTPengineImage: "rtpengine@sha256:02"}

func TestRelayPod(t *testing.T) {
	demo := images
	demo.DemoMedia = true
	for _, tc := range []struct {
		p     RelayPod
		nodes []string
		run   []string
	}{
		{images, nil, []string{relayBin, "run"}},
		{demo, []string{"worker", "worker2"}, []string{relayBin, "run", "--demo-media"}},
	} {
		pod := tc.p.pod("voip-ns1", "relay-1", tc.nodes, "u1/7")
		s := pod.Spec
		relay, install := s.Containers[0], s.InitContainers[0]
		switch {
		case pod.Name != "relay-1" || pod.Namespace != "voip-ns1" || pod.Annotations[admittedByAnnotation] != "u1/7":
			t.Errorf("%v: metadata %+v", tc.run, pod.ObjectMeta)
		// The scheduler allocates the claim, so neither nodeName nor a
		// schedulerName of its own.
		case s.NodeName != "" || s.SchedulerName != "" || !s.HostNetwork || s.RestartPolicy != corev1.RestartPolicyNever:
			t.Errorf("%v: spec %+v", tc.run, s)
		case *s.SecurityContext.RunAsUser != 10001 || *s.SecurityContext.RunAsGroup != 10001:
			t.Errorf("%v: security %+v", tc.run, s.SecurityContext)
		case *s.ResourceClaims[0].ResourceClaimTemplateName != templateName || relay.Resources.Claims[0].Name != s.ResourceClaims[0].Name:
			t.Errorf("%v: claims %+v and %+v", tc.run, s.ResourceClaims, relay.Resources.Claims)
		case install.Image != tc.p.RelayImage || !slices.Equal(install.Command, []string{"voip-relay", "install", relayBin}):
			t.Errorf("%v: init container %+v", tc.run, install)
		case relay.Image != tc.p.RTPengineImage || !slices.Equal(relay.Command, tc.run):
			t.Errorf("relay container %+v, want command %q", relay, tc.run)
		case relay.VolumeMounts[1].MountPath != readyDir:
			t.Errorf("%v: mounts %+v, want the run volume at %s", tc.run, relay.VolumeMounts, readyDir)
		case relay.ReadinessProbe.PeriodSeconds != 2:
			t.Errorf("%v: readiness probe %+v, want one every 2 s", tc.run, relay.ReadinessProbe)
		}
		if tc.nodes == nil && s.Affinity != nil {
			t.Errorf("%v: affinity %+v, want none", tc.run, s.Affinity)
		}
		if tc.nodes != nil {
			r := s.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0]
			if r.Key != corev1.LabelHostname || r.Operator != corev1.NodeSelectorOpIn || !slices.Equal(r.Values, tc.nodes) {
				t.Errorf("%v: node affinity %+v, want hostname in %q", tc.run, r, tc.nodes)
			}
		}
	}
}

func TestClaimTemplate(t *testing.T) {
	tmpl := claimTemplate("voip-ns1", "u1")
	r := tmpl.Spec.Spec.Devices.Requests
	if tmpl.Name != templateName || tmpl.Namespace != "voip-ns1" || tmpl.Annotations[ledgerUIDAnnotation] != "u1" || len(r) != 1 {
		t.Fatalf("template %+v", tmpl)
	}
	if e := r[0].Exactly; e == nil || e.DeviceClassName != "dra.voip" || len(e.Tolerations) > 0 || e.AdminAccess != nil || r[0].Name != requestName {
		t.Errorf("request %+v, want one device of dra.voip with no tolerations and no admin access", r[0])
	}
}
