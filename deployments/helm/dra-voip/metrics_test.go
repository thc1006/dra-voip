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

package chart

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// By default no metrics listener and no Service is rendered.
func TestMetricsOff(t *testing.T) {
	objs := mustRender(t)
	for _, o := range objs {
		if o.kind == "Service" {
			t.Errorf("Service %s rendered without a metrics port", o.name)
		}
	}
	var ds appsv1.DaemonSet
	var d appsv1.Deployment
	get(t, objs, "DaemonSet", "dra-voip-node", &ds)
	get(t, objs, "Deployment", "voip-controller", &d)
	for _, c := range []corev1.Container{ds.Spec.Template.Spec.Containers[0], d.Spec.Template.Spec.Containers[0], executor(t, objs)} {
		if metricsPort(c) != nil || slices.ContainsFunc(c.Args, func(a string) bool { return strings.HasPrefix(a, "--metrics-address") }) {
			t.Errorf("container %s: ports %+v, args %q; want no metrics listener", c.Name, c.Ports, c.Args)
		}
	}
}

// executor returns the Kamailio executor's container.
func executor(t *testing.T, objs []object) corev1.Container {
	t.Helper()
	var k appsv1.Deployment
	get(t, objs, "Deployment", "kamailio", &k)
	cs := k.Spec.Template.Spec.Containers
	i := slices.IndexFunc(cs, func(c corev1.Container) bool { return c.Name == "executor" })
	if i < 0 {
		t.Fatalf("no executor in %+v", cs)
	}
	return cs[i]
}

// With their ports set, dra-voip-node and the Kamailio executor listen on
// their Node's address and voip-controller on its Pod's IP, each behind a
// Service of the port.
func TestMetricsOn(t *testing.T) {
	objs := mustRender(t, "--set", "node.metricsPort=9400", "--set", "controller.metricsPort=8080", "--set", "kamailio.metricsPort=9500")
	var ds appsv1.DaemonSet
	get(t, objs, "DaemonSet", "dra-voip-node", &ds)
	n := ds.Spec.Template.Spec.Containers[0]
	if !slices.Contains(n.Args, "--metrics-address=$(HOST_IP):9400") || !fieldEnv(n, "HOST_IP", "status.hostIP") {
		t.Errorf("node args %q, env %+v; want --metrics-address=$(HOST_IP):9400 with HOST_IP from status.hostIP", n.Args, n.Env)
	}
	var d appsv1.Deployment
	get(t, objs, "Deployment", "voip-controller", &d)
	c := d.Spec.Template.Spec.Containers[0]
	if !slices.Contains(c.Args, "--metrics-address=$(POD_IP):8080") || !fieldEnv(c, "POD_IP", "status.podIP") {
		t.Errorf("controller args %q, env %+v; want --metrics-address=$(POD_IP):8080 with POD_IP from status.podIP", c.Args, c.Env)
	}
	e := executor(t, objs)
	if !slices.Contains(e.Args, "--metrics-address=$(HOST_IP):9500") || !fieldEnv(e, "HOST_IP", "status.hostIP") {
		t.Errorf("executor args %q, env %+v; want --metrics-address=$(HOST_IP):9500 with HOST_IP from status.hostIP", e.Args, e.Env)
	}
	for _, s := range []struct {
		name, ns, app string
		container     corev1.Container
		port          int32
		headless      bool
	}{
		{name: "dra-voip-node-metrics", ns: namespace, app: "dra-voip-node", container: n, port: 9400, headless: true},
		{name: "voip-controller-metrics", ns: namespace, app: "voip-controller", container: c, port: 8080},
		{name: "voip-kamailio-executor-metrics", ns: "kamailio", app: "kamailio", container: e, port: 9500},
	} {
		if p := metricsPort(s.container); p == nil || p.ContainerPort != s.port {
			t.Errorf("%s: container ports %+v, want metrics %d among them", s.name, s.container.Ports, s.port)
		}
		var svc corev1.Service
		if ns := get(t, objs, "Service", s.name, &svc); ns != s.ns {
			t.Errorf("%s in %q, want %s", s.name, ns, s.ns)
		}
		p := svc.Spec.Ports
		if svc.Spec.Selector["app.kubernetes.io/name"] != s.app || len(svc.Spec.Selector) != 1 || (svc.Spec.ClusterIP == "None") != s.headless ||
			len(p) != 1 || p[0].Port != s.port || p[0].TargetPort != intstr.FromString("metrics") {
			t.Errorf("%s: spec %+v, want port %d to metrics of %s, headless %t", s.name, svc.Spec, s.port, s.app, s.headless)
		}
	}
	// The executor runs only with the witness source kamailio.
	for _, o := range mustRender(t, "--set", "witness.source=none", "--set", "kamailio.metricsPort=9500") {
		if o.name == "voip-kamailio-executor-metrics" {
			t.Errorf("with witness source none: %s %s", o.kind, o.name)
		}
	}
}

