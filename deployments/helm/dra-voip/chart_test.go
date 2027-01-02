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

// Package chart tests the Helm chart by rendering it with helm template.
package chart

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/deployments/helm/dra-voip/helmtest"
)

const (
	namespace       = "dra-voip-system"
	nodeImage       = "localhost/dra-voip/dra-voip-node@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	controllerImage = "localhost/dra-voip/voip-controller@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	relayImage      = "localhost/dra-voip/voip-relay@sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	rtpengineImage  = "localhost/dra-voip/rtpengine@sha256:ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	executorImage   = "localhost/dra-voip/voip-kamailio-executor@sha256:0011223344556677001122334455667700112233445566770011223344556677"
	relayContainers = `[{"image": "` + relayImage + `", "command": ["voip-relay", "install", "/opt/voip-relay/voip-relay"], "init": true}]`
)

// object is one rendered object and the helm binary that rendered it.
type object struct {
	kind, name, namespace string
	raw                   []byte
	helm                  string
}

var docSep = regexp.MustCompile(`(?m)^---\s*$`)

// render runs helm template of helmtest.Version; see renderWith.
func render(t *testing.T, args ...string) ([]object, error) {
	t.Helper()
	return renderWith(t, helmtest.Version, args...)
}

// renderWith runs helm template of version on the chart with args after
// the defaults, so a later --namespace or --kube-version wins. It returns
// helm's output on failure.
func renderWith(t *testing.T, version string, args ...string) ([]object, error) {
	t.Helper()
	helm := helmtest.Bin(t, filepath.Join("..", "..", "..", "_output", "helm"), version)
	args = append([]string{"template", "dra-voip", ".", "--namespace", namespace, "--kube-version", "v1.38.0",
		"--set", "images.node=" + nodeImage, "--set", "images.controller=" + controllerImage, "--set", "images.executor=" + executorImage,
		"--set", "kamailio.listen=192.0.2.1:5060", "--set", "kamailio.uaList=1 192.0.2.0 24 0", "--set-json", `managedNamespaces=["relay-a"]`,
		"--set-json", "relayContainers=" + relayContainers}, args...)
	var stderr bytes.Buffer
	cmd := exec.CommandContext(t.Context(), helm, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, stderr.Bytes())
	}
	var objs []object
	for _, doc := range docSep.Split(string(out), -1) {
		var m struct {
			Kind     string
			Metadata struct{ Name, Namespace string }
		}
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatalf("%v in\n%s", err, doc)
		}
		if m.Kind != "" {
			objs = append(objs, object{m.Kind, m.Metadata.Name, m.Metadata.Namespace, []byte(doc), helm})
		}
	}
	return objs, nil
}

func mustRender(t *testing.T, args ...string) []object {
	t.Helper()
	objs, err := render(t, args...)
	if err != nil {
		t.Fatal(err)
	}
	return objs
}

