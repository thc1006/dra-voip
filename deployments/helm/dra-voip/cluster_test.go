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
	"maps"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"sigs.k8s.io/yaml"
)

func TestDeviceClass(t *testing.T) {
	var c resourcev1.DeviceClass
	if ns := get(t, mustRender(t), "DeviceClass", "dra.voip", &c); ns != "" {
		t.Errorf("DeviceClass in namespace %q, want cluster scope", ns)
	}
	s := c.Spec
	if len(s.Selectors) != 1 || s.Selectors[0].CEL == nil || s.Selectors[0].CEL.Expression != `device.driver == "dra.voip"` ||
		s.ExtendedResourceName != nil || len(s.Config) != 0 {
		t.Errorf("spec %+v, want only the selector device.driver == \"dra.voip\"", s)
	}
}

// The chart creates each managed namespace's ledger with metadata only, so
// helm upgrade never resets what voip-controller wrote, and keeps it on
// uninstall. It creates no namespace, whose deletion would take the ledger.
func TestLedgerTemplateMetadataOnly(t *testing.T) {
	var got []string
	for _, o := range mustRender(t, "--set", "managedNamespaces={relay-a,relay-b}") {
		if o.kind == "Namespace" {
			t.Errorf("the chart renders Namespace %s", o.name)
		}
		// The Kamailio Pod's ConfigMap is TestKamailioCfg's.
		if o.kind != "ConfigMap" || o.namespace == "kamailio" {
			continue
		}
		got = append(got, o.namespace)
		var m map[string]any
		if err := yaml.Unmarshal(o.raw, &m); err != nil {
			t.Fatal(err)
		}
		meta, _ := m["metadata"].(map[string]any)
		ann, _ := meta["annotations"].(map[string]any)
		want := map[string]any{"helm.sh/resource-policy": "keep"}
		if keys := slices.Sorted(maps.Keys(m)); o.name != "voip-relays-ledger" || !slices.Equal(keys, []string{"apiVersion", "kind", "metadata"}) ||
			!slices.Equal(slices.Sorted(maps.Keys(meta)), []string{"annotations", "name", "namespace"}) || !maps.Equal(ann, want) {
			t.Errorf("ConfigMap %s/%s is %v, want voip-relays-ledger with metadata only and resource-policy keep", o.namespace, o.name, m)
		}
	}
	if want := []string{"relay-a", "relay-b"}; !slices.Equal(got, want) {
		t.Errorf("ledgers in %q, want %q", got, want)
	}
}

// A managed namespace gets a ledger and the controller's Pod rights, so the
// list holds one or more distinct namespace names, never dra-voip-system.
func TestManagedNamespacesChecked(t *testing.T) {
	for set, want := range map[string]string{
		"managedNamespaces=null":                        "managedNamespaces: list at least one namespace",
		"managedNamespaces[0]=":                         `managedNamespaces: "" is not a namespace name`,
		`managedNamespaces={""}`:                        `managedNamespaces: "\"\"" is not a namespace name`,
		"managedNamespaces={Relay-A}":                   `managedNamespaces: "Relay-A" is not a namespace name`,
		"managedNamespaces={relay-a,relay-a}":           "managedNamespaces: relay-a is listed twice",
		"managedNamespaces={relay-a," + namespace + "}": "managedNamespaces: dra-voip-system is the release's own namespace",
	} {
		if _, err := render(t, "--set", set); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", set, err, want)
		}
	}
	// values.yaml's default.
	if _, err := render(t, "--set-json", "managedNamespaces=[]"); err == nil || !strings.Contains(err.Error(), "list at least one") {
		t.Errorf("managedNamespaces=[]: %v, want %q", err, "list at least one namespace")
	}
}

// With G2's values voip-controller is still one Recreate replica, which
// the ledger's three steps assume.
func TestControllerRecreate(t *testing.T) {
	var d appsv1.Deployment
	get(t, mustRender(t, "--set", "managedNamespaces={relay-a,relay-b}"), "Deployment", "voip-controller", &d)
	if d.Spec.Replicas == nil || *d.Spec.Replicas != 1 || d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("replicas %v, strategy %+v, want 1 and Recreate", d.Spec.Replicas, d.Spec.Strategy)
	}
}
