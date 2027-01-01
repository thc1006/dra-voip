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
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"

	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeRelays is a Relay API: List returns the Relays added, and Watch w,
// which Start's informer stops at its end.
type fakeRelays struct {
	mu    sync.Mutex
	items []v1alpha1.Relay
	w     *watch.FakeWatcher
	// UpdateStatus counts its calls and fails with err when set.
	writes int
	err    error
}

func (f *fakeRelays) add(name string, nodes ...string) *v1alpha1.Relay {
	f.mu.Lock()
	defer f.mu.Unlock()
	rl := v1alpha1.Relay{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "voip-ns1"}, Spec: v1alpha1.RelaySpec{NodeNames: nodes}}
	f.items = append(f.items, rl)
	return &rl
}

// relaysOf returns the Relays of voip-ns1 that data lists, each name with
// its comma-separated nodes.
func relaysOf(data map[string]string) *fakeRelays {
	f := new(fakeRelays)
	for _, name := range slices.Sorted(maps.Keys(data)) {
		var nodes []string
		if data[name] != "" {
			nodes = strings.Split(data[name], ",")
		}
		f.add(name, nodes...)
	}
	return f
}

func (f *fakeRelays) List(_ context.Context, ns string, _ metav1.ListOptions) (*v1alpha1.RelayList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := &v1alpha1.RelayList{}
	for _, rl := range f.items {
		if rl.Namespace == ns {
			l.Items = append(l.Items, rl)
		}
	}
	return l, nil
}

func (f *fakeRelays) Watch(context.Context, string, metav1.ListOptions) (watch.Interface, error) {
	if f.w == nil {
		return watch.NewFake(), nil
	}
	return f.w, nil
}

func (f *fakeRelays) UpdateStatus(ctx context.Context, rl *v1alpha1.Relay) (*v1alpha1.Relay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	if err := cmp.Or(f.err, ctx.Err()); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(f.items, func(o v1alpha1.Relay) bool { return o.Name == rl.Name && o.Namespace == rl.Namespace })
	f.items[i].Status = *rl.Status.DeepCopy()
	return rl, nil
}

func (f *fakeRelays) IsWatchListSemanticsUnSupported() bool { return true }

// events records the reasons of Warning Events.
type events []string

func (e *events) warn(_ context.Context, reason, _ string) error {
	*e = append(*e, reason)
	return nil
}

// pods returns voip-ns1's Pods by name, each with its UID and its
// admitted-by-ledger.
func pods(t *testing.T, c kubernetes.Interface) map[string]string {
	t.Helper()
	list, err := c.CoreV1().Pods("voip-ns1").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, p := range list.Items {
		m[p.Name] = string(p.UID) + " " + p.Annotations[admittedByAnnotation]
	}
	return m
}

func ledgerData(t *testing.T, c kubernetes.Interface) map[string]string {
	t.Helper()
	l, err := c.CoreV1().ConfigMaps("voip-ns1").Get(t.Context(), ledgerName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return l.Data
}

// edit writes back voip-ns1's ConfigMap name as f changes it.
func edit(t *testing.T, c kubernetes.Interface, name string, f func(*corev1.ConfigMap)) *corev1.ConfigMap {
	t.Helper()
	cms := c.CoreV1().ConfigMaps("voip-ns1")
	cm, err := cms.Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f(cm)
	if cm, err = cms.Update(t.Context(), cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	return cm
}

func TestRelaysCreated(t *testing.T) {
	objs := relaysOf(map[string]string{"relay-1": "worker", "relay-2": ""})
	c := cluster(ledger(nil))
	var ev events
	r := NewRelays(c, objs, images, ev.warn, quiet)
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	// The marker is written at 101 and the template created at 102. Each
	// Pod is created right after its name is admitted: relay-1 at 103 and
	// 104, relay-2 at 105 and 106.
	want := map[string]string{"relay-1": "uid-104 ledger-1/103", "relay-2": "uid-106 ledger-1/105"}
	if got := pods(t, c); !maps.Equal(got, want) {
		t.Errorf("Pods %q, want %q", got, want)
	}
	if got, want := ledgerData(t, c), map[string]string{markerKey: "ledger-1", "relay-1": "uid-104", "relay-2": "uid-106"}; !maps.Equal(got, want) {
		t.Errorf("ledger %q, want %q", got, want)
	}
	if len(ev) > 0 {
		t.Errorf("events %q, want none", ev)
	}
}

// An admission writes the current rules into the ledger, over those of an
// older chart. A sync that admits no name leaves them.
func TestAdmissionWritesRules(t *testing.T) {
	l := ledger(map[string]string{markerKey: "ledger-1"})
	l.Annotations[rulesAnnotation] = "rules-0"
	objs := relaysOf(nil)
	c := cluster(l)
	r := NewRelays(c, objs, images, new(events).warn, quiet)
	rules := func() string {
		l, err := c.CoreV1().ConfigMaps("voip-ns1").Get(t.Context(), ledgerName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return l.Annotations[rulesAnnotation]
	}
	if err := r.sync(t.Context(), "voip-ns1"); err != nil || rules() != "rules-0" {
		t.Fatalf("no name admitted: rules %q, %v; want rules-0", rules(), err)
	}
	objs.add("relay-1")
	if err := r.sync(t.Context(), "voip-ns1"); err != nil || rules() != "rules-1" {
		t.Errorf("relay-1 admitted: rules %q, %v; want rules-1", rules(), err)
	}
	if got := ledgerData(t, c); got["relay-1"] == "" {
		t.Errorf("ledger %q, want relay-1 with its Pod UID", got)
	}
}

// A ledger write that is refused keeps no relay admitted before it from
// its Pod: relay-1, whose Create was refused once, and relay-2, admitted
// in the same sync as the refused relay-3.
func TestRefusedAdmissionKeepsCreates(t *testing.T) {
	objs := relaysOf(map[string]string{"relay-1": ""})
	c := cluster(ledger(nil))
	refuse := true
	c.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return refuse, nil, apierrors.NewTooManyRequests("refused", 0)
	})
	c.PrependReactor("update", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		cm := a.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap)
		_, ok := cm.Data["relay-3"]
		return ok && cm.Name == ledgerName, nil, apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("ConfigMap").GroupKind(), ledgerName, nil)
	})
	r := NewRelays(c, objs, images, new(events).warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err == nil {
		t.Fatal("sync with relay-1's Pod refused: no error")
	}
	refuse = false
	objs.add("relay-2")
	objs.add("relay-3")
	if err := r.sync(t.Context(), "voip-ns1"); err == nil {
		t.Error("sync with relay-3's admission refused: no error")
	}
	if got := pods(t, c); len(got) != 2 || got["relay-1"] == "" || got["relay-2"] == "" {
		t.Errorf("Pods %q, want relay-1 and relay-2", got)
	}
}

// A refused ledger write leaves the ledger's rules as they were, also when
// the UID of a relay admitted before is recorded after it.
func TestRefusedAdmissionKeepsRules(t *testing.T) {
	l := ledger(map[string]string{markerKey: "ledger-1", "relay-1": ""})
	l.Annotations[rulesAnnotation] = "rules-0"
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1", UID: "uid-1"}}
	objs := relaysOf(map[string]string{"relay-1": "", "relay-3": ""})
	c := cluster(l, pod)
	c.PrependReactor("update", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		_, ok := a.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap).Data["relay-3"]
		return ok, nil, apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("ConfigMap").GroupKind(), ledgerName, nil)
	})
	if err := NewRelays(c, objs, images, new(events).warn, quiet).sync(t.Context(), "voip-ns1"); err == nil {
		t.Error("sync with relay-3's admission refused: no error")
	}
	got, err := c.CoreV1().ConfigMaps("voip-ns1").Get(t.Context(), ledgerName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Annotations[rulesAnnotation] != "rules-0" || got.Data["relay-1"] != "uid-1" {
		t.Errorf("ledger %q with rules %q, want relay-1 at uid-1 and rules-0", got.Data, got.Annotations[rulesAnnotation])
	}
}

// TestAdmissionPointIsReservation restarts the controller after each of
// the three steps of relay-1. Its Pod is created at most once, and never
// again once deleted.
func TestAdmissionPointIsReservation(t *testing.T) {
	for _, tc := range []struct {
		step   int
		want   map[string]string
		events int
	}{
		{1, map[string]string{markerKey: "ledger-1", "relay-1": ""}, 1},
		{2, map[string]string{markerKey: "ledger-1", "relay-1": "uid-104"}, 0},
		{3, map[string]string{markerKey: "ledger-1", "relay-1": "uid-104"}, 0},
	} {
		var ev events
		objs := relaysOf(map[string]string{"relay-1": ""})
		c := cluster(ledger(nil))
		crash := true
		c.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			return crash && tc.step == 1, nil, apierrors.NewTooManyRequests("crash", 0)
		})
		c.PrependReactor("update", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
			uid := a.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap).Data["relay-1"]
			return crash && tc.step == 2 && uid != "", nil, errors.New("crash")
		})
		if err := NewRelays(c, objs, images, ev.warn, quiet).sync(t.Context(), "voip-ns1"); (err != nil) != (tc.step < 3) {
			t.Errorf("crash after step %d: sync %v", tc.step, err)
		}
		crash = false
		if tc.step == 3 {
			if err := c.CoreV1().Pods("voip-ns1").Delete(t.Context(), "relay-1", metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		restarted := NewRelays(c, objs, images, ev.warn, quiet)
		for range 2 {
			if err := restarted.sync(t.Context(), "voip-ns1"); err != nil {
				t.Errorf("crash after step %d: sync after the restart: %v", tc.step, err)
			}
		}
		if got := ledgerData(t, c); !maps.Equal(got, tc.want) {
			t.Errorf("crash after step %d: ledger %q, want %q", tc.step, got, tc.want)
		}
		if got := pods(t, c); len(got) != 0 && tc.step != 2 || len(got) != 1 && tc.step == 2 {
			t.Errorf("crash after step %d: Pods %q", tc.step, got)
		}
		if len(ev) != tc.events || tc.events > 0 && ev[0] != "RelayNotCreated" {
			t.Errorf("crash after step %d: events %q, want %d RelayNotCreated", tc.step, ev, tc.events)
		}
	}
}