// With controller.metricsPort set, the NetworkPolicy voip-controller-metrics
// admits to voip-controller only controller.metricsFrom, on the metrics
// port; none by default. metricsFrom without the port is refused.
func TestControllerMetricsPolicy(t *testing.T) {
	for _, o := range mustRender(t, "--set", "node.metricsPort=9400") {
		if o.kind == "NetworkPolicy" {
			t.Errorf("NetworkPolicy %s rendered without controller.metricsPort", o.name)
		}
	}
	from := `[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"monitoring"}}}]`
	for _, c := range []struct {
		name string
		args []string
		from []networkingv1.NetworkPolicyPeer
	}{
		{name: "default", args: []string{"--set", "controller.metricsPort=8080"}},
		{name: "metricsFrom", args: []string{"--set", "controller.metricsPort=8080", "--set-json", "controller.metricsFrom=" + from},
			from: []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "monitoring"}}}}},
	} {
		var np networkingv1.NetworkPolicy
		if ns := get(t, mustRender(t, c.args...), "NetworkPolicy", "voip-controller-metrics", &np); ns != namespace {
			t.Errorf("%s: NetworkPolicy in %q, want %s", c.name, ns, namespace)
		}
		var want []networkingv1.NetworkPolicyIngressRule
		if c.from != nil {
			metrics, tcp := intstr.FromString("metrics"), corev1.ProtocolTCP
			want = []networkingv1.NetworkPolicyIngressRule{{From: c.from, Ports: []networkingv1.NetworkPolicyPort{{Port: &metrics, Protocol: &tcp}}}}
		}
		s := np.Spec
		if s.PodSelector.MatchLabels["app.kubernetes.io/name"] != "voip-controller" || len(s.PodSelector.MatchLabels) != 1 ||
			!slices.Equal(s.PolicyTypes, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}) || !reflect.DeepEqual(s.Ingress, want) {
			t.Errorf("%s: spec %+v, want Ingress of voip-controller from %+v on metrics only", c.name, s, c.from)
		}
	}
	if _, err := render(t, "--set-json", "controller.metricsFrom="+from); err == nil || !strings.Contains(err.Error(), "controller.metricsFrom needs controller.metricsPort") {
		t.Errorf("metricsFrom without metricsPort: %v, want it refused", err)
	}
}

// dra-voip-node and the executor would both listen on the address of
// Kamailio's node.
func TestMetricsPortsDiffer(t *testing.T) {
	_, err := render(t, "--set", "node.metricsPort=9400", "--set", "kamailio.metricsPort=9400")
	if err == nil || !strings.Contains(err.Error(), "kamailio.metricsPort must differ from node.metricsPort") {
		t.Errorf("both 9400: %v, want it refused", err)
	}
	e := executor(t, mustRender(t, "--set", "kamailio.metricsPort=9400"))
	if !slices.Contains(e.Args, "--metrics-address=$(HOST_IP):9400") {
		t.Errorf("executor args %q with node.metricsPort 0, want --metrics-address=$(HOST_IP):9400", e.Args)
	}
}

// A release from before kamailio.metricsPort, upgraded with
// --reuse-values, has no such key and gets no listener.
func TestMetricsPortMissing(t *testing.T) {
	objs := mustRender(t, "--set", "kamailio.metricsPort=null")
	if e := executor(t, objs); len(e.Ports) != 0 {
		t.Errorf("executor ports %+v, want none", e.Ports)
	}
}

// metricsPort returns c's port named metrics, or nil.
func metricsPort(c corev1.Container) *corev1.ContainerPort {
	if i := slices.IndexFunc(c.Ports, func(p corev1.ContainerPort) bool { return p.Name == "metrics" }); i >= 0 {
		return &c.Ports[i]
	}
	return nil
}

// fieldEnv reports whether c has the variable name from the downward API's path.
func fieldEnv(c corev1.Container, name, path string) bool {
	return slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool {
		return e.Name == name && e.ValueFrom != nil && e.ValueFrom.FieldRef != nil && e.ValueFrom.FieldRef.FieldPath == path
	})
}

// A metrics port is a number from 1 to 65535, or 0 for none.
func TestMetricsPortChecked(t *testing.T) {
	for _, v := range []string{"node.metricsPort=65536", "controller.metricsPort=-1", "node.metricsPort=x", "controller.metricsPort=080", "kamailio.metricsPort=70000"} {
		if _, err := render(t, "--set-string", v); err == nil || !strings.Contains(err.Error(), "metricsPort must be a port or 0") {
			t.Errorf("%s: %v, want it refused", v, err)
		}
	}
	// 8081 is voip-controller's health port.
	if _, err := render(t, "--set", "controller.metricsPort=8081"); err == nil || !strings.Contains(err.Error(), "must not be 8081") {
		t.Errorf("controller.metricsPort=8081: %v, want it refused", err)
	}
}
