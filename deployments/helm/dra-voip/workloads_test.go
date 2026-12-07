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
	"cmp"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestDaemonSet(t *testing.T) {
	var ds appsv1.DaemonSet
	if ns := get(t, mustRender(t, "--set", "witness.source=none"), "DaemonSet", "dra-voip-node", &ds); ns != namespace {
		t.Errorf("DaemonSet in %q, want %s", ns, namespace)
	}
	// At most one dra-voip-node per node, also during an upgrade.
	u := ds.Spec.UpdateStrategy
	if u.Type != appsv1.RollingUpdateDaemonSetStrategyType || u.RollingUpdate == nil || u.RollingUpdate.MaxSurge == nil ||
		*u.RollingUpdate.MaxSurge != intstr.FromInt32(0) || u.RollingUpdate.MaxUnavailable == nil ||
		*u.RollingUpdate.MaxUnavailable != intstr.FromInt32(1) {
		t.Errorf("update strategy %+v, want RollingUpdate with maxSurge 0 and maxUnavailable 1", u)
	}
	p := ds.Spec.Template.Spec
	if !p.HostNetwork || !p.HostPID || p.PriorityClassName != "system-node-critical" || p.ServiceAccountName != "dra-voip-node" {
		t.Errorf("hostNetwork %v, hostPID %v, priorityClassName %q, serviceAccountName %q, want true, true, system-node-critical, dra-voip-node",
			p.HostNetwork, p.HostPID, p.PriorityClassName, p.ServiceAccountName)
	}
	if len(p.Containers) != 1 || len(p.InitContainers) != 0 {
		t.Fatalf("%d containers and %d init containers, want one container", len(p.Containers), len(p.InitContainers))
	}
	c := p.Containers[0]
	// runAsUser is explicit and not the relays' 10001 in dra-voip-system.
	if s := c.SecurityContext; s == nil || s.Privileged == nil || !*s.Privileged || s.RunAsUser == nil || *s.RunAsUser != 0 {
		t.Errorf("securityContext %+v, want privileged with runAsUser 0", s)
	}
	if c.Image != nodeImage || !slices.Equal(c.Args, []string{"--witness-source=none"}) {
		t.Errorf("image %s, args %q, want %s, [--witness-source=none]", c.Image, c.Args, nodeImage)
	}
	if len(c.Env) != 1 || c.Env[0].Name != "NODE_NAME" || c.Env[0].ValueFrom == nil || c.Env[0].ValueFrom.FieldRef == nil ||
		c.Env[0].ValueFrom.FieldRef.FieldPath != "spec.nodeName" {
		t.Errorf("env %+v, want NODE_NAME from spec.nodeName", c.Env)
	}
	r := c.Resources
	if r.Requests.Cpu().IsZero() || r.Requests.Memory().IsZero() || r.Limits.Cpu().IsZero() || r.Limits.Memory().IsZero() {
		t.Errorf("resources %+v, want CPU and memory requests and limits", r)
	}
	// 9440 is endpoint.NodeReadyzPort, which planners keep free on every node.
	readyz := corev1.HTTPGetAction{Host: "127.0.0.1", Port: intstr.FromInt32(9440), Path: "/readyz"}
	if r := c.ReadinessProbe; r == nil || !reflect.DeepEqual(r.HTTPGet, &readyz) || r.PeriodSeconds != 5 || r.TimeoutSeconds != 2 ||
		r.FailureThreshold != 3 {
		t.Errorf("readinessProbe %+v, want GET http://127.0.0.1:9440/readyz every 5 s, 2 s timeout, 3 failures", c.ReadinessProbe)
	}
	if c.LivenessProbe != nil || c.StartupProbe != nil {
		t.Errorf("liveness probe %+v, startup probe %+v, want none", c.LivenessProbe, c.StartupProbe)
	}
	hostPaths := map[string]*corev1.HostPathVolumeSource{}
	for _, v := range p.Volumes {
		hostPaths[v.Name] = cmp.Or(v.HostPath, &corev1.HostPathVolumeSource{})
	}
	mounts := map[string]*corev1.HostPathVolumeSource{}
	for _, m := range c.VolumeMounts {
		mounts[m.MountPath] = cmp.Or(hostPaths[m.Name], &corev1.HostPathVolumeSource{})
	}
	// product_uuid is read as /proc/1/root/sys/class/dmi/id/product_uuid
	// through hostPID, never from a mount: kind replaces the node's copy.
	want := []string{"/run/dra-voip", "/var/lib/dra-voip", "/var/lib/kubelet/plugins/dra.voip", "/var/lib/kubelet/plugins_registry", "/var/run/cdi"}
	if got := slices.Sorted(maps.Keys(mounts)); !slices.Equal(got, want) || len(p.Volumes) != len(want) {
		t.Errorf("mounts %v of %d volumes, want %v", got, len(p.Volumes), want)
	}
	// Only the kubelet's registration directory must exist already.
	for mount, host := range mounts {
		typ := corev1.HostPathDirectoryOrCreate
		if mount == "/var/lib/kubelet/plugins_registry" {
			typ = corev1.HostPathDirectory
		}
		if host.Path != mount || strings.HasPrefix(host.Path, "/sys") || host.Type == nil || *host.Type != typ {
			t.Errorf("%s mounts host path %q of type %v, want the same path of type %s", mount, host.Path, host.Type, typ)
		}
	}
}

func TestWitnessSourceDefault(t *testing.T) {
	var ds appsv1.DaemonSet
	get(t, mustRender(t), "DaemonSet", "dra-voip-node", &ds)
	if args := ds.Spec.Template.Spec.Containers[0].Args; !slices.Equal(args, []string{"--witness-source=kamailio"}) {
		t.Errorf("dra-voip-node args %q, want [--witness-source=kamailio]", args)
	}
}