func TestRelayLeftOutKeepsPod(t *testing.T) {
	objs := relaysOf(map[string]string{"relay-1": ""})
	c := cluster(ledger(nil))
	r := NewRelays(c, objs, images, new(events).warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	objs.items = nil
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if got := pods(t, c); len(got) != 1 {
		t.Errorf("Pods %q, want relay-1", got)
	}
}

func TestLedgerMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l2 := ledger(nil)
		l2.Namespace = "voip-ns2"
		c := cluster(l2)
		objs := relaysOf(map[string]string{"relay-1": ""})
		objs.items = append(objs.items, v1alpha1.Relay{ObjectMeta: metav1.ObjectMeta{Name: "relay-2", Namespace: "voip-ns2"}})
		var ev events
		r := NewRelays(c, objs, images, ev.warn, quiet)
		sync := func() {
			for _, ns := range []string{"voip-ns1", "voip-ns2"} {
				if err := r.sync(t.Context(), ns); err != nil {
					t.Errorf("%s: %v", ns, err)
				}
			}
		}
		sync()
		sync()
		if _, err := c.ResourceV1().ResourceClaimTemplates("voip-ns1").Get(t.Context(), templateName, metav1.GetOptions{}); len(pods(t, c)) > 0 || err == nil {
			t.Errorf("voip-ns1 without a ledger has Pods %q and a template", pods(t, c))
		}
		if _, err := c.CoreV1().Pods("voip-ns2").Get(t.Context(), "relay-2", metav1.GetOptions{}); err != nil {
			t.Errorf("voip-ns2: %v", err)
		}
		time.Sleep(time.Minute)
		sync()
		if !slices.Equal(ev, events{"LedgerMissing", "LedgerMissing"}) {
			t.Errorf("events %q, want LedgerMissing once a minute", ev)
		}
	})
}

func TestLedgerWithoutMarkerIsReplaced(t *testing.T) {
	for _, data := range []map[string]string{
		// Emptied by a replace that kept the UID.
		nil,
		// Copied, marker and all, into a new object.
		{markerKey: "ledger-0", "relay-1": "uid-9"},
	} {
		// relay-1's Pod was deleted, and relay-2 is new.
		objs := relaysOf(map[string]string{"relay-1": "", "relay-2": ""})
		c := cluster(ledger(data), claimTemplate("voip-ns1", "ledger-0"))
		var ev events
		if err := NewRelays(c, objs, images, ev.warn, quiet).sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
		got := ledgerData(t, c)
		token := got[tokenKey]
		delete(got, tokenKey)
		if len(pods(t, c)) > 0 || token == "" || !maps.Equal(got, data) || !slices.Equal(ev, events{"LedgerReplaced"}) {
			t.Errorf("ledger data %q: Pods %q, ledger %q with token %q, events %q; want no Pod, the ledger as it was with a token and LedgerReplaced",
				data, pods(t, c), got, token, ev)
		}
	}
}

// TestTokenRewriteRateLimited runs two processes on a replaced ledger: each
// writes a token of its own at most once a minute, and a restarted one
// writes a new token at once.
func TestTokenRewriteRateLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		objs := relaysOf(map[string]string{"relay-1": ""})
		c := cluster(ledger(nil), claimTemplate("voip-ns1", "ledger-0"))
		var logs bytes.Buffer
		var ev events
		newRelays := func() *Relays { return NewRelays(c, objs, images, ev.warn, slog.New(slog.NewTextHandler(&logs, nil))) }
		tokens := []string{""}
		sync := func(r *Relays, rewrites bool) {
			t.Helper()
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
			last, token := tokens[len(tokens)-1], ledgerData(t, c)[tokenKey]
			if (token != last) != rewrites || token == "" {
				t.Errorf("after %d tokens: token %q, want a rewrite %v", len(tokens), token, rewrites)
			}
			if token != last {
				tokens = append(tokens, token)
			}
		}
		r1, r2 := newRelays(), newRelays()
		sync(r1, true)
		sync(r1, false)
		sync(r2, true)
		sync(r1, false)
		time.Sleep(time.Minute)
		sync(r1, true)
		sync(newRelays(), true)
		if len(ev) != 4 || len(pods(t, c)) > 0 {
			t.Errorf("events %q and Pods %q, want 4 LedgerReplaced and no Pod", ev, pods(t, c))
		}
		for _, token := range tokens[1:] {
			if !strings.Contains(logs.String(), replacesAnnotation+"="+token) {
				t.Errorf("no event asks for %s=%s; log:\n%s", replacesAnnotation, token, &logs)
			}
		}
	})
}

// TestRestoreNeedsThreeEqual confirms a replaced ledger: only the process
// whose token is on the ledger and in the annotation goes on.
func TestRestoreNeedsThreeEqual(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		objs := relaysOf(map[string]string{"relay-1": ""})
		c := cluster(ledger(nil), claimTemplate("voip-ns1", "ledger-0"))
		confirm := func(token string) *corev1.ConfigMap {
			return edit(t, c, ledgerName, func(l *corev1.ConfigMap) { l.Annotations[replacesAnnotation] = token })
		}
		var ev events
		r1, r2 := NewRelays(c, objs, images, ev.warn, quiet), NewRelays(c, objs, images, ev.warn, quiet)
		sync := func(r *Relays) {
			t.Helper()
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
		}
		sync(r1)
		token1 := ledgerData(t, c)[tokenKey]
		confirm("another")
		sync(r1)
		// r2 replaces r1's token before the administrator confirms it.
		sync(r2)
		confirm(token1)
		sync(r1)
		sync(r2)
		if _, ok := ledgerData(t, c)[markerKey]; ok || len(pods(t, c)) > 0 {
			t.Fatalf("ledger %q and Pods %q, want no marker and no Pod before the confirmation of the token on the ledger", ledgerData(t, c), pods(t, c))
		}
		copied := confirm(ledgerData(t, c)[tokenKey])
		sync(r1)
		sync(r2)
		l, err := c.CoreV1().ConfigMaps("voip-ns1").Get(t.Context(), ledgerName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		want := ledger(map[string]string{markerKey: "ledger-1"})
		if !maps.Equal(l.Data, want.Data) || !maps.Equal(l.Labels, want.Labels) || !maps.Equal(l.Annotations, want.Annotations) {
			t.Errorf("confirmed ledger %+v, want the marker and the metadata of %+v", l, want.ObjectMeta)
		}
		sync(r2)
		if got := pods(t, c); len(got) != 1 {
			t.Errorf("Pods %q after the confirmation, want relay-1", got)
		}
		// The copy taken before the confirmation is written back.
		objs.add("relay-2")
		edit(t, c, ledgerName, func(l *corev1.ConfigMap) { l.Data, l.Annotations = copied.Data, copied.Annotations })
		sync(r2)
		if got := ledgerData(t, c)[tokenKey]; got == copied.Data[tokenKey] || len(pods(t, c)) != 1 || len(ev) != 3 {
			t.Errorf("token %q, Pods %q, events %q after the copy is written back; want a new token, relay-1 alone and 3 LedgerReplaced",
				got, pods(t, c), ev)
		}
	})
}

