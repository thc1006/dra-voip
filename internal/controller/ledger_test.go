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
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// cluster is a fake API server that, like the real one, gives a created
// object a UID and refuses an update of a ConfigMap at an old
// resourceVersion.
func cluster(objs ...runtime.Object) *fake.Clientset {
	c := fake.NewClientset(objs...)
	n := 100
	c.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		o := a.(k8stesting.CreateAction).GetObject().DeepCopyObject()
		m, err := meta.Accessor(o)
		if err != nil {
			return true, nil, err
		}
		n++
		m.SetUID(types.UID(fmt.Sprintf("uid-%d", n)))
		m.SetResourceVersion(strconv.Itoa(n))
		return true, o, c.Tracker().Create(a.GetResource(), o, a.GetNamespace())
	})
	c.PrependReactor("update", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		cm := a.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap).DeepCopy()
		old, err := c.Tracker().Get(a.GetResource(), cm.Namespace, cm.Name)
		if err != nil {
			return true, nil, err
		}
		if old.(*corev1.ConfigMap).ResourceVersion != cm.ResourceVersion {
			return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), cm.Name, errors.New("changed"))
		}
		n++
		cm.ResourceVersion = strconv.Itoa(n)
		return true, cm, c.Tracker().Update(a.GetResource(), cm, cm.Namespace)
	})
	// The fake ignores a delete's preconditions.
	c.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		d := a.(k8stesting.DeleteAction)
		o, err := c.Tracker().Get(a.GetResource(), a.GetNamespace(), d.GetName())
		pre := d.GetDeleteOptions().Preconditions
		if err != nil || pre == nil {
			return err != nil, nil, err
		}
		p := o.(*corev1.Pod)
		if pre.UID != nil && *pre.UID != p.UID || pre.ResourceVersion != nil && *pre.ResourceVersion != p.ResourceVersion {
			return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), p.Name, errors.New("changed"))
		}
		return false, nil, nil
	})
	return c
}

// ledger is voip-ns1's ledger as the chart creates it, with data.
func ledger(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: ledgerName, Namespace: "voip-ns1", UID: "ledger-1", ResourceVersion: "1",
		Labels:      map[string]string{"app.kubernetes.io/managed-by": "Helm"},
		Annotations: map[string]string{"helm.sh/resource-policy": "keep", "meta.helm.sh/release-name": "dra-voip"}}, Data: data}
}

// CheckLedger takes the ledger of a first install, before and after the
// controller's marker, and one in use, and names what is wrong with another.
func TestCheckLedger(t *testing.T) {
	for _, c := range []struct {
		name     string
		data     map[string]string
		template bool
		change   func(*corev1.ConfigMap)
		want     string
	}{
		{"first install", nil, false, nil, ""},
		{"marked, no template yet", map[string]string{markerKey: "ledger-1"}, false, nil, ""},
		{"in use", map[string]string{markerKey: "ledger-1", "relay-1": "uid-1"}, true, nil, ""},
		{"made again next to the template", nil, true, nil, `ledger_initialized "", not its UID ledger-1`},
		{"another ledger's marker", map[string]string{markerKey: "ledger-0"}, true, nil, `ledger_initialized "ledger-0", not its UID ledger-1`},
		{"another ledger's marker, no template", map[string]string{markerKey: "ledger-0"}, false, nil, `ledger_initialized "ledger-0", not its UID ledger-1`},
		{"relays without a marker", map[string]string{"relay-1": ""}, false, nil, "has relays but no ledger_initialized"},
		{"replaced", map[string]string{markerKey: "ledger-1", tokenKey: "t1"}, true, nil, "waits for the annotation dra.voip/replaces-ledger=t1"},
		{"not kept", nil, false, func(l *corev1.ConfigMap) { delete(l.Annotations, "helm.sh/resource-policy") }, `helm.sh/resource-policy ""`},
		{"no Helm label", nil, false, func(l *corev1.ConfigMap) { l.Labels = nil }, "not marked as Helm's"},
		{"no release", nil, false, func(l *corev1.ConfigMap) { delete(l.Annotations, "meta.helm.sh/release-name") }, "not marked as Helm's"},
		{"no release namespace", nil, false, func(l *corev1.ConfigMap) { delete(l.Annotations, "meta.helm.sh/release-namespace") }, "not marked as Helm's"},
		{"missing", nil, true, func(l *corev1.ConfigMap) { l.Namespace = "voip-ns2" }, "not found"},
	} {
		l := ledger(c.data)
		l.Annotations["meta.helm.sh/release-namespace"] = "dra-voip-system"
		if c.change != nil {
			c.change(l)
		}
		kc := fake.NewClientset(l)
		if c.template {
			kc = fake.NewClientset(l, claimTemplate("voip-ns1", "ledger-0"))
		}
		err := CheckLedger(t.Context(), kc, "voip-ns1")
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// A template that cannot be read is not taken for a missing one.
func TestCheckLedgerTemplateUnread(t *testing.T) {
	l := ledger(nil)
	l.Annotations["meta.helm.sh/release-namespace"] = "dra-voip-system"
	kc, errRead := fake.NewClientset(l), errors.New("etcdserver: request timed out")
	kc.PrependReactor("get", "resourceclaimtemplates", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errRead })
	if err := CheckLedger(t.Context(), kc, "voip-ns1"); !errors.Is(err, errRead) {
		t.Errorf("CheckLedger: %v, want %v", err, errRead)
	}
}

// A controller that marks the ledger and creates the template between the two
// reads is no failure.
func TestCheckLedgerDuringStart(t *testing.T) {
	l := ledger(nil)
	l.Annotations["meta.helm.sh/release-namespace"] = "dra-voip-system"
	kc := fake.NewClientset(l)
	started := false
	kc.PrependReactor("get", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if started {
			return false, nil, nil
		}
		started = true
		obj, err := kc.Tracker().Get(a.GetResource(), "voip-ns1", a.(k8stesting.GetAction).GetName())
		marked := l.DeepCopy()
		marked.Data = map[string]string{markerKey: string(l.UID)}
		if err := errors.Join(kc.Tracker().Update(corev1.SchemeGroupVersion.WithResource("configmaps"), marked, "voip-ns1"),
			kc.Tracker().Add(claimTemplate("voip-ns1", string(l.UID)))); err != nil {
			t.Error(err)
		}
		return true, obj, err
	})
	if err := CheckLedger(t.Context(), kc, "voip-ns1"); err != nil || !started {
		t.Errorf("CheckLedger: %v, controller started %v", err, started)
	}
}