// get decodes the one object of kind and name into out and returns its
// namespace.
func get(t *testing.T, objs []object, kind, name string, out any) string {
	t.Helper()
	var found []object
	for _, o := range objs {
		if o.kind == kind && o.name == name {
			found = append(found, o)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d of %s %s rendered, want 1", len(found), kind, name)
	}
	decode(t, found[0], out)
	return found[0].namespace
}

// decode decodes o into out, rejecting unknown fields.
func decode(t *testing.T, o object, out any) {
	t.Helper()
	if err := yaml.UnmarshalStrict(o.raw, out); err != nil {
		t.Fatalf("%s %s/%s: %v", o.kind, o.namespace, o.name, err)
	}
}

func TestServiceAccounts(t *testing.T) {
	objs := mustRender(t)
	for name, want := range map[string]string{"dra-voip-node": namespace, "voip-controller": namespace, "voip-kamailio-executor": "kamailio"} {
		var sa corev1.ServiceAccount
		if ns := get(t, objs, "ServiceAccount", name, &sa); ns != want {
			t.Errorf("ServiceAccount %s in %q, want %s", name, ns, want)
		}
	}
	// Without Kamailio there is no executor.
	for _, o := range mustRender(t, "--set", "witness.source=none") {
		if strings.Contains(o.name, "voip-kamailio-executor") {
			t.Errorf("with witness source none: %s %s", o.kind, o.name)
		}
	}
}

func TestInstallGuards(t *testing.T) {
	images := []string{"--set", "relay.image=" + relayImage, "--set", "relay.rtpengineImage=" + rtpengineImage}
	relays := slices.Concat(images, []string{"--set", "relay.protocol=1"})
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--namespace", "default"}, "install dra-voip into namespace dra-voip-system, not default"},
		{[]string{"--kube-version", "v1.36.8"}, "chart requires kubeVersion"},
		{[]string{"--set", "images.node=localhost/dra-voip/dra-voip-node:dev"}, `images.node must be NAME@sha256:<64 hex>, not "localhost/dra-voip/dra-voip-node:dev"`},
		{[]string{"--set", "witness.source=Kamailio"}, `witness.source must be kamailio or none, not "Kamailio"`},
		{[]string{"--set", "kamailio.namespace=Kamailio"}, `kamailio.namespace: "Kamailio" is not a namespace name`},
		{[]string{"--set", "kamailio.namespace=dra-voip-system"}, "kamailio.namespace: dra-voip-system is the release's or a relay namespace"},
		{[]string{"--set", "managedNamespaces={kamailio}"}, "kamailio.namespace: kamailio is the release's or a relay namespace"},
		{[]string{"--set", "adminGroup=ops'"}, `adminGroup must be a group name without quotes or backslashes, not "ops'"`},
		{[]string{"--set-json", "relayContainers=[]"}, "relayContainers: list what the relay Pods' containers may run, or set relay.image"},
		{[]string{"--set", "relay.image=" + relayImage, "--set", "relay.protocol=1"}, `relayContainers: image must be NAME@sha256:<64 hex>, not ""`},
		{[]string{"--set-json", `relayContainers=[{"image": "r:dev", "command": ["r"]}]`}, `relayContainers: image must be NAME@sha256:<64 hex>, not "r:dev"`},
		{[]string{"--set-json", `relayContainers=[{"image": "` + nodeImage + `"}]`}, "relayContainers: " + nodeImage + " has no command"},
		{[]string{"--set-json", `relayContainers=[{"image": "` + nodeImage + `", "command": ["r"], "init": "false"}]`},
			"relayContainers: init of " + nodeImage + ` must be true or false, not the string "false"`},
		{images, "relay.image needs relay.protocol: 2 for relays that carry calls' media, or 1 for relays that carry none, or the demo's with relay.demoMedia"},
		{[]string{"--set", "relay.protocol=2"}, "relay.protocol 2 needs relay.image: without it voip-controller creates no relays"},
		{append(relays, "--set", "relay.protocol=3"), `relay.protocol must be 1 or 2, not "3"`},
		{append(relays, "--set", "relay.protocol=2", "--set", "relay.demoMedia=true"), "relay.protocol 2 sends ConfirmStart, which relay.demoMedia skips"},
		{append(relays, "--set-string", "relay.demoMedia=false"), `relay.demoMedia must be true or false, not the string "false"`},
		{append(relays, "--set", "relay.startDeadlineSeconds=5m"), `relay.startDeadlineSeconds must be a whole number from 0 to 999999999, not "5m"`},
		{append(relays, "--set-json", "relay.startDeadlineSeconds=1.5"), `relay.startDeadlineSeconds must be a whole number from 0 to 999999999, not "1.5"`},
		{append(relays, "--set", "relay.maxStarts=-1"), `relay.maxStarts must be a whole number from 0 to 999999999, not "-1"`},
		{append(relays, "--set-json", `relay.tolerationSeconds="5m"`), `relay.tolerationSeconds must be a whole number from 0 to 999999999, not "5m"`},
		{append(relays, "--set-json", `relay.tolerationSeconds=-1`), `relay.tolerationSeconds must be a whole number from 0 to 999999999, not "-1"`},
		{append(relays, "--set-json", `relay.tolerationSeconds=1.5`), `relay.tolerationSeconds must be a whole number from 0 to 999999999, not "1.5"`},
		{append(relays, "--set", "relay.tolerations.key=media"), `relay.tolerations must be a list, not {"key":"media"}`},
		{append(relays, "--set", "relay.tolerations={media}"), `relay.tolerations: "media" is not a toleration`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media","operator":"exists"}]`), `relay.tolerations: a toleration cannot have operator: "exists"`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media"},{"key":"media","effect":"Noschedule"}]`), `relay.tolerations: a toleration cannot have effect: "Noschedule"`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media","value":true}]`), `relay.tolerations: a toleration cannot have value: true`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media","tolerationSeconds":"60"}]`), `relay.tolerations: a toleration cannot have tolerationSeconds: "60"`},
		{append(relays, "--set-json", `relay.tolerations=[{"taint":"media"}]`), `relay.tolerations: a toleration cannot have taint: "media"`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media","operator":"Exists","value":"x"}]`), `relay.tolerations: {"key":"media","operator":"Exists","value":"x"} has operator Exists, which takes no value`},
		{append(relays, "--set-json", `relay.tolerations=[{"value":"x"}]`), `relay.tolerations: {"value":"x"} has no key, which needs operator Exists`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media","tolerationSeconds":0}]`), `relay.tolerations: {"key":"media","tolerationSeconds":0} has tolerationSeconds, which needs effect NoExecute`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media","effect":"NoSchedule","tolerationSeconds":60}]`), "has tolerationSeconds, which needs effect NoExecute"},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"bad key","operator":"Exists"}]`), `relay.tolerations: a taint cannot have the key "bad key"`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media","value":"bad value"}]`), `relay.tolerations: a taint cannot have the value "bad value"`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media","operator":"Gt","value":"5.0"}]`), `relay.tolerations: operator Gt needs a whole number, not "5.0"`},
		{append(relays, "--set-json", `relay.tolerations=[{"key":"media","operator":"Lt"}]`), `relay.tolerations: operator Lt needs a whole number, not ""`},
		{append(relays, "--set", "relay.resources=1"), "relay.resources takes only requests and limits, not 1"},
		{append(relays, "--set", "relay.resources.request.cpu=1"), `relay.resources takes only requests and limits, not {"request":{"cpu":1},"requests":`},
		{append(relays, "--set", "relay.resources.limits=1"), "relay.resources.limits must name resources, not 1"},
		{append(relays, "--set", "relay.resources.requests.mem=1Gi"), "relay.resources.requests: a container has no resource mem, only such as cpu and memory"},
		{append(relays, "--set", "relay.resources.requests.swap=1Gi"), "relay.resources.requests: a container has no resource swap, only such as cpu and memory"},
		{append(relays, "--set-json", `relay.resources.limits={"hugepages-foo":"2Mi"}`), "relay.resources.limits: a container has no resource hugepages-foo"},
		{append(relays, "--set-json", `relay.resources.limits={"hugepages-2/nic":1}`), "relay.resources.limits: a container has no resource hugepages-2/nic"},
		{append(relays, "--set-json", `relay.resources.limits={"a/b/c":1}`), "relay.resources.limits: a container has no resource a/b/c"},
		{append(relays, "--set-json", `relay.resources.limits={"requests.example.com/nic":1}`), "relay.resources.limits: a container has no resource requests.example.com/nic"},
		{append(relays, "--set", "relay.resources.requests.memory=128MB"), `relay.resources.requests.memory must be a quantity such as 500m or 128Mi, not "128MB"`},
		{append(relays, "--set", "relay.resources.requests.cpu=-1"), `relay.resources.requests.cpu must be a quantity such as 500m or 128Mi, not "-1"`},
		{append(relays, "--set", "relay.resources.limits.cpu=50m,relay.resources.limits.memory=64Mi"), "relay.resources: requests.cpu 100m is above limits.cpu 50m"},
		{append(relays, "--set", "relay.resources.limits.memory=134217727"), "relay.resources: requests.memory 128Mi is above limits.memory 134217727"},
		{append(relays, "--set-json", `relay.resources.limits={"example.com/nic":"500m"}`), `relay.resources.limits.example.com/nic must be a whole number, not "500m"`},
		{append(relays, "--set-json", `relay.resources.requests={"example.com/nic":1}`), "relay.resources: requests.example.com/nic 1 needs a limit equal to it"},
		{append(relays, "--set-json", `relay.resources={"requests":{"example.com/nic":1},"limits":{"example.com/nic":2}}`), "relay.resources: requests.example.com/nic 1 needs a limit equal to it"},
		{append(relays, "--set-json", `relay.resources={"requests":{"hugepages-2Mi":"2Mi"},"limits":{"hugepages-2Mi":"4Mi"}}`), "relay.resources: requests.hugepages-2Mi 2Mi needs a limit equal to it"},
		{[]string{"--set-string", "node.addressPartitions=false"}, `node.addressPartitions must be true or false, not the string "false"`},
		{append(relays, "--set", "relay.protocol=2", "--set", "witness.source=none"), "relay.protocol 2 needs witness.source kamailio"},
		{append(relays, "--set", "relay.protocol=2", "--set", "relay.terminationGracePeriodSeconds=59"),
			`relay.terminationGracePeriodSeconds must be a number of seconds from 60 to 999999, not "59"`},
		{[]string{"--set", "node.updateStrategy.maxSurge=1", "--set", "node.updateStrategy.maxUnavailable=0"},
			`node.updateStrategy.maxSurge must be 0, not "1", without node.handover`},
		{[]string{"--set", "node.updateStrategy.maxSurge=10%", "--set", "node.handover=true"}, "node.updateStrategy.maxUnavailable must be 0 with maxSurge 10%"},
		{[]string{"--set", "node.handover=true", "--set", "node.metricsPort=9100"}, "node.metricsPort must be 0 with node.handover"},
		{[]string{"--set-string", "node.handover=false"}, `node.handover must be true or false, not "false"`},
		{[]string{"--set", "node.updateStrategy.maxSurge=0", "--set", "node.updateStrategy.maxUnavailable=0"},
			"node.updateStrategy.maxUnavailable must be above 0 with maxSurge 0: set node.updateStrategy.maxSurge=0 and node.updateStrategy.maxUnavailable=1"},
	} {
		if _, err := render(t, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("render %q: %v, want %q", c.args, err, c.want)
		}
	}
	// Limits equal to the default requests, written another way, and those of other resources.
	mustRender(t, append(relays, "--set-json", `relay.resources.limits={"cpu":"+100m","memory":"0.125Gi","ephemeral-storage":"1Gi","swap":"1Gi","hugepages-2Mi":"4Mi","example.com/nic":1,"requests.kubernetes.io/nic":1}`,
		"--set-json", `relay.tolerations=[{"operator":"Exists"},{"key":"media","operator":"Equal","value":"true","effect":"NoExecute","tolerationSeconds":1000000}]`)...)
	// The limits of huge pages and devices equal their requests; those of kubernetes.io names need not.
	mustRender(t, append(relays, "--set-json", `relay.resources={"requests":{"hugepages-2Mi":"4Mi","example.com/nic":1,"example.kubernetes.io/nic":"500m"},"limits":{"hugepages-2Mi":"4096Ki","example.com/nic":"1000m"}}`)...)
	// A key's name and a value may have 63 characters, these too.
	name := "A_B." + strings.Repeat("c", 58) + "D"
	mustRender(t, append(relays, "--set-json", `relay.tolerations=[{"key":"example.com/media","operator":"Gt","value":"-5"},{"key":"example.com/`+name+`","value":"`+name+`"}]`)...)
	// A null is a field that is not set.
	mustRender(t, append(relays, "--set-json", `relay.tolerations=[{"key":"media","operator":null,"value":null,"effect":null,"tolerationSeconds":null}]`)...)
	if _, err := render(t, "--kube-version", "v1.37.0"); err != nil {
		t.Errorf("render for Kubernetes v1.37.0: %v", err)
	}
	if b, _ := os.ReadFile("Chart.yaml"); !bytes.Contains(b, []byte(`kubeVersion: ">= 1.37.0-0"`)) {
		t.Errorf(`Chart.yaml needs kubeVersion ">= 1.37.0-0": on a cluster Helm checks the full version, as v1.37.0-gke.100`)
	}
}

// make apply-crds is the CRD upgrade step, with its own field manager.
func TestApplyCRDsTarget(t *testing.T) {
	out, err := exec.Command("make", "--no-print-directory", "-n", "-C", "../../..", "apply-crds", "KUBECTL=kubectl").Output()
	want := "kubectl apply --server-side --force-conflicts --field-manager=dra-voip-crds -f deployments/helm/dra-voip/crds/\n"
	if err != nil || string(out) != want {
		t.Errorf("make -n apply-crds: %q, %v, want %q", out, err, want)
	}
}

// The CRDs are in crds/, which helm installs once and never upgrades or
// deletes; no template may render one.
func TestCRDsOnlyInCrdsDir(t *testing.T) {
	for _, o := range mustRender(t) {
		if o.kind == "CustomResourceDefinition" {
			t.Errorf("templates render CRD %s", o.name)
		}
	}
	files, err := filepath.Glob("crds/*")
	if err != nil {
		t.Fatal(err)
	}
	var plurals []string
	for _, f := range files {
		plural, _ := strings.CutSuffix(filepath.Base(f), ".yaml")
		plurals = append(plurals, plural)
	}
	if want := []string{"addresspartitions", "blockquarantines", "controlterms", "endpointownerships", "holderreleases", "relaydrains", "relayepochs", "relays", "setauthorities"}; !slices.Equal(plurals, want) {
		t.Fatalf("crds/ holds %q, want %q", plurals, want)
	}
	for i, f := range files {
		plural := plurals[i]
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var crd struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Group, Scope string
				Names        struct{ Plural string }
				Versions     []struct{ Name string }
			}
		}
		if err := yaml.Unmarshal(b, &crd); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		s := crd.Spec
		// A Relay asks for a Pod in its own namespace.
		scope := "Cluster"
		if plural == "relays" {
			scope = "Namespaced"
		}
		if crd.Kind != "CustomResourceDefinition" || crd.Metadata.Name != plural+".dra.voip" || s.Group != "dra.voip" ||
			s.Scope != scope || s.Names.Plural != plural || len(s.Versions) != 1 || s.Versions[0].Name != "v1alpha1" {
			t.Errorf("%s: %+v, want a %s dra.voip CRD %s with only v1alpha1", f, crd, scope, plural)
		}
	}
}

// Helm 3 and 4 render the chart to the same objects.
func TestHelm3RendersTheSame(t *testing.T) {
	// managedNamespaces, so that every template renders something.
	args := []string{"--set", "managedNamespaces={relay-a}"}
	byVersion := map[string]map[string]map[string]any{}
	for _, v := range []string{helmtest.Version, helmtest.Version3} {
		objs, err := renderWith(t, v, args...)
		if err != nil {
			t.Fatal(err)
		}
		byVersion[v] = map[string]map[string]any{}
		for _, o := range objs {
			if !strings.HasSuffix(o.helm, filepath.Join(v, "helm")) {
				t.Fatalf("%s %s rendered by %s, want helm %s", o.kind, o.name, o.helm, v)
			}
			var m map[string]any
			if err := yaml.Unmarshal(o.raw, &m); err != nil {
				t.Fatal(err)
			}
			byVersion[v][o.kind+" "+o.namespace+"/"+o.name] = m
		}
	}
	if got, want := byVersion[helmtest.Version3], byVersion[helmtest.Version]; !reflect.DeepEqual(got, want) {
		t.Errorf("helm %s renders\n%v\nhelm %s renders\n%v", helmtest.Version3, got, helmtest.Version, want)
	}
}