// TestSameUIDMissingNameReplaced writes back a copy of the ledger from
// before relay-1, with a valid marker, and deletes relay-1's Pod.
func TestSameUIDMissingNameReplaced(t *testing.T) {
	objs := relaysOf(map[string]string{"relay-1": ""})
	c := cluster(ledger(nil))
	var logs bytes.Buffer
	var ev events
	r := NewRelays(c, objs, images, ev.warn, slog.New(slog.NewTextHandler(&logs, nil)))
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	edit(t, c, ledgerName, func(l *corev1.ConfigMap) { delete(l.Data, "relay-1") })
	objs.add("relay-2")
	if err := c.CoreV1().Pods("voip-ns1").Delete(t.Context(), "relay-1", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	l := ledgerData(t, c)
	if _, ok := l["relay-2"]; ok || len(pods(t, c)) > 0 || !slices.Equal(ev, events{"LedgerReplaced"}) || !strings.Contains(logs.String(), "lost relay-1") {
		t.Errorf("ledger %q, Pods %q, events %q, log:\n%s\nwant no relay, and LedgerReplaced on relay-1", l, pods(t, c), ev, &logs)
	}
	// Once confirmed, relay-1 is a new name.
	edit(t, c, ledgerName, func(l *corev1.ConfigMap) { l.Annotations[replacesAnnotation] = l.Data[tokenKey] })
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	if got := pods(t, c); len(got) != 2 || len(ev) != 1 {
		t.Errorf("Pods %q and events %q after the confirmation, want relay-1 and relay-2 and no new event", got, ev)
	}
}

// TestConfirmationSurvivesRestart confirms a replaced ledger while relay-1,
// which has no Relay any more, still has its Pod, uid-9. The next process
// goes on with relay-2 unless the ledger holds another UID for relay-1,
// which the chart's policy does not let voip-controller change.
func TestConfirmationSurvivesRestart(t *testing.T) {
	for _, tc := range []struct {
		data map[string]string // of the replaced ledger
		want string            // relay-1's value once confirmed
		goOn bool
	}{
		{nil, "uid-9", true},
		{map[string]string{"relay-1": ""}, "uid-9", true},
		{map[string]string{"relay-1": "uid-8"}, "uid-8", false},
	} {
		objs := relaysOf(nil)
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1", UID: "uid-9"}}
		c := cluster(ledger(tc.data), claimTemplate("voip-ns1", "ledger-0"), pod)
		var ev events
		sync := func(r *Relays) {
			t.Helper()
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
		}
		r := NewRelays(c, objs, images, ev.warn, quiet)
		sync(r)
		edit(t, c, ledgerName, func(l *corev1.ConfigMap) { l.Annotations[replacesAnnotation] = l.Data[tokenKey] })
		sync(r)
		l, err := c.CoreV1().ConfigMaps("voip-ns1").Get(t.Context(), ledgerName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		// The chart's policy takes a new name only with its rules.
		added := tc.data == nil
		if l.Data["relay-1"] != tc.want || added && l.Annotations[rulesAnnotation] != images.Rules {
			t.Errorf("%q confirmed: ledger %q, annotations %q; want relay-1 %q and, if added, the rules", tc.data, l.Data, l.Annotations, tc.want)
		}
		objs.add("relay-2")
		sync(NewRelays(c, objs, images, ev.warn, quiet))
		_, created := pods(t, c)["relay-2"]
		if created != tc.goOn || (len(ev) == 1) != tc.goOn {
			t.Errorf("%q confirmed, then a restart: relay-2 created %v, events %q; want %v and no second LedgerReplaced if so", tc.data, created, ev, tc.goOn)
		}
	}
}

// TestConfirmationNeedsPods confirms a ledger that lacks relay-1's Pod while
// the Pods cannot be listed: it stays to be confirmed until they can.
func TestConfirmationNeedsPods(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1", UID: "uid-9"}}
	c := cluster(ledger(nil), claimTemplate("voip-ns1", "ledger-0"), pod)
	fail := false
	c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return fail, nil, apierrors.NewTooManyRequests("refused", 0)
	})
	var ev events
	r := NewRelays(c, relaysOf(nil), images, ev.warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	want := edit(t, c, ledgerName, func(l *corev1.ConfigMap) { l.Annotations[replacesAnnotation] = l.Data[tokenKey] })

	fail = true
	if err := r.sync(t.Context(), "voip-ns1"); err == nil {
		t.Error("no error while the Pods cannot be listed")
	}
	got, err := c.CoreV1().ConfigMaps("voip-ns1").Get(t.Context(), ledgerName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got.Data, want.Data) || !maps.Equal(got.Annotations, want.Annotations) {
		t.Errorf("ledger %q, annotations %q; want them as they were, %q and %q", got.Data, got.Annotations, want.Data, want.Annotations)
	}

	fail = false
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if l := ledgerData(t, c); l["relay-1"] != "uid-9" || l[markerKey] == "" || l[tokenKey] != "" {
		t.Errorf("ledger %q once the Pods are listed; want it confirmed with relay-1", l)
	}
}

// TestConfirmationOfOneLedger confirms a ledger and then replaces it by a
// copy, token, annotation and all: the copy is not confirmed.
func TestConfirmationOfOneLedger(t *testing.T) {
	c := cluster(ledger(nil), claimTemplate("voip-ns1", "ledger-0"))
	r := NewRelays(c, relaysOf(map[string]string{"relay-1": ""}), images, new(events).warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	l := edit(t, c, ledgerName, func(l *corev1.ConfigMap) { l.Annotations[replacesAnnotation] = l.Data[tokenKey] })
	l.UID, l.ResourceVersion = "ledger-2", ""
	cms := c.CoreV1().ConfigMaps("voip-ns1")
	if err := cms.Delete(t.Context(), ledgerName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cms.Create(t.Context(), l, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if got := ledgerData(t, c); got[markerKey] != "" || len(pods(t, c)) > 0 {
		t.Errorf("ledger %q, Pods %q; want no marker and no Pod", got, pods(t, c))
	}
}

// No relay is admitted while the ledger, the claim template or the Pods
// that would show a replaced ledger cannot be read.
func TestNoRelayWhileUnread(t *testing.T) {
	marked := map[string]string{markerKey: "ledger-1"}
	for _, tc := range []struct {
		verb, resource string
		data           map[string]string
		objs           []runtime.Object
	}{
		{"get", "configmaps", marked, nil},
		{"get", "resourceclaimtemplates", nil, []runtime.Object{claimTemplate("voip-ns1", "ledger-0")}},
		{"list", "pods", marked, []runtime.Object{&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-9", Namespace: "voip-ns1", UID: "uid-9"}}}},
	} {
		c := cluster(append(tc.objs, ledger(tc.data))...)
		errRead := apierrors.NewTooManyRequests("refused", 0)
		c.PrependReactor(tc.verb, tc.resource, func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errRead })
		r := NewRelays(c, relaysOf(map[string]string{"relay-1": ""}), images, new(events).warn, quiet)
		if err := r.sync(t.Context(), "voip-ns1"); !errors.Is(err, errRead) {
			t.Errorf("%s %s: %v, want %v", tc.verb, tc.resource, err, errRead)
		}
		if n := podActions(c, "create"); n > 0 {
			t.Errorf("%s %s fails: %d Pods created", tc.verb, tc.resource, n)
		}
	}
}

// TestRestartRebuildsFromLedgerAndPods starts with relay-1's Pod, uid-9,
// and relay-2 new in the input.
func TestRestartRebuildsFromLedgerAndPods(t *testing.T) {
	for _, tc := range []struct {
		relay1  string // relay-1's ledger value, "none" for no entry
		created bool
	}{
		{"uid-9", true},
		{"", true},
		{"none", false},
		{"uid-8", false},
	} {
		data := map[string]string{markerKey: "ledger-1", "relay-1": tc.relay1}
		if tc.relay1 == "none" {
			delete(data, "relay-1")
		}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1", UID: "uid-9"}}
		objs := relaysOf(map[string]string{"relay-1": "", "relay-2": ""})
		c := cluster(ledger(data), claimTemplate("voip-ns1", "ledger-1"), pod)
		var ev events
		if err := NewRelays(c, objs, images, ev.warn, quiet).sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
		_, created := pods(t, c)["relay-2"]
		if created != tc.created || (len(ev) > 0) == tc.created {
			t.Errorf("relay-1 %q in the ledger: relay-2 created %v, events %q; want %v and LedgerReplaced if not", tc.relay1, created, ev, tc.created)
		}
	}
}

func TestStep2RetriesInSameProcess(t *testing.T) {
	objs := relaysOf(map[string]string{"relay-1": ""})
	c := cluster(ledger(nil))
	fail := true
	c.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return fail, nil, apierrors.NewTooManyRequests("refused", 0)
	})
	var ev events
	r := NewRelays(c, objs, images, ev.warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err == nil {
		t.Error("sync with the Pod refused: no error")
	}
	// The ledger is lost before the Pod is created.
	fail = false
	if err := c.CoreV1().ConfigMaps("voip-ns1").Delete(t.Context(), ledgerName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if got, want := pods(t, c), map[string]string{"relay-1": "uid-104 ledger-1/103"}; !maps.Equal(got, want) || !slices.Equal(ev, events{"LedgerMissing"}) {
		t.Errorf("Pods %q and events %q, want %q and LedgerMissing", got, ev, want)
	}
}

// TestUnknownCreateNotSentAgain fails relay-1's first Create with an error
// that does not show whether it was written, and deletes any Pod it made
// before the next sync.
func TestUnknownCreateNotSentAgain(t *testing.T) {
	for _, tc := range []struct {
		err     error
		written bool
		uid     string
		events  events
	}{
		{apierrors.NewTimeoutError("reply lost", 0), true, "uid-A", nil},
		{errors.New("connection reset"), false, "", events{"RelayNotCreated"}},
	} {
		objs := relaysOf(map[string]string{"relay-1": ""})
		c := cluster(ledger(nil))
		creates := 0
		c.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
			creates++
			if creates > 1 {
				return false, nil, nil
			}
			if tc.written {
				pod := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
				pod.UID = "uid-A"
				if err := c.Tracker().Create(a.GetResource(), pod, pod.Namespace); err != nil {
					return true, nil, err
				}
			}
			return true, nil, tc.err
		})
		var ev events
		r := NewRelays(c, objs, images, ev.warn, quiet)
		if err := r.sync(t.Context(), "voip-ns1"); err == nil {
			t.Errorf("%v: first sync: no error", tc.err)
		}
		if err := c.CoreV1().Pods("voip-ns1").Delete(t.Context(), "relay-1", metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Errorf("%v: second sync: %v", tc.err, err)
		}
		got := pods(t, c)
		uid := ledgerData(t, c)["relay-1"]
		if creates != 1 || len(got) > 0 || uid != tc.uid || !slices.Equal(ev, tc.events) {
			t.Errorf("%v: %d Creates, Pods %q, relay-1 %q in the ledger, events %q; want 1, none, %q and %q",
				tc.err, creates, got, uid, ev, tc.uid, tc.events)
		}
	}
}

// A relay whose Create was refused is admitted and created again. One
// that no Relay asks for keeps its value, which is no UUID to warn of.
func TestRefusedRelayCreatedAgain(t *testing.T) {
	l := ledger(map[string]string{markerKey: "ledger-1", "relay-1": createRefused, "relay-2": createRefused})
	objs := relaysOf(map[string]string{"relay-1": ""})
	c := cluster(l, claimTemplate("voip-ns1", "ledger-1"))
	var ev events
	var logs bytes.Buffer
	r := NewRelays(c, objs, images, ev.warn, slog.New(slog.NewTextHandler(&logs, nil)))
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	// relay-1 is admitted again at 101 and created at 102.
	if got, want := pods(t, c), map[string]string{"relay-1": "uid-102 ledger-1/101"}; !maps.Equal(got, want) {
		t.Errorf("Pods %q, want %q", got, want)
	}
	want := map[string]string{markerKey: "ledger-1", "relay-1": "uid-102", "relay-2": createRefused}
	if got := ledgerData(t, c); !maps.Equal(got, want) || len(ev) > 0 || strings.Contains(logs.String(), "relay=relay-2") {
		t.Errorf("ledger %q, events %q, log:\n%s\nwant %q, no event and no line on relay-2", got, ev, &logs, want)
	}
}

// A Relay whose refused name is not admitted again yet is not stopped.
func TestRefusedRelayNotStopped(t *testing.T) {
	objs := relaysOf(map[string]string{"relay-1": ""})
	c := cluster(ledger(map[string]string{markerKey: "ledger-1", "relay-1": createRefused}), claimTemplate("voip-ns1", "ledger-1"))
	c.PrependReactor("update", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("down")
	})
	if err := NewRelays(c, objs, images, new(events).warn, quiet).sync(t.Context(), "voip-ns1"); err == nil {
		t.Error("sync with the ledger write refused: no error")
	}
	if st := objs.items[0].Status; meta.FindStatusCondition(st.Conditions, v1alpha1.RelayStopped) != nil {
		t.Errorf("relay-1's status %s, want no Stopped", summary(st))
	}
}

// TestRefusedCreateAfterUpgrade refuses the old controller's Create, as
// relay-images does once an upgrade changes the rules, and ends it. The new
// controller creates the relay, unless the ledger was replaced meanwhile.
func TestRefusedCreateAfterUpgrade(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		objs := relaysOf(map[string]string{"relay-1": ""})
		c := cluster(ledger(nil))
		var old atomic.Bool
		old.Store(true)
		refused := make(chan struct{}, 1)
		c.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			if !old.Load() {
				return false, nil, nil
			}
			select {
			case refused <- struct{}{}:
			default:
			}
			return true, nil, apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Pod").GroupKind(), "relay-1", nil)
		})
		ctx, cancel := context.WithCancel(t.Context())
		wait, err := NewRelays(ctxClient{c}, objs, images, new(events).warn, quiet).Start(ctx, []string{"voip-ns1"})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-refused:
		case <-time.After(relayResync / 2):
			t.Fatal("no Create in half a resync period")
		}
		if replaced {
			edit(t, c, ledgerName, func(l *corev1.ConfigMap) { l.UID = "ledger-2" })
		}
		cancel()
		wait()
		old.Store(false)
		want := map[string]string{"relay-1": createRefused}
		if replaced {
			want["relay-1"] = ""
		}
		if got := ledgerData(t, c); got["relay-1"] != want["relay-1"] {
			t.Errorf("replaced %v: relay-1 %q in the ledger after the old controller, want %q", replaced, got["relay-1"], want["relay-1"])
		}
		if replaced {
			continue
		}
		upgraded := images
		upgraded.Rules = "rules-2"
		var ev events
		if err := NewRelays(c, objs, upgraded, ev.warn, quiet).sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
		if got := pods(t, c); len(got) != 1 || got["relay-1"] == "" || len(ev) > 0 {
			t.Errorf("Pods %q and events %q after the upgrade, want relay-1 and none", got, ev)
		}
	}
}

