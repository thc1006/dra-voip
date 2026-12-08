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
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

const (
	namespace       = "dra-voip-system"
	nodeImage       = "localhost/dra-voip/dra-voip-node@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	controllerImage = "localhost/dra-voip/voip-controller@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

// object is one rendered object and the helm binary that rendered it.
type object struct {
	kind, name, namespace string
	raw                   []byte
	helm                  string
}

var docSep = regexp.MustCompile(`(?m)^---\s*$`)

// The Helm releases of hack/fetch-helm.sh. Every test renders with
// helmVersion; TestHelm3RendersTheSame compares it with helm3Version.
const (
	helmVersion  = "v4.3.3"
	helm3Version = "v3.22.2"
)

var helmChecked sync.Map // binaries whose version helmBin has checked

// helmBin returns the pinned helm of version from DRAVOIP_HELM or
// _output/helm, never the one on PATH, and fails if it reports another
// version. Without it the test skips, or fails when CI is true.
func helmBin(t *testing.T, version string) string {
	t.Helper()
	dir := cmp.Or(os.Getenv("DRAVOIP_HELM"), filepath.Join("..", "..", "..", "_output", "helm"))
	bin := filepath.Join(dir, version, "helm")
	if _, err := os.Stat(bin); err != nil {
		msg := fmt.Sprintf("no helm %s in %s: run hack/fetch-helm.sh [DIR] and set DRAVOIP_HELM=DIR", version, dir)
		if os.Getenv("CI") == "true" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	if _, ok := helmChecked.Load(bin); !ok {
		out, err := exec.Command(bin, "version", "--short").Output()
		if err != nil || !strings.HasPrefix(string(out), version+"+") {
			t.Fatalf("%s is not helm %s: %q, %v", bin, version, out, err)
		}
		helmChecked.Store(bin, true)
	}
	return bin
}

// render runs helm template of helmVersion; see renderWith.
func render(t *testing.T, args ...string) ([]object, error) {
	t.Helper()
	return renderWith(t, helmVersion, args...)
}

// renderWith runs helm template of version on the chart with args after
// the defaults, so a later --namespace or --kube-version wins. It returns
// helm's output on failure.
func renderWith(t *testing.T, version string, args ...string) ([]object, error) {
	t.Helper()
	helm := helmBin(t, version)
	args = append([]string{"template", "dra-voip", ".", "--namespace", namespace, "--kube-version", "v1.37.3",
		"--set", "images.node=" + nodeImage, "--set", "images.controller=" + controllerImage, "--set-json", `managedNamespaces=["relay-a"]`}, args...)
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
	for _, name := range []string{"dra-voip-node", "voip-controller"} {
		var sa corev1.ServiceAccount
		if ns := get(t, objs, "ServiceAccount", name, &sa); ns != namespace {
			t.Errorf("ServiceAccount %s in %q, want %s", name, ns, namespace)
		}
	}
}

func TestInstallGuards(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--namespace", "default"}, "install dra-voip into namespace dra-voip-system, not default"},
		{[]string{"--kube-version", "v1.36.9"}, "chart requires kubeVersion"},
		{[]string{"--set", "images.node=localhost/dra-voip/dra-voip-node:dev"}, `images.node must be NAME@sha256:<64 hex>, not "localhost/dra-voip/dra-voip-node:dev"`},
		{[]string{"--set", "witness.source=Kamailio"}, `witness.source must be kamailio or none, not "Kamailio"`},
	} {
		if _, err := render(t, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("render %q: %v, want %q", c.args, err, c.want)
		}
	}
	if b, _ := os.ReadFile("Chart.yaml"); !bytes.Contains(b, []byte(`kubeVersion: ">= 1.37.0-0"`)) {
		t.Errorf(`Chart.yaml needs kubeVersion ">= 1.37.0-0": on a cluster Helm checks the full version, as v1.37.3-gke.100`)
	}
}

// make apply-crds is the CRD upgrade step, with its own field manager.
func TestApplyCRDsTarget(t *testing.T) {
	out, err := exec.Command("make", "--no-print-directory", "-n", "-C", "../../..", "apply-crds", "KUBECTL=kubectl").Output()
	want := "kubectl apply --server-side --field-manager=dra-voip-crds -f deployments/helm/dra-voip/crds/\n"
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
	for _, f := range files {
		plural, _ := strings.CutSuffix(filepath.Base(f), ".yaml")
		if plural != "endpointownerships" && plural != "relayepochs" && plural != "blockquarantines" {
			t.Errorf("%s: crds/ holds only the three CRDs", f)
			continue
		}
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
		if crd.Kind != "CustomResourceDefinition" || crd.Metadata.Name != plural+".dra.voip" || s.Group != "dra.voip" ||
			s.Scope != "Cluster" || s.Names.Plural != plural || len(s.Versions) != 1 || s.Versions[0].Name != "v1alpha1" {
			t.Errorf("%s: %+v, want a cluster-scoped dra.voip CRD %s with only v1alpha1", f, crd, plural)
		}
	}
}

// Helm 3 and 4 render the chart to the same objects.
func TestHelm3RendersTheSame(t *testing.T) {
	// managedNamespaces, so that every template renders something.
	args := []string{"--set", "managedNamespaces={relay-a}"}
	byVersion := map[string]map[string]map[string]any{}
	for _, v := range []string{helmVersion, helm3Version} {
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
	if got, want := byVersion[helm3Version], byVersion[helmVersion]; !reflect.DeepEqual(got, want) {
		t.Errorf("helm %s renders\n%v\nhelm %s renders\n%v", helm3Version, got, helmVersion, want)
	}
}
