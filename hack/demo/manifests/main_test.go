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

package main

import (
	"bytes"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const (
	worker, worker2   = "dravoip-g1-demo-worker", "dravoip-g1-demo-worker2"
	machine, machine2 = "6f1c2a4e-9b3d-4e8a-a1f0-2c5d7e9b0a13", "0d3e5b7a-2c4f-4a6b-9e8d-1f3a5c7e9b20"
)

var args = []string{"-node", worker + "," + worker2, "-ip", "10.89.0.3,10.89.0.4", "-machine-uuid", machine + "," + machine2,
	"-relay-image", "localhost/voip-relay@sha256:" + strings.Repeat("a", 64), "-rtpengine-image", "localhost/rtpengine@sha256:" + strings.Repeat("b", 64)}

func TestManifests(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if rc := cli(args, &stdout, &stderr); rc != 0 {
		t.Fatalf("exit %d, stderr %q", rc, stderr.String())
	}
	docs := strings.Split(strings.TrimPrefix(stdout.String(), "---\n"), "---\n")
	if len(docs) != 5 {
		t.Fatalf("%d documents", len(docs))
	}
	var eo, eo2 v1alpha1.EndpointOwnership
	var tmpl, tmpl2 resourcev1.ResourceClaimTemplate
	var pod corev1.Pod
	for i, o := range []any{&eo, &eo2, &tmpl, &tmpl2, &pod} {
		if err := yaml.UnmarshalStrict([]byte(docs[i]), o); err != nil {
			t.Fatalf("document %d: %v", i, err)
		}
	}

	e := eo.Spec.Blocks[0]
	b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: eo.Spec.Realm, LocalIP: eo.Spec.LocalIP, AdvertisedIP: e.AdvertisedIP,
		MediaFirst: e.MediaFirst, MediaLast: e.MediaLast, KamailioSetID: int64(e.KamailioSetID), Authority: e.Authority,
		GateIngress:  endpoint.RawListener{Transport: e.GateIngress.Transport, BindIP: e.GateIngress.BindIP, Port: int64(e.GateIngress.Port)},
		RelayBackend: endpoint.RawListener{Transport: e.RelayBackend.Transport, BindIP: e.RelayBackend.BindIP, Port: int64(e.RelayBackend.Port)}})
	if err != nil || e.Name != endpoint.DeviceName(b) || eo.Name != "demo.10.89.0.3" || e.GateIngress.Port != 25001 || e.RelayBackend.BindIP != "127.0.0.1" {
		t.Errorf("record %+v, %v", eo, err)
	}
	if o := eo.Spec.Owners; len(o) != 1 || o[0].NodeName != worker || o[0].MachineUUID != machine || o[0].Incarnation != 1 || o[0].Reason != "enroll" {
		t.Errorf("owners %+v", o)
	}
	if o := eo2.Spec.Owners; eo2.Name != "demo.10.89.0.4" || len(o) != 1 || o[0].NodeName != worker2 || o[0].MachineUUID != machine2 {
		t.Errorf("second record %s, owners %+v", eo2.Name, o)
	}
	if tmpl2.Namespace != "voip-ns2" || tmpl2.Name != tmpl.Name || !reflect.DeepEqual(tmpl2.Spec, tmpl.Spec) {
		t.Errorf("second template %+v", tmpl2)
	}

	if r := tmpl.Spec.Spec.Devices.Requests; tmpl.Name != "relay-endpoint" || tmpl.Namespace != "voip-ns1" || len(r) != 1 ||
		r[0].Exactly == nil || r[0].Exactly.DeviceClassName != "dra.voip" || r[0].Name != pod.Spec.ResourceClaims[0].Name {
		t.Errorf("template %+v", tmpl)
	}

	s := pod.Spec
	relay, install := s.Containers[0], s.InitContainers[0]
	switch {
	case pod.Namespace != "voip-ns1" || !s.HostNetwork || s.RestartPolicy != corev1.RestartPolicyNever:
		t.Errorf("pod %+v", s)
	// Only the scheduler allocates the claim, so the Pod goes through it.
	case s.NodeName != "" || s.SchedulerName != "" || !maps.Equal(s.NodeSelector, map[string]string{"kubernetes.io/hostname": worker}):
		t.Errorf("pod placed by nodeName %q, schedulerName %q, nodeSelector %v; want only nodeSelector kubernetes.io/hostname=%s",
			s.NodeName, s.SchedulerName, s.NodeSelector, worker)
	case *s.SecurityContext.RunAsUser != 10001 || *s.SecurityContext.RunAsGroup != 10001:
		t.Errorf("pod security %+v", s.SecurityContext)
	case *s.ResourceClaims[0].ResourceClaimTemplateName != "relay-endpoint" || relay.Resources.Claims[0].Name != s.ResourceClaims[0].Name:
		t.Errorf("claims %+v and %+v", s.ResourceClaims, relay.Resources.Claims)
	case install.Image != args[7] || !slices.Equal(install.Command, []string{"voip-relay", "install", "/opt/voip-relay/voip-relay"}):
		t.Errorf("init container %+v", install)
	case relay.Image != args[9] || !slices.Equal(relay.Command, []string{"/opt/voip-relay/voip-relay", "run", "--demo-media"}) ||
		!slices.Equal(relay.ReadinessProbe.Exec.Command, []string{"/opt/voip-relay/voip-relay", "probe"}):
		t.Errorf("relay container %+v", relay)
	}
}

func TestManifestsUsage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		rc   int
	}{
		{nil, 2},
		{args[:8], 2},
		{append(slices.Clone(args), "extra"), 2},
		{append(slices.Clone(args[:2]), append([]string{"-ip", "10.89.0.3"}, args[4:]...)...), 2},
		{append(slices.Clone(args[:2]), append([]string{"-ip", "10.89.0.3,127.0.0.1"}, args[4:]...)...), 1},
	} {
		var stdout, stderr bytes.Buffer
		if rc := cli(tc.args, &stdout, &stderr); rc != tc.rc || stdout.Len() != 0 {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", tc.args, rc, stdout.String(), stderr.String())
		}
	}
}