// TestRefusedRecordedAfterConflict checks that a refused relay is recorded
// when another writer changes the ledger at the same time, unless that
// writer recorded the relay's Pod.
func TestRefusedRecordedAfterConflict(t *testing.T) {
	const uid = "5f0c3c2e-7c1e-4bb4-9d7e-3a0e1b2c4d5e"
	for _, tc := range []struct {
		relay, value string // what the other writer writes
		want         string // relay-1's value then
		updates      int
	}{
		{"relay-2", "", createRefused, 2},
		{"relay-1", uid, uid, 1},
	} {
		c := cluster(ledger(nil))
		c.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Pod").GroupKind(), "relay-1", nil)
		})
		r := NewRelays(c, relaysOf(map[string]string{"relay-1": ""}), images, new(events).warn, quiet)
		if err := r.sync(t.Context(), "voip-ns1"); !apierrors.IsInvalid(err) {
			t.Fatalf("sync: %v, want the refusal", err)
		}
		updates := 0
		c.PrependReactor("update", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if updates++; updates > 1 {
				return false, nil, nil
			}
			gvr := a.GetResource()
			obj, err := c.Tracker().Get(gvr, "voip-ns1", ledgerName)
			if err != nil {
				return true, nil, err
			}
			l := obj.(*corev1.ConfigMap).DeepCopy()
			l.Data[tc.relay] = tc.value
			if err := c.Tracker().Update(gvr, l, "voip-ns1"); err != nil {
				return true, nil, err
			}
			return true, nil, apierrors.NewConflict(gvr.GroupResource(), ledgerName, nil)
		})
		r.recordRefused(t.Context())
		got := ledgerData(t, c)
		if _, ok := got[tc.relay]; got["relay-1"] != tc.want || !ok || updates != tc.updates {
			t.Errorf("another writes %s %q: ledger %q after %d updates, want relay-1 %q after %d",
				tc.relay, tc.value, got, updates, tc.want, tc.updates)
		}
	}
}

// ctxClient fails calls whose context has ended, as a real client does.
type ctxClient struct{ *fake.Clientset }

func (c ctxClient) CoreV1() typedcorev1.CoreV1Interface { return ctxCore{c.Clientset.CoreV1()} }

type ctxCore struct{ typedcorev1.CoreV1Interface }

func (c ctxCore) Pods(ns string) typedcorev1.PodInterface { return ctxPods{c.CoreV1Interface.Pods(ns)} }

func (c ctxCore) ConfigMaps(ns string) typedcorev1.ConfigMapInterface {
	return ctxConfigMaps{c.CoreV1Interface.ConfigMaps(ns)}
}

type ctxConfigMaps struct{ typedcorev1.ConfigMapInterface }

func (c ctxConfigMaps) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.ConfigMap, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.ConfigMapInterface.Get(ctx, name, opts)
}

// Update stores cm before it fails, as when the cancel takes the reply.
func (c ctxConfigMaps) Update(ctx context.Context, cm *corev1.ConfigMap, opts metav1.UpdateOptions) (*corev1.ConfigMap, error) {
	got, err := c.ConfigMapInterface.Update(ctx, cm, opts)
	if err == nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return got, err
}

type ctxPods struct{ typedcorev1.PodInterface }

func (p ctxPods) Create(ctx context.Context, pod *corev1.Pod, opts metav1.CreateOptions) (*corev1.Pod, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	got, err := p.PodInterface.Create(ctx, pod, opts)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return got, err
}

// A cancel while refused relays are sent again ends with the Create in
// flight, and recordRefused then records all of them.
func TestCancelEndsResends(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		creates, start := 0, time.Now()
		c := cluster(ledger(nil))
		c.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			if creates++; creates == 4 {
				start = time.Now()
				cancel()
			}
			time.Sleep(12 * time.Second)
			return true, nil, apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Pod").GroupKind(), "relay", nil)
		})
		relays := relaysOf(map[string]string{"relay-1": "", "relay-2": "", "relay-3": ""})
		r := NewRelays(ctxClient{c}, relays, images, new(events).warn, quiet)
		for range 2 {
			_ = r.sync(ctx, "voip-ns1")
		}
		r.recordRefused(context.WithoutCancel(ctx))
		if took := time.Since(start); creates != 4 || took != 12*time.Second {
			t.Errorf("%d Creates, the last record %v after the cancel; want 4 and 12s", creates, took)
		}
		got := ledgerData(t, c)
		for _, name := range []string{"relay-1", "relay-2", "relay-3"} {
			if got[name] != createRefused {
				t.Errorf("ledger %q, want %s %q", got, name, createRefused)
			}
		}
	})
}

// A SIGTERM during relay-1's ledger write still lets its Create go out,
// and relay-2 is not admitted after it.
func TestCancelKeepsAdmissionWhole(t *testing.T) {
	objs := relaysOf(map[string]string{"relay-1": "", "relay-2": ""})
	c := cluster(ledger(map[string]string{markerKey: "ledger-1"}), claimTemplate("voip-ns1", "ledger-1"))
	ctx, cancel := context.WithCancel(t.Context())
	c.PrependReactor("update", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if _, ok := a.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap).Data["relay-1"]; ok {
			cancel()
		}
		return false, nil, nil
	})
	if err := NewRelays(ctxClient{c}, objs, images, new(events).warn, quiet).sync(ctx, "voip-ns1"); !errors.Is(err, context.Canceled) {
		t.Errorf("sync canceled: %v, want %v", err, context.Canceled)
	}
	_, admitted := ledgerData(t, c)["relay-2"]
	if got := pods(t, c); len(got) != 1 || got["relay-1"] == "" || admitted {
		t.Errorf("Pods %q, relay-2 admitted %v; want relay-1's Pod and relay-2 left out", got, admitted)
	}
}

