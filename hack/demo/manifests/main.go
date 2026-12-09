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

// Command manifests prints the demo's EndpointOwnerships, one for each
// worker, the relay ResourceClaimTemplate of each relay namespace and three
// relay Pods, for kubectl apply: relay-1 on the first worker, relay-2 in
// voip-ns2 and relay-3 in voip-ns1, which the scheduler places. Each Pod
// has the label relay with its name. It is for the demo only and stands in
// for dra-voip-plan and voip-controller.
//
// Usage: manifests -node NODE,... -ip IP,... -machine-uuid UUID,... -relay-image IMAGE -rtpengine-image IMAGE
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/internal/relay"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// The demo's names and the block of each worker, the ports of the G0a relay.
const (
	namespace  = "voip-ns1"
	namespace2 = "voip-ns2"
	realm      = "demo"
	template   = "relay-endpoint"
	request    = "endpoint"
	relayBin   = "/opt/voip-relay/voip-relay"
)

func main() { os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr)) }

func cli(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("manifests", flag.ContinueOnError)
	fs.SetOutput(stderr)
	nodes := fs.String("node", "", "the workers that own a block each, comma-separated")
	ips := fs.String("ip", "", "the workers' IPv4 addresses on the kind network, in the same order")
	machines := fs.String("machine-uuid", "", "the workers' systemUUIDs, in the same order")
	relayImage := fs.String("relay-image", "", "voip-relay's image, NAME@sha256:...")
	rtpImage := fs.String("rtpengine-image", "", "the RTPengine image the relay runs in")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	node, ip, machine := strings.Split(*nodes, ","), strings.Split(*ips, ","), strings.Split(*machines, ",")
	if *nodes == "" || len(ip) != len(node) || len(machine) != len(node) || *relayImage == "" || *rtpImage == "" || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "usage: manifests -node NODE,... -ip IP,... -machine-uuid UUID,... -relay-image IMAGE -rtpengine-image IMAGE")
		return 2
	}
	var objs []any
	for i := range node {
		eo, err := ownership(node[i], ip[i], machine[i])
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "manifests: %v\n", err)
			return 1
		}
		objs = append(objs, eo)
	}
	objs = append(objs, claimTemplate(namespace), claimTemplate(namespace2), relayPod("relay-1", namespace, node[0], *relayImage, *rtpImage),
		relayPod("relay-2", namespace2, "", *relayImage, *rtpImage), relayPod("relay-3", namespace, "", *relayImage, *rtpImage))
	if err := write(stdout, objs...); err != nil {
		_, _ = fmt.Fprintf(stderr, "manifests: %v\n", err)
		return 1
	}
	return 0
}

// ownership is the record of ip with one block, owned by node.
func ownership(node, ip, machine string) (*v1alpha1.EndpointOwnership, error) {
	b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: realm, LocalIP: ip, AdvertisedIP: ip, MediaFirst: 20000, MediaLast: 20255,
		GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: ip, Port: 25001},
		RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001},
		KamailioSetID: 1, Authority: string(endpoint.AuthorityDRA)})
	if err != nil {
		return nil, err
	}
	listener := func(l endpoint.Listener) v1alpha1.ListenerSpec {
		return v1alpha1.ListenerSpec{Transport: l.Transport, BindIP: l.BindIP.String(), Port: int32(l.Port)}
	}
	return &v1alpha1.EndpointOwnership{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha1.SchemeGroupVersion.String(), Kind: "EndpointOwnership"},
		ObjectMeta: metav1.ObjectMeta{Name: realm + "." + ip, Finalizers: []string{plan.Finalizer}},
		Spec: v1alpha1.EndpointOwnershipSpec{Realm: realm, LocalIP: ip, IPFamily: "IPv4",
			Blocks: []v1alpha1.BlockEntry{{Name: endpoint.DeviceName(b), AdvertisedIP: ip, MediaFirst: int64(b.MediaFirst),
				MediaLast: int64(b.MediaLast), GateIngress: listener(b.GateIngress), RelayBackend: listener(b.RelayBackend),
				KamailioSetID: b.KamailioSetID, Authority: string(b.Authority)}},
			Owners: []v1alpha1.Owner{{MachineUUID: machine, NodeName: node, Incarnation: 1, Reason: "enroll",
				At: time.Now().UTC().Format(time.RFC3339Nano)}}},
	}, nil
}

// claimTemplate asks in ns for one device of the chart's DeviceClass,
// named after the driver.
func claimTemplate(ns string) *resourcev1.ResourceClaimTemplate {
	return &resourcev1.ResourceClaimTemplate{
		TypeMeta:   metav1.TypeMeta{APIVersion: "resource.k8s.io/v1", Kind: "ResourceClaimTemplate"},
		ObjectMeta: metav1.ObjectMeta{Name: template, Namespace: ns},
		Spec: resourcev1.ResourceClaimTemplateSpec{Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{
			Requests: []resourcev1.DeviceRequest{{Name: request, Exactly: &resourcev1.ExactDeviceRequest{DeviceClassName: endpoint.DriverName}}}}}},
	}
}

// relayPod is the relay name in ns, on node if it is not empty: the init
// container installs voip-relay into an emptyDir, and the RTPengine image
// runs it with the demo's media.
func relayPod(name, ns, node, relayImage, rtpImage string) *corev1.Pod {
	uid := int64(10001) // authority.RelayUID, which builds only on Linux

	bin := corev1.VolumeMount{Name: "voip-relay", MountPath: "/opt/voip-relay"}
	sc := &corev1.SecurityContext{AllowPrivilegeEscalation: new(false), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}}
	p := &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"relay": name}},
		Spec: corev1.PodSpec{
			HostNetwork: true, RestartPolicy: corev1.RestartPolicyNever,
			SecurityContext: &corev1.PodSecurityContext{RunAsUser: &uid, RunAsGroup: &uid, RunAsNonRoot: new(true),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			ResourceClaims: []corev1.PodResourceClaim{{Name: request, ResourceClaimTemplateName: new(template)}},
			Volumes: []corev1.Volume{{Name: "voip-relay", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "run", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			InitContainers: []corev1.Container{{Name: "install", Image: relayImage, Command: []string{"voip-relay", "install", relayBin},
				VolumeMounts: []corev1.VolumeMount{bin}, SecurityContext: sc}},
			Containers: []corev1.Container{{Name: "relay", Image: rtpImage, Command: []string{relayBin, "run", "--demo-media"},
				Resources:       corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: request}}},
				VolumeMounts:    []corev1.VolumeMount{bin, {Name: "run", MountPath: path.Dir(relay.ReadySocket)}},
				ReadinessProbe:  &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{relayBin, "probe"}}}},
				SecurityContext: sc}},
		},
	}
	if node != "" {
		// Not nodeName: only the scheduler allocates the claim.
		p.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": node}
	}
	return p
}

func write(w io.Writer, objs ...any) error {
	var errs []error
	for _, o := range objs {
		b, err := yaml.Marshal(o)
		if err == nil {
			_, err = fmt.Fprintf(w, "---\n%s", b)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