func TestLedgerWriteKeepsMetadata(t *testing.T) {
	l := ledger(map[string]string{markerKey: "ledger-1"})
	c := cluster(l)
	got, err := writeLedger(t.Context(), c.CoreV1().ConfigMaps("voip-ns1"), l, "relay-1", "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{markerKey: "ledger-1", "relay-1": ""}
	if !maps.Equal(got.Data, want) || !maps.Equal(got.Labels, l.Labels) || !maps.Equal(got.Annotations, l.Annotations) || got.ResourceVersion == "1" {
		t.Errorf("ledger written as %+v, want data %v and the metadata of %+v", got, want, l.ObjectMeta)
	}
	if _, err := writeLedger(t.Context(), c.CoreV1().ConfigMaps("voip-ns1"), l, "relay-2", ""); !apierrors.IsConflict(err) {
		t.Errorf("write at the old resourceVersion: %v, want a conflict", err)
	}
}

func TestLedgerMarkerWrittenFirst(t *testing.T) {
	c := cluster(ledger(nil))
	l, err := startTemplate(t.Context(), c, ledger(nil))
	if err != nil {
		t.Fatal(err)
	}
	var verbs []string
	for _, a := range c.Actions() {
		verbs = append(verbs, a.GetVerb()+" "+a.GetResource().Resource)
	}
	want := []string{"update configmaps", "get configmaps", "create resourceclaimtemplates"}
	if fmt.Sprint(verbs) != fmt.Sprint(want) || l.Data[markerKey] != "ledger-1" {
		t.Errorf("requests %q and ledger %v, want %q and the marker", verbs, l.Data, want)
	}
	tmpl, err := c.ResourceV1().ResourceClaimTemplates("voip-ns1").Get(t.Context(), templateName, metav1.GetOptions{})
	if err != nil || tmpl.Annotations[ledgerUIDAnnotation] != "ledger-1" {
		t.Errorf("template %+v, %v", tmpl, err)
	}
}

// TestLedgerReplacedBeforeTemplate replaces the ledger, after the marker is
// written, by a new one or by a copy that keeps the marker under a new UID.
func TestLedgerReplacedBeforeTemplate(t *testing.T) {
	for _, data := range []map[string]string{nil, {markerKey: "ledger-1"}} {
		c := cluster(ledger(nil))
		c.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
			l := ledger(data)
			l.UID = "ledger-2"
			return true, l, nil
		})
		if _, err := startTemplate(t.Context(), c, ledger(nil)); err == nil {
			t.Errorf("ledger-2 with %q: no error", data)
		}
		if _, err := c.ResourceV1().ResourceClaimTemplates("voip-ns1").Get(t.Context(), templateName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("ledger-2 with %q: template %v, want none", data, err)
		}
	}
}

// TestTemplateAfterRestart restarts the controller after it wrote the
// marker and before it created the template.
func TestTemplateAfterRestart(t *testing.T) {
	objs := relaysOf(map[string]string{"relay-1": ""})
	c := cluster(ledger(nil))
	crash := true
	c.PrependReactor("create", "resourceclaimtemplates", func(k8stesting.Action) (bool, runtime.Object, error) {
		return crash, nil, errors.New("crash")
	})
	if err := NewRelays(c, objs, images, new(events).warn, quiet).sync(t.Context(), "voip-ns1"); err == nil {
		t.Error("sync with the template refused: no error")
	}
	crash = false
	var ev events
	if err := NewRelays(c, objs, images, ev.warn, quiet).sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	_, err := c.ResourceV1().ResourceClaimTemplates("voip-ns1").Get(t.Context(), templateName, metav1.GetOptions{})
	if err != nil || len(pods(t, c)) != 1 || len(ev) > 0 {
		t.Errorf("template %v, Pods %q, events %q; want the template, relay-1 and no event", err, pods(t, c), ev)
	}
}