func TestUIDsRecordedWhenOnePodFails(t *testing.T) {
	objs := relaysOf(map[string]string{"relay-1": "", "relay-2": ""})
	c := cluster(ledger(nil))
	c.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return a.(k8stesting.CreateAction).GetObject().(*corev1.Pod).Name == "relay-1", nil, errors.New("refused")
	})
	if err := NewRelays(c, objs, images, new(events).warn, quiet).sync(t.Context(), "voip-ns1"); err == nil {
		t.Error("sync with relay-1's Pod refused: no error")
	}
	// relay-2 is admitted at 104 and its Pod created at 105.
	if got, want := ledgerData(t, c), map[string]string{markerKey: "ledger-1", "relay-1": "", "relay-2": "uid-105"}; !maps.Equal(got, want) {
		t.Errorf("ledger %q, want %q", got, want)
	}
}

func TestLedgerValueNotUUIDLogged(t *testing.T) {
	l := ledger(map[string]string{markerKey: "ledger-1", "relay-1": "by hand", "relay-2": "0f4c6c43-6f8e-4a5e-9b0b-8f4ad1f3c2a1"})
	objs := relaysOf(map[string]string{"relay-1": "", "relay-2": ""})
	c := cluster(l)
	var logs bytes.Buffer
	r := NewRelays(c, objs, images, new(events).warn, slog.New(slog.NewTextHandler(&logs, nil)))
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Count(logs.String(), "not a UUID"); got != 1 || !strings.Contains(logs.String(), `"by hand"`) || len(pods(t, c)) > 0 {
		t.Errorf("%d lines on a value that is not a UUID, Pods %q, log:\n%s\nwant one line on relay-1 and no Pod", got, pods(t, c), &logs)
	}
}

// A Relay object added while Start runs gets its Pod from the Relay's own
// event: after the first sync, before any resync.
func TestRelaysStart(t *testing.T) {
	c := cluster(ledger(nil))
	w, err := c.CoreV1().Pods("voip-ns1").Watch(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The first sync reads voip-relays after its admission; the report
	// that follows lists no Pods.
	synced := make(chan struct{})
	var gets atomic.Int32
	c.PrependReactor("get", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.GetAction).GetName() == "voip-relays" && gets.Add(1) == 1 {
			close(synced)
		}
		return false, nil, nil
	})
	demo := images
	demo.DemoMedia = true
	var ev events
	// Buffered: Add must not block when no informer reads the event.
	objs := &fakeRelays{w: watch.NewFakeWithChanSize(1, false)}
	r := NewRelays(c, objs, demo, ev.warn, quiet)
	ctx, cancel := context.WithCancel(t.Context())
	wait, err := r.Start(ctx, []string{"voip-ns1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); wait() })
	if !slices.Equal(ev, events{"RelayDemoMedia"}) {
		t.Errorf("events %q, want RelayDemoMedia", ev)
	}
	early := time.After(relayResync / 2)
	select {
	case <-synced:
	case <-early:
		t.Fatal("no sync of voip-ns1 in half a resync period")
	}
	objs.w.Add(objs.add("relay-1"))
	select {
	case e := <-w.ResultChan():
		if p, ok := e.Object.(*corev1.Pod); !ok || p.Name != "relay-1" {
			t.Errorf("watched %s %v, want relay-1 created", e.Type, e.Object)
		}
	case <-early:
		t.Error("no relay Pod before a resync could create it for the Relay added")
	}
}

// Synced is false while the Pods are not listed, and true once every
// informer of Start has listed its objects.
func TestRelaysSynced(t *testing.T) {
	c := cluster(ledger(nil))
	// A reactor that blocks would hold every call of the fake clientset.
	var held atomic.Bool
	held.Store(true)
	c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if held.Load() {
			return true, nil, errors.New("held")
		}
		return false, nil, nil
	})
	r := NewRelays(c, &fakeRelays{w: watch.NewFakeWithChanSize(1, false)}, images, new(events).warn, quiet)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	wait, err := r.Start(ctx, []string{"voip-ns1"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); wait() }()
	// The ConfigMap and Relay informers list theirs; the Pods are held.
	if !cache.WaitForCacheSync(ctx.Done(), r.informers[0].HasSynced, r.informers[1].HasSynced) {
		t.Fatal("ConfigMaps and Relays not listed within 10 s")
	}
	if r.Synced() {
		t.Error("synced before the Pods were listed")
	}
	held.Store(false)
	if !cache.WaitForCacheSync(ctx.Done(), r.Synced) {
		t.Error("not synced 10 s after the Pods were listed")
	}
}

// After Start, a sync reads the Pods from the informer and lists none; a
// Pod the informer has not seen yet is not reported gone. One that is gone
// is read from the API once.
func TestRelaysReportPodsFromInformer(t *testing.T) {
	c := cluster(ledger(nil))
	uuidPods(c, func() error { return nil })
	objs := relaysOf(map[string]string{"relay-1": ""})
	r := NewRelays(c, objs, images, new(events).warn, quiet)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	wait, err := r.Start(ctx, []string{"voip-ns1"})
	if err != nil {
		t.Fatal(err)
	}
	synced := cache.WaitForCacheSync(ctx.Done(), r.Synced)
	cancel()
	wait()
	if !synced {
		t.Fatal("not synced within 10 s")
	}
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	p, err := c.CoreV1().Pods("voip-ns1").Get(t.Context(), "relay-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.informers[2].GetStore().Delete(p); err != nil {
		t.Fatal(err)
	}
	down := errors.New("down")
	c.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) { return down != nil, nil, down })
	if err := r.sync(t.Context(), "voip-ns1"); !errors.Is(err, down) || len(objs.items[0].Status.Conditions) != 0 {
		t.Errorf("sync with the Get of the Pod failing: %v, conditions %+v; want its error and none", err, objs.items[0].Status.Conditions)
	}
	down = nil
	c.ClearActions()
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	st := objs.items[0].Status
	if lists := podActions(c, "list"); lists != 0 || st.PodUID != string(p.UID) || len(st.Conditions) != 0 {
		t.Errorf("sync listed Pods %d times and wrote status %+v, want no List and Pod UID %s with no condition", lists, st, p.UID)
	}
	// The Stopped of an earlier controller goes too, though the store
	// lacks the Pod.
	objs.items[0].Status.Conditions = []metav1.Condition{{Type: v1alpha1.RelayStopped, Status: metav1.ConditionTrue, Reason: "PodGone", Message: podGone(createRefused)}}
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if st := objs.items[0].Status; len(st.Conditions) != 0 {
		t.Errorf("conditions %+v with the Pod of the ledger's UID there, want none", st.Conditions)
	}
	if err := c.CoreV1().Pods("voip-ns1").Delete(t.Context(), "relay-1", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.ClearActions()
	for range 3 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	stopped := meta.FindStatusCondition(objs.items[0].Status.Conditions, v1alpha1.RelayStopped)
	if gets := podActions(c, "get"); gets != 1 || stopped == nil || stopped.Reason != "PodGone" {
		t.Errorf("three syncs after the delete: %d Gets of the Pod, Stopped %+v; want 1 and PodGone", gets, stopped)
	}
	// The Stopped of an earlier controller costs one Get too, and keeps
	// its time.
	since := metav1.NewTime(time.Unix(1, 0))
	objs.items[0].Status.Conditions = []metav1.Condition{{Type: v1alpha1.RelayStopped, Status: metav1.ConditionTrue, Reason: "PodGone",
		Message: podGone(createRefused), LastTransitionTime: since}}
	c.ClearActions()
	for range 3 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	stopped = meta.FindStatusCondition(objs.items[0].Status.Conditions, v1alpha1.RelayStopped)
	if gets := podActions(c, "get"); gets != 1 || stopped == nil || stopped.Message != podGone(string(p.UID)) || stopped.LastTransitionTime != since {
		t.Errorf("three syncs with an earlier controller's Stopped: %d Gets of the Pod, Stopped %+v; want 1, %q and the time %v",
			gets, stopped, podGone(string(p.UID)), since)
	}
}

// A relay Pod runs on the nodes of its Relay, or on any.
func TestRelayNodes(t *testing.T) {
	c := cluster(ledger(nil))
	objs := relaysOf(map[string]string{"relay-1": "worker", "relay-2": "worker,worker2", "relay-3": ""})
	r := NewRelays(c, objs, images, new(events).warn, quiet)
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	list, err := c.CoreV1().Pods("voip-ns1").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, p := range list.Items {
		got[p.Name] = nil
		if p.Spec.Affinity != nil {
			got[p.Name] = nodesOf(t, &p)
		}
	}
	want := map[string][]string{"relay-1": {"worker"}, "relay-2": {"worker", "worker2"}, "relay-3": nil}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Pods on nodes %q, want %q", got, want)
	}
	if l := ledgerData(t, c); len(l) != 4 {
		t.Errorf("ledger %q, want the marker and three relays", l)
	}
}

// noCRD answers List as an API server without the relays CRD does.
type noCRD struct{ fakeRelays }

func (*noCRD) List(context.Context, string, metav1.ListOptions) (*v1alpha1.RelayList, error) {
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "relays"}, "")
}

