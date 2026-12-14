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
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// The chart's g2.cfg is the one the Kamailio tests run.
func TestKamailioCfg(t *testing.T) {
	b, err := os.ReadFile("files/g2.cfg")
	if err != nil || !bytes.Equal(b, kamailio.G2) {
		t.Errorf("files/g2.cfg differs from config/kamailio/g2.cfg (%v): cp config/kamailio/g2.cfg deployments/helm/dra-voip/files/", err)
	}
	var cm corev1.ConfigMap
	objs := mustRender(t)
	if ns := get(t, objs, "ConfigMap", "kamailio-cfg", &cm); ns != "kamailio" || cm.Data["g2.cfg"]+"\n" != string(kamailio.G2) ||
		cm.Data["ua.list"] != "1 192.0.2.0 24 0\n" {
		t.Errorf("ConfigMap kamailio-cfg in %q with ua.list %q and g2.cfg equal %v", ns, cm.Data["ua.list"], cm.Data["g2.cfg"]+"\n" == string(kamailio.G2))
	}
}

func TestKamailioPod(t *testing.T) {
	var d appsv1.Deployment
	if ns := get(t, mustRender(t), "Deployment", "kamailio", &d); ns != "kamailio" {
		t.Errorf("Deployment in %q, want kamailio", ns)
	}
	if d.Spec.Replicas == nil || *d.Spec.Replicas != 1 || d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("replicas %v, strategy %+v, want 1 and Recreate", d.Spec.Replicas, d.Spec.Strategy)
	}
	p := d.Spec.Template.Spec
	if p.ServiceAccountName != "voip-kamailio-executor" || p.AutomountServiceAccountToken == nil || *p.AutomountServiceAccountToken ||
		!p.HostNetwork || p.NodeSelector["node-role.kubernetes.io/control-plane"] != "" || len(p.NodeSelector) != 1 {
		t.Errorf("serviceAccountName %q, automount %v, hostNetwork %v, nodeSelector %v; want the executor's, no automount, "+
			"the host network of a control plane node", p.ServiceAccountName, p.AutomountServiceAccountToken, p.HostNetwork, p.NodeSelector)
	}
	byName := map[string]corev1.Container{}
	var names []string
	for _, c := range append(slices.Clone(p.InitContainers), p.Containers...) {
		byName[c.Name], names = c, append(names, c.Name)
		// runAsUser is explicit and not the relays' 10001.
		if s := c.SecurityContext; s == nil || s.RunAsUser == nil || *s.RunAsUser != 0 {
			t.Errorf("container %s: securityContext %+v, want runAsUser 0", c.Name, s)
		}
	}
	if !slices.Equal(names, []string{"schema", "postgres", "kamailio", "executor"}) {
		t.Fatalf("containers %q, want schema, then postgres, kamailio and executor", names)
	}
	k, e := byName["kamailio"], byName["executor"]
	if !slices.Equal(k.Args, []string{"-f", "/cfg/g2.cfg", "-l", "udp:192.0.2.1:5060"}) || k.Image != "ghcr.io/kamailio/kamailio-ci:6.1.6@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4" {
		t.Errorf("kamailio: image %s, args %q", k.Image, k.Args)
	}
	want := []string{"--control-term=kamailio-0", "--ctl=/run/kamailio/kamailio_ctl", "--database=postgres://kamailio@127.0.0.1:5432/kamailio",
		"--dir=/var/lib/dra-voip-executor"}
	if e.Image != executorImage || !slices.Equal(e.Args, want) {
		t.Errorf("executor: image %s, args %q, want %s, %q", e.Image, e.Args, executorImage, want)
	}
	// The ctl socket's volume is Kamailio's and the executor's alone, and
	// only the executor has a token.
	mounts := map[string][]string{}
	for _, name := range names {
		for _, m := range byName[name].VolumeMounts {
			mounts[m.Name] = append(mounts[m.Name], name+":"+m.MountPath)
		}
	}
	if got := mounts["ctl"]; !slices.Equal(got, []string{"kamailio:/run/kamailio", "executor:/run/kamailio"}) {
		t.Errorf("ctl mounted at %q, want /run/kamailio in kamailio and executor", got)
	}
	if got := mounts["token"]; !slices.Equal(got, []string{"executor:/var/run/secrets/kubernetes.io/serviceaccount"}) {
		t.Errorf("token mounted at %q, want the executor's only", got)
	}
	for _, v := range p.Volumes {
		if v.Name == "state" && (v.HostPath == nil || v.HostPath.Path != "/var/lib/dra-voip-executor") {
			t.Errorf("volume state %+v, want the host's /var/lib/dra-voip-executor", v)
		}
	}
	if got := mounts["state"]; !slices.Equal(got, []string{"executor:/var/lib/dra-voip-executor"}) {
		t.Errorf("state mounted at %q, want the executor's only", got)
	}
}

func TestKamailioValues(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--set", "kamailio.listen=192.0.2.1"}, `kamailio.listen must be IPv4:port, not "192.0.2.1"`},
		{[]string{"--set", "kamailio.uaList="}, "kamailio.uaList: list the UAs' addresses"},
		{[]string{"--set", "images.executor="}, `images.executor must be NAME@sha256:<64 hex>, not ""`},
	} {
		if _, err := render(t, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("render %q: %v, want %q", c.args, err, c.want)
		}
	}
	// None of it with witness source none.
	for _, o := range mustRender(t, "--set", "witness.source=none", "--set", "kamailio.listen=", "--set", "images.executor=") {
		if o.namespace == "kamailio" {
			t.Errorf("with witness source none: %s %s/%s", o.kind, o.namespace, o.name)
		}
	}
}

// With witness source kamailio the chart creates the instance's ControlTerm
// at term 0, kept by helm, and voip-controller leads it.
func TestKamailioControlTerm(t *testing.T) {
	objs := mustRender(t)
	var ct v1alpha1.ControlTerm
	get(t, objs, "ControlTerm", "kamailio-0", &ct)
	if ct.Spec.Term != 0 || ct.Annotations["helm.sh/resource-policy"] != "keep" {
		t.Errorf("ControlTerm spec %+v, annotations %v; want term 0, kept", ct.Spec, ct.Annotations)
	}
	var d appsv1.Deployment
	get(t, objs, "Deployment", "voip-controller", &d)
	if args := d.Spec.Template.Spec.Containers[0].Args; !slices.Contains(args, "--control-term=kamailio-0") {
		t.Errorf("voip-controller args %q, want --control-term=kamailio-0", args)
	}
	for _, o := range mustRender(t, "--set", "witness.source=none") {
		if o.kind == "ControlTerm" {
			t.Errorf("with witness source none: ControlTerm %s", o.name)
		}
	}
}