// An entry of voip-relays left by an older release creates nothing.
func TestVoipRelaysNotRead(t *testing.T) {
	left := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays", Namespace: "voip-ns1"}, Data: map[string]string{"relay-1": ""}}
	c := cluster(ledger(nil), left)
	r := NewRelays(c, new(fakeRelays), images, new(events).warn, quiet)
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	if got := pods(t, c); len(got) > 0 {
		t.Errorf("Pods %q from an entry of voip-relays, want none", got)
	}
}

// Without the relays CRD no relay can be asked for, and each sync says so.
func TestSyncWithoutCRD(t *testing.T) {
	r := NewRelays(cluster(ledger(nil)), new(noCRD), images, new(events).warn, quiet)
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); !apierrors.IsNotFound(err) {
			t.Errorf("sync = %v, want the NotFound of the List", err)
		}
	}
}

func relayUID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// uuidPods gives the Pods created in c the UIDs relayUID(201), relayUID(202)
// and so on, unless refuse returns an error for the Create. The fake's own
// UIDs are not UUIDs, which the ledger is to hold.
func uuidPods(c *fake.Clientset, refuse func() error) {
	n := 200
	c.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if err := refuse(); err != nil {
			return true, nil, err
		}
		p := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
		n++
		p.UID = types.UID(relayUID(n))
		return true, p, c.Tracker().Create(a.GetResource(), p, a.GetNamespace())
	})
}

// A Relay's status gets its Pod UID and claim, and why it stopped.
func TestRelayStatus(t *testing.T) {
	c := cluster(ledger(map[string]string{markerKey: "ledger-1", "relay-3": ""}))
	uuidPods(c, func() error { return nil })
	objs := new(fakeRelays)
	for _, name := range []string{"relay-1", "relay-2", "relay-3", "relay-4"} {
		objs.add(name)
	}
	r := NewRelays(c, objs, images, new(events).warn, quiet)
	sync := func() {
		t.Helper()
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	sync()
	pods := c.CoreV1().Pods("voip-ns1")
	p1, err := pods.Get(t.Context(), "relay-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p1.Status = corev1.PodStatus{Phase: corev1.PodFailed, Message: "OOMKilled",
		ResourceClaimStatuses: []corev1.PodResourceClaimStatus{{Name: requestName, ResourceClaimName: new("relay-1-endpoint-x7k2p")}}}
	if _, err := pods.UpdateStatus(t.Context(), p1, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := pods.Delete(t.Context(), "relay-2", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	sync()
	got := map[string]string{}
	for _, o := range objs.items {
		got[o.Name] = o.Status.PodUID + " " + o.Status.ClaimName
		if s := meta.FindStatusCondition(o.Status.Conditions, v1alpha1.RelayStopped); s != nil {
			got[o.Name] += " " + s.Reason + ": " + s.Message
		}
	}
	want := map[string]string{
		"relay-1": relayUID(201) + " relay-1-endpoint-x7k2p PodFailed: OOMKilled",
		"relay-2": relayUID(202) + "  PodGone: Pod " + relayUID(202) + " is gone",
		"relay-3": "  NotCreated: the ledger has no Pod UID and there is no Pod: it may have been created and deleted, so it is not created",
		"relay-4": relayUID(203) + " ",
	}
	if !maps.Equal(got, want) {
		t.Errorf("status\n got %q\nwant %q", got, want)
	}
}

// A Relay that an earlier controller stopped for its ledger value
// create-refused runs again once its Pod of the ledger's UID runs. A Pod
// that is gone, or another Pod, keeps the condition.
func TestRelayStatusAfterRollback(t *testing.T) {
	const uid, other = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	running := func(uid string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", UID: types.UID(uid)}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	}
	for _, c := range []struct {
		name, message string
		pod           *corev1.Pod
		stopped       bool
	}{
		{"upgraded again", podGone(createRefused), running(uid), false},
		{"Pod gone", podGone(createRefused), nil, true},
		{"another Pod", podGone(createRefused), running(other), true},
		{"this Pod's message", podGone(uid), running(uid), true},
	} {
		old := v1alpha1.RelayStatus{Conditions: []metav1.Condition{{Type: v1alpha1.RelayStopped, Status: metav1.ConditionTrue, Reason: "PodGone", Message: c.message}}}
		st := relayStatus(old, uid, c.pod)
		if got := meta.FindStatusCondition(st.Conditions, v1alpha1.RelayStopped) != nil; got != c.stopped {
			t.Errorf("%s: Stopped %v, want %v: %+v", c.name, got, c.stopped, st.Conditions)
		}
	}
}

// A Pod that a Create with no known outcome made after the sync that
// reported NotCreated takes that condition back.
func TestRelayStatusAfterLateCreate(t *testing.T) {
	c := cluster(ledger(nil))
	var held *corev1.Pod
	c.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		held = a.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
		return true, nil, apierrors.NewInternalError(errors.New("etcdserver: request timed out"))
	})
	objs := new(fakeRelays)
	objs.add("relay-1")
	r := NewRelays(c, objs, images, new(events).warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err == nil {
		t.Fatal("sync with the Create answered 500: no error")
	}
	if s := meta.FindStatusCondition(objs.items[0].Status.Conditions, v1alpha1.RelayStopped); s == nil || s.Reason != "NotCreated" {
		t.Fatalf("Stopped %+v after the Create, want NotCreated", s)
	}
	const uid = "00000000-0000-4000-8000-000000000001"
	held.UID = uid
	if err := c.Tracker().Create(corev1.SchemeGroupVersion.WithResource("pods"), held, "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	st := objs.items[0].Status
	if s := meta.FindStatusCondition(st.Conditions, v1alpha1.RelayStopped); st.PodUID != uid || s != nil {
		t.Errorf("status has Pod %q and Stopped %+v, want Pod %s and no condition", st.PodUID, s, uid)
	}
}

// summary is st's Pod UID, claim and the reason it stopped for.
func summary(st v1alpha1.RelayStatus) string {
	s := st.PodUID + " " + st.ClaimName
	if c := meta.FindStatusCondition(st.Conditions, v1alpha1.RelayStopped); c != nil {
		s += " " + c.Reason
	}
	return s
}

func TestRelayStatusKeepsAndAdds(t *testing.T) {
	pod := func(phase corev1.PodPhase, claims ...string) *corev1.Pod {
		p := &corev1.Pod{Status: corev1.PodStatus{Phase: phase}}
		for i := 0; i < len(claims); i += 2 {
			p.Status.ResourceClaimStatuses = append(p.Status.ResourceClaimStatuses,
				corev1.PodResourceClaimStatus{Name: claims[i], ResourceClaimName: &claims[i+1]})
		}
		return p
	}
	stopped := func(reason string) []metav1.Condition {
		return []metav1.Condition{{Type: v1alpha1.RelayStopped, Status: metav1.ConditionTrue, Reason: reason}}
	}
	for _, tc := range []struct {
		name string
		old  v1alpha1.RelayStatus
		uid  string
		pod  *corev1.Pod
		want string
	}{
		{name: "claim of another request", uid: relayUID(1), pod: pod(corev1.PodRunning, requestName, "c1", "other", "c2"), want: relayUID(1) + " c1"},
		{name: "succeeded", uid: relayUID(1), pod: pod(corev1.PodSucceeded), want: relayUID(1) + "  PodSucceeded"},
		{name: "failed, then deleted", old: v1alpha1.RelayStatus{PodUID: relayUID(1), Conditions: stopped("PodFailed")}, uid: relayUID(1), want: relayUID(1) + "  PodFailed"},
		{name: "not created, still no UID", old: v1alpha1.RelayStatus{Conditions: stopped("NotCreated")}, want: "  NotCreated"},
		{name: "another UID and claim later", old: v1alpha1.RelayStatus{PodUID: relayUID(1), ClaimName: "c1"}, uid: relayUID(2),
			pod: pod(corev1.PodRunning, requestName, "c2"), want: relayUID(1) + " c1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := relayStatus(tc.old, tc.uid, tc.pod)
			if s := summary(got); s != tc.want {
				t.Errorf("relayStatus(%s, %s, %+v) = %q, want %q", summary(tc.old), tc.uid, tc.pod, s, tc.want)
			}
			// A status that says the same must be equal, or it is written again.
			if summary(tc.old) == tc.want && !reflect.DeepEqual(got, tc.old) {
				t.Errorf("relayStatus(%+v) = %+v, want it unchanged", tc.old, got)
			}
		})
	}
}

// bind puts voip-ns1's Pod name on node worker, Pending with conditions.
func bind(t *testing.T, c kubernetes.Interface, name string, conditions ...corev1.PodCondition) {
	t.Helper()
	pods := c.CoreV1().Pods("voip-ns1")
	p, err := pods.Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p.Spec.NodeName = "worker"
	p.Status = corev1.PodStatus{Phase: corev1.PodPending, Conditions: conditions}
	if _, err := pods.Update(t.Context(), p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// A bound relay Pod whose sandbox is not ready for StartDeadline, as its
// claim is not prepared, is deleted,
// its UID recorded in the Relay's status, and the next Pod of the Relay
// created under the name relay-1.2.
func TestStartAborted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cluster(ledger(nil))
		objs := relaysOf(map[string]string{"relay-1": "", "relay-2": ""})
		var ev events
		r := NewRelays(c, objs, images, ev.warn, quiet)
		r.StartDeadline = 2 * time.Minute
		sync := func() {
			t.Helper()
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
		}
		sync()
		bind(t, c, "relay-1", corev1.PodCondition{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionFalse})
		bind(t, c, "relay-2", corev1.PodCondition{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionTrue})
		first := pods(t, c)["relay-1"]
		for range 4 {
			sync()
			time.Sleep(relayResync)
		}
		if got := pods(t, c); got["relay-1"] != first || len(ev) > 0 {
			t.Fatalf("Pods %q, events %q before the deadline, want relay-1 kept and no event", got, ev)
		}
		sync()
		sync()
		got := pods(t, c)
		uid, _, _ := strings.Cut(first, " ")
		if _, ok := got["relay-1"]; ok || got["relay-1.2"] == "" || got["relay-2"] == "" || !slices.Equal(ev, events{"RelayStartAborted"}) {
			t.Errorf("Pods %q, events %q at the deadline, want relay-1.2 for relay-1, relay-2 kept and RelayStartAborted", got, ev)
		}
		if a := objs.items[0].Status.AbortedPodUIDs; !slices.Equal(a, []string{uid}) || ledgerData(t, c)["relay-1.2"] == "" {
			t.Errorf("relay-1's aborted %q, ledger %q; want [%s] and relay-1.2 with its UID", a, ledgerData(t, c), uid)
		}
	})
}

// Start aborts a Pod whose deadline passed only if the API still has it
// unprepared: the informer's copy may be older.
func TestStartAbortReadsPod(t *testing.T) {
	ready := corev1.PodCondition{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionTrue}
	for name, tc := range map[string]struct {
		live    func(*corev1.Pod) (*corev1.Pod, error) // the API's answer
		abort   bool
		stopped string
	}{
		"unprepared": {live: func(p *corev1.Pod) (*corev1.Pod, error) { return p, nil }, abort: true},
		"prepared": {live: func(p *corev1.Pod) (*corev1.Pod, error) {
			p.Status.Conditions = append(p.Status.Conditions, ready)
			return p, nil
		}},
		"unreadable": {live: func(*corev1.Pod) (*corev1.Pod, error) { return nil, apierrors.NewServiceUnavailable("down") }},
		"gone": {live: func(p *corev1.Pod) (*corev1.Pod, error) {
			return nil, apierrors.NewNotFound(corev1.Resource("pods"), p.Name)
		}, stopped: "PodGone"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := cluster(ledger(nil))
				objs := relaysOf(map[string]string{"relay-1": ""})
				var ev events
				r := NewRelays(c, objs, images, ev.warn, quiet)
				r.StartDeadline = 2 * time.Minute
				var bound atomic.Pointer[corev1.Pod] // relay-1 once it is bound
				c.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
					p := bound.Load()
					if p == nil || a.(k8stesting.GetAction).GetName() != "relay-1" {
						return false, nil, nil
					}
					got, err := tc.live(p.DeepCopy())
					return true, got, err
				})
				ctx, cancel := context.WithCancel(t.Context())
				wait, err := r.Start(ctx, []string{"voip-ns1"})
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(relayResync)
				bind(t, c, "relay-1")
				p, err := c.CoreV1().Pods("voip-ns1").Get(t.Context(), "relay-1", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				bound.Store(p)
				time.Sleep(r.StartDeadline + 2*relayResync)
				cancel()
				wait()
				var want events
				if tc.abort {
					want = events{"RelayStartAborted"}
				}
				got := pods(t, c)
				if (got["relay-1"] == "") != tc.abort || (got["relay-1.2"] != "") != tc.abort || !slices.Equal(ev, want) || podActions(c, "delete") > 0 != tc.abort {
					t.Errorf("Pods %q, events %q, %d deletes; want relay-1 aborted %v", got, ev, podActions(c, "delete"), tc.abort)
				}
				reason := ""
				if s := meta.FindStatusCondition(objs.items[0].Status.Conditions, v1alpha1.RelayStopped); s != nil {
					reason = s.Reason
				}
				if reason != tc.stopped {
					t.Errorf("relay-1 Stopped with reason %q, want %q", reason, tc.stopped)
				}
			})
		})
	}
}

// A Pod whose sandbox gets ready right after the read that finds it
// unprepared is neither deleted nor recorded as aborted.
func TestStartAbortKeepsPodPreparedSinceRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cluster(ledger(nil))
		objs := relaysOf(map[string]string{"relay-1": ""})
		var ev events
		r := NewRelays(c, objs, images, ev.warn, quiet)
		r.StartDeadline = 2 * time.Minute
		n0 := testutil.ToFloat64(metrics.RelayStartsTimedOut)
		read := false
		for i := range 8 {
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				bind(t, c, "relay-1")
				c.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
					if read || a.(k8stesting.GetAction).GetName() != "relay-1" {
						return false, nil, nil
					}
					read = true
					o, err := c.Tracker().Get(a.GetResource(), a.GetNamespace(), "relay-1")
					if err != nil {
						return true, nil, err
					}
					p := o.(*corev1.Pod).DeepCopy()
					p.ResourceVersion = "prepared"
					p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionTrue}}
					return true, o, c.Tracker().Update(a.GetResource(), p, p.Namespace)
				})
			}
			time.Sleep(relayResync)
		}
		if !read {
			t.Fatal("relay-1 was not read at its deadline")
		}
		st, n := objs.items[0].Status, testutil.ToFloat64(metrics.RelayStartsTimedOut)-n0
		if got := pods(t, c); len(got) != 1 || got["relay-1"] == "" || len(st.AbortedPodUIDs) > 0 || len(ev) > 0 || n != 0 {
			t.Errorf("Pods %q, aborted %q, events %q, %v counted; want relay-1 alone, and no abort", got, st.AbortedPodUIDs, ev, n)
		}
	})
}

// A gap in the reports longer than the deadline, as while the API server
// is down, aborts no relay: it counts as one resync period.
func TestStartDeadlineShorterThanOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cluster(ledger(nil))
		var ev events
		r := NewRelays(c, relaysOf(map[string]string{"relay-1": ""}), images, ev.warn, quiet)
		r.StartDeadline = 45 * time.Second
		for _, gap := range []time.Duration{0, 0, 50 * time.Second} {
			time.Sleep(gap)
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
			if gap == 0 {
				bind(t, c, "relay-1")
			}
		}
		if _, ok := pods(t, c)["relay-1"]; !ok || len(ev) > 0 {
			t.Errorf("after 50 s without a report: relay-1 kept %v, events %q; want it kept and no event", ok, ev)
		}
	})
}

// Only a Pending Pod that is bound and not being deleted is aborted.
func TestStartNotAborted(t *testing.T) {
	for name, change := range map[string]func(*corev1.Pod){
		"unbound":  func(p *corev1.Pod) { p.Spec.NodeName = "" },
		"running":  func(p *corev1.Pod) { p.Status.Phase = corev1.PodRunning },
		"deleting": func(p *corev1.Pod) { p.DeletionTimestamp = new(metav1.Now()) },
	} {
		synctest.Test(t, func(t *testing.T) {
			c := cluster(ledger(nil))
			var ev events
			r := NewRelays(c, relaysOf(map[string]string{"relay-1": ""}), images, ev.warn, quiet)
			r.StartDeadline = 2 * time.Minute
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
			bind(t, c, "relay-1")
			p, err := c.CoreV1().Pods("voip-ns1").Get(t.Context(), "relay-1", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			change(p)
			if _, err := c.CoreV1().Pods("voip-ns1").Update(t.Context(), p, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			for range 6 {
				if err := r.sync(t.Context(), "voip-ns1"); err != nil {
					t.Fatal(err)
				}
				time.Sleep(relayResync)
			}
			if got := pods(t, c)["relay-1"]; !strings.HasPrefix(got, string(p.UID)+" ") || len(ev) > 0 {
				t.Errorf("%s for 3 minutes: Pod %q, events %q; want %s kept and no event", name, got, ev, p.UID)
			}
		})
	}
}

// An abort whose delete fails records nothing and is tried again. One whose
// status write is refused is recorded by a later sync, and counted once.
// The Relay's second Pod is aborted like the first, and both stay recorded.
func TestStartAbortedInSteps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cluster(ledger(nil))
		uuidPods(c, func() error { return nil })
		lost := errors.New("delete lost")
		c.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, runtime.Object, error) { return lost != nil, nil, lost })
		objs := relaysOf(map[string]string{"relay-1": ""})
		var ev events
		r := NewRelays(c, objs, images, ev.warn, quiet)
		r.StartDeadline = 2 * time.Minute
		n0 := testutil.ToFloat64(metrics.RelayStartsTimedOut)
		// wait syncs for two minutes and returns the last sync's error.
		wait := func() (err error) {
			for range 5 {
				err = r.sync(t.Context(), "voip-ns1")
				time.Sleep(relayResync)
			}
			return err
		}
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
		bind(t, c, "relay-1")
		claimed(t, c, "relay-1", "relay-1-claim")
		if err := r.sync(t.Context(), "voip-ns1"); err != nil || objs.items[0].Status.ClaimName != "relay-1-claim" {
			t.Fatalf("relay-1 bound: %v, status claim %q; want relay-1-claim", err, objs.items[0].Status.ClaimName)
		}
		// unrecorded checks an abort that failed with want.
		unrecorded := func(err, want error, kept bool) {
			t.Helper()
			got, st, n := pods(t, c), objs.items[0].Status, testutil.ToFloat64(metrics.RelayStartsTimedOut)-n0
			if !errors.Is(err, want) || (got["relay-1"] != "") != kept || len(st.AbortedPodUIDs) > 0 || st.PodUID != relayUID(201) || len(ev) > 0 || n != 0 {
				t.Fatalf("abort: %v, Pods %q, status %+v, events %q, %v counted; want %v, relay-1 kept %v and no abort recorded", err, got, st, ev, n, want, kept)
			}
		}
		unrecorded(wait(), lost, true)
		lost, objs.err = nil, errors.New("status refused")
		unrecorded(wait(), objs.err, false)
		objs.err = nil
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
		st := objs.items[0].Status
		if n := testutil.ToFloat64(metrics.RelayStartsTimedOut) - n0; !slices.Equal(st.AbortedPodUIDs, []string{relayUID(201)}) || st.PodUID != "" || st.ClaimName != "" || len(ev) != 1 || n != 1 {
			t.Fatalf("after the abort: status %+v, events %q, %v counted; want [%s] aborted, no Pod UID, no claim, and one of each", st, ev, n, relayUID(201))
		}
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
		bind(t, c, "relay-1.2")
		claimed(t, c, "relay-1.2", "relay-1.2-claim")
		if err := r.sync(t.Context(), "voip-ns1"); err != nil || objs.items[0].Status.ClaimName != "relay-1.2-claim" {
			t.Fatalf("relay-1.2 bound: %v, status claim %q; want relay-1.2-claim", err, objs.items[0].Status.ClaimName)
		}
		if err := wait(); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
		}
		st = objs.items[0].Status
		want := []string{relayUID(201), relayUID(202)}
		if got := pods(t, c); len(got) != 1 || got["relay-1.3"] == "" || !slices.Equal(st.AbortedPodUIDs, want) || st.PodUID != relayUID(203) || st.ClaimName != "" {
			t.Errorf("after the second abort: Pods %q, aborted %q, status Pod %q and claim %q; want relay-1.3, %q, %s and no claim",
				got, st.AbortedPodUIDs, st.PodUID, st.ClaimName, want, relayUID(203))
		}
		if n := testutil.ToFloat64(metrics.RelayStartsTimedOut) - n0; n != 2 {
			t.Errorf("%v aborts counted, want 2", n)
		}
	})
}

// A cancel during the delete of an abort does not keep it from the status.
func TestCancelKeepsAbortWhole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cluster(ledger(nil))
		objs := relaysOf(map[string]string{"relay-1": ""})
		r := NewRelays(c, objs, images, new(events).warn, quiet)
		r.StartDeadline = 2 * time.Minute
		ctx, cancel := context.WithCancel(t.Context())
		c.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, runtime.Object, error) { cancel(); return false, nil, nil })
		for i := 0; ctx.Err() == nil && i < 8; i++ {
			if err := r.sync(ctx, "voip-ns1"); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				bind(t, c, "relay-1")
			}
			time.Sleep(relayResync)
		}
		if a := objs.items[0].Status.AbortedPodUIDs; ctx.Err() == nil || len(a) != 1 {
			t.Errorf("deleted %v, aborted %q; want relay-1 deleted and recorded", ctx.Err() != nil, a)
		}
	})
}

// A Pod that its Relay's status records as aborted is deleted.
func TestRecordedAbortDeletesPod(t *testing.T) {
	c := cluster(ledger(nil))
	objs := relaysOf(map[string]string{"relay-1": ""})
	r := NewRelays(c, objs, images, new(events).warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	objs.items[0].Status = v1alpha1.RelayStatus{AbortedPodUIDs: []string{ledgerData(t, c)["relay-1"]}}
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if got := pods(t, c); len(got) != 1 || got["relay-1.2"] == "" {
		t.Errorf("Pods %q, want relay-1.2 alone", got)
	}
	for _, a := range c.Actions() {
		if del, ok := a.(k8stesting.DeleteActionImpl); ok {
			if p := del.DeleteOptions.Preconditions; p == nil || p.UID == nil || string(*p.UID) != objs.items[0].Status.AbortedPodUIDs[0] {
				t.Errorf("Pod deleted with preconditions %+v, want the UID of the aborted one", p)
			}
		}
	}
}

// A Relay whose every Pod stays unprepared is started MaxStarts times and
// then stopped: its next name is never admitted.
func TestStartAbortedStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cluster(ledger(nil))
		objs := relaysOf(map[string]string{"relay-1": ""})
		var ev events
		r := NewRelays(c, objs, images, ev.warn, quiet)
		r.StartDeadline, r.MaxStarts = 2*time.Minute, 3
		n0 := testutil.ToFloat64(metrics.RelayStartsTimedOut)
		// Each Pod is aborted at its sixth sync, so this spans four deadlines.
		for range 4 * 6 {
			if err := r.sync(t.Context(), "voip-ns1"); err != nil {
				t.Fatal(err)
			}
			for name := range pods(t, c) {
				bind(t, c, name)
			}
			time.Sleep(relayResync)
		}
		st := objs.items[0].Status
		stopped := meta.FindStatusCondition(st.Conditions, v1alpha1.RelayStopped)
		n := testutil.ToFloat64(metrics.RelayStartsTimedOut) - n0
		if stopped == nil || stopped.Reason != "StartAborted" || len(st.AbortedPodUIDs) != 3 || n != 3 {
			t.Errorf("Stopped %+v, aborted %q, %v counted; want reason StartAborted, three UIDs and 3", stopped, st.AbortedPodUIDs, n)
		}
		if _, ok := ledgerData(t, c)["relay-1.4"]; ok || len(pods(t, c)) > 0 || !slices.Equal(ev, events{"RelayStartAborted", "RelayStartAborted", "RelayStartAborted"}) {
			t.Errorf("ledger %q, Pods %q, events %q; want no relay-1.4, no Pod and three RelayStartAborted", ledgerData(t, c), pods(t, c), ev)
		}
	})
}

// claimed gives Pod name of voip-ns1 the claim claim for its relay request.
func claimed(t *testing.T, c kubernetes.Interface, name, claim string) {
	t.Helper()
	pods := c.CoreV1().Pods("voip-ns1")
	p, err := pods.Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p.Status.ResourceClaimStatuses = []corev1.PodResourceClaimStatus{{Name: requestName, ResourceClaimName: new(claim)}}
	if _, err := pods.Update(t.Context(), p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// podActions counts the requests of verb for Pods sent to c.
func podActions(c *fake.Clientset, verb string) int {
	n := 0
	for _, a := range c.Actions() {
		if a.Matches(verb, "pods") {
			n++
		}
	}
	return n
}

// Time without a report, as while the API server is down, does not count
// toward a Pod's deadline, and a StartDeadline of 0 aborts nothing.
func TestStartDeadlineWaitsAgain(t *testing.T) {
	for _, deadline := range []time.Duration{2 * time.Minute, 0} {
		synctest.Test(t, func(t *testing.T) {
			c := cluster(ledger(nil))
			r := NewRelays(c, relaysOf(map[string]string{"relay-1": ""}), images, new(events).warn, quiet)
			r.StartDeadline = deadline
			sync := func() {
				t.Helper()
				if err := r.sync(t.Context(), "voip-ns1"); err != nil {
					t.Fatal(err)
				}
			}
			sync()
			bind(t, c, "relay-1")
			sync()
			time.Sleep(5 * time.Minute)
			sync()
			if _, ok := pods(t, c)["relay-1"]; !ok {
				t.Fatalf("deadline %s: relay-1 deleted at the first report after 5 minutes without one", deadline)
			}
			for range 5 {
				time.Sleep(relayResync)
				sync()
			}
			if _, ok := pods(t, c)["relay-1"]; ok != (deadline == 0) {
				t.Errorf("deadline %s: relay-1 kept %v after 150 s of reports, want %v", deadline, ok, deadline == 0)
			}
		})
	}
}

// report writes a status that changed, and none before the Pod's Create.
func TestRelayStatusWritten(t *testing.T) {
	c := cluster(ledger(nil))
	refused := apierrors.NewForbidden(corev1.Resource("pods"), "relay-1", nil)
	uuidPods(c, func() error {
		if refused == nil {
			return nil
		}
		return refused
	})
	objs := new(fakeRelays)
	objs.add("relay-1")
	r := NewRelays(c, objs, images, new(events).warn, quiet)
	if err := r.sync(t.Context(), "voip-ns1"); err == nil || objs.writes != 0 {
		t.Fatalf("sync with the Create refused: %v and %d status writes, want an error and none", err, objs.writes)
	}
	refused = nil
	for range 3 {
		if err := r.sync(t.Context(), "voip-ns1"); err != nil {
			t.Fatal(err)
		}
	}
	if got := summary(objs.items[0].Status); got != relayUID(201)+" " || objs.writes != 1 {
		t.Errorf("status %q in %d writes, want Pod %s in one", got, objs.writes, relayUID(201))
	}
	// Another Pod of the name is not the relay's.
	pods := c.CoreV1().Pods("voip-ns1")
	p, err := pods.Get(t.Context(), "relay-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pods.Delete(t.Context(), "relay-1", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pods.Create(t.Context(), p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	objs.err = errors.New("status refused")
	if err := r.sync(t.Context(), "voip-ns1"); !errors.Is(err, objs.err) {
		t.Errorf("sync with the status write refused = %v, want %v", err, objs.err)
	}
	objs.err = nil
	if err := r.sync(t.Context(), "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	if got, want := summary(objs.items[0].Status), relayUID(201)+"  PodGone"; got != want {
		t.Errorf("status %q with a Pod %s of the name, want %q", got, relayUID(202), want)
	}
}
