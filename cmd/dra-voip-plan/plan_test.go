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
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// inventory copies the planner's test inventory into dir.
func inventory(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile("../../internal/plan/testdata/base-lab.json")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "inventory.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlanWritesOutput(t *testing.T) {
	d := t.TempDir()
	in, out := inventory(t, d), filepath.Join(d, "plan.json")
	var stdout, stderr bytes.Buffer
	if got := Main([]string{"plan", "-inventory", in, "-o", out}, &stdout, &stderr); got != 0 {
		t.Fatalf("exit %d, stderr %s", got, stderr.String())
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var o plan.Output
	if err := json.Unmarshal(b, &o); err != nil || o.Kind != "Plan" || len(o.Records) != 2 {
		t.Errorf("output %s: kind %q, %d records, %v; want Plan, 2 records", out, o.Kind, len(o.Records), err)
	}
	// A second run does not replace the first output.
	if got := Main([]string{"plan", "-inventory", in, "-o", out}, &stdout, &stderr); got != 1 {
		t.Errorf("second run: exit %d, want 1", got)
	}
}

func TestPlanRefusedWritesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		out     func(d, in string) string
		entries int // in the directory: the inventory and the symlinks
	}{
		"link to itself": {func(d, _ string) string { return symlink(t, "plan.json", filepath.Join(d, "plan.json")) }, 2},
		"loop with its parent": {func(d, _ string) string {
			return filepath.Join(symlink(t, filepath.Join(d, "loop"), filepath.Join(d, "loop")), "plan.json")
		}, 2},
		"the inventory": {func(_, in string) string { return in }, 1},
		"a collision": {func(d, in string) string {
			b, err := os.ReadFile(in)
			if err != nil {
				t.Fatal(err)
			}
			b = bytes.Replace(b, []byte(`"kamailioSetID": 2`), []byte(`"kamailioSetID": 1`), 1)
			if err := os.WriteFile(in, b, 0o600); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(d, "plan.json")
		}, 1},
	} {
		d := t.TempDir()
		in := inventory(t, d)
		out := tc.out(d, in)
		before, fi := read(t, in)
		var stdout, stderr bytes.Buffer
		if got := Main([]string{"plan", "-inventory", in, "-o", out}, &stdout, &stderr); got != 1 {
			t.Errorf("%s: exit %d, want 1", name, got)
		}
		if after, fi2 := read(t, in); !bytes.Equal(before, after) || !fi.ModTime().Equal(fi2.ModTime()) {
			t.Errorf("%s: the inventory changed", name)
		}
		if es, _ := os.ReadDir(d); len(es) != tc.entries {
			t.Errorf("%s: %d entries in the directory, want %d", name, len(es), tc.entries)
		}
	}
}

func read(t *testing.T, p string) ([]byte, os.FileInfo) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return b, fi
}

func symlink(t *testing.T, target, link string) string {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func TestMainAddBlock(t *testing.T) {
	d := t.TempDir()
	out := filepath.Join(d, "plan.json")
	var stdout, stderr bytes.Buffer
	if rc := Main([]string{"plan", "-inventory", inventory(t, d), "-o", out}, &stdout, &stderr); rc != 0 {
		t.Fatalf("plan: exit %d, stderr %s", rc, stderr.String())
	}
	enrolled := func() *fakeClient {
		return &fakeClient{created: []*plan.Record{{Name: "lab.10.77.0.11", Realm: "lab", LocalIP: "10.77.0.11", IPFamily: "IPv4",
			Owners: []plan.Owner{{MachineUUID: machine, NodeName: "worker-a", Incarnation: 1, Reason: "enroll"}}}}}
	}
	c := enrolled()
	connect(t, c)
	sets := ackedSets(t)
	stdout.Reset()
	args := []string{"add-block", "-plan", out, "-record", "lab.10.77.0.11", "-witness-source", "kamailio"}
	if rc := Main(args, &stdout, &stderr); rc != 0 {
		t.Fatalf("exit %d, stderr %s", rc, stderr.String())
	}
	if len(sets) != 4 {
		t.Errorf("%d SetAuthorities, want one for each of the 4 blocks", len(sets))
	}
	got := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.updated) != 1 || len(c.updated[0].Blocks) != 4 || len(got) != 10 ||
		got[0] != fmt.Sprintf("plan %s sha256 %x", out, sha256.Sum256(b)) ||
		got[1] != "added ep-0cb72c033ccec166614dd336 to lab.10.77.0.11" ||
		got[5] != "set-1 acknowledged revision 1, incarnation tok-1, read back Matched at 2026-12-14T00:00:00Z" ||
		!strings.Contains(got[9], "nft counters") {
		t.Errorf("updates %d, stdout %q; want the plan's hash, 4 blocks added, their sets' acknowledgements and the nft reminder", len(c.updated), got)
	}
	if rc := Main(with(args, 2, filepath.Join(d, "none.json")), &stdout, &stderr); rc != 1 {
		t.Errorf("no plan file: exit %d, want 1", rc)
	}
	if rc := Main(args[:3], &stdout, &stderr); rc != 2 {
		t.Errorf("no -record: exit %d, want 2", rc)
	}
	if rc := Main(args[:5], &stdout, &stderr); rc != 2 {
		t.Errorf("no -witness-source: exit %d, want 2", rc)
	}
	if rc := Main(with(args, 6, "sqlite"), &stdout, &stderr); rc != 2 {
		t.Errorf("-witness-source sqlite: exit %d, want 2", rc)
	}

	// Without Kamailio there are no sets to create.
	c = enrolled()
	connect(t, c)
	clear(sets)
	if rc := Main(with(args, 6, "none"), &stdout, &stderr); rc != 0 || len(c.updated) != 1 || len(sets) != 0 {
		t.Errorf("-witness-source none: exit %d, %d updates, %d sets, stderr %s; want the blocks without sets",
			rc, len(c.updated), len(sets), stderr.String())
	}
}

// add-block reads the set of each of 101 blocks twice. Under client-go's
// default limit of 5 requests a second that takes 39 s.
func TestAddBlockBurst(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var id int32
		if _, err := fmt.Sscanf(path.Base(r.URL.Path), "set-%d", &id); err != nil {
			_, _ = w.Write([]byte(`{"apiVersion":"dra.voip/v1alpha1","kind":"SetAuthorityList","items":[]}`))
			return
		}
		_ = json.NewEncoder(w).Encode(v1alpha1.SetAuthority{TypeMeta: metav1.TypeMeta{APIVersion: "dra.voip/v1alpha1", Kind: "SetAuthority"},
			Spec: v1alpha1.SetAuthoritySpec{SetID: id, Member: fmt.Sprintf("udp:10.77.0.11:%d", 25000+id), Revision: 1}, Status: acked(1)})
	}))
	t.Cleanup(srv.Close)
	d := t.TempDir()
	in, out, kubeconfig := inventory(t, d), filepath.Join(d, "plan.json"), filepath.Join(d, "kubeconfig")
	b, _ := read(t, in)
	var inv map[string]any
	if err := json.Unmarshal(b, &inv); err != nil {
		t.Fatal(err)
	}
	var blocks []any
	for i := range 101 {
		e := maps.Clone(inv["blocks"].([]any)[0].(map[string]any))
		e["mediaFirst"], e["mediaLast"], e["kamailioSetID"] = 20000+4*i, 20003+4*i, 1+i
		e["gateIngress"] = map[string]any{"transport": "UDP", "bindIP": "10.77.0.11", "port": 25001 + i}
		e["relayBackend"] = map[string]any{"transport": "TCP", "bindIP": "127.0.0.1", "port": 26001 + i}
		blocks = append(blocks, e)
	}
	inv["blocks"] = blocks
	b, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	for p, s := range map[string]string{in: string(b), kubeconfig: "clusters: [{name: c, cluster: {server: '" + srv.URL + "'}}]\n" +
		"contexts: [{name: c, context: {cluster: c}}]\ncurrent-context: c\n"} {
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	connect(t, &fakeClient{created: []*plan.Record{{Name: "lab.10.77.0.11", Realm: "lab", LocalIP: "10.77.0.11", IPFamily: "IPv4",
		Owners: []plan.Owner{{MachineUUID: machine, NodeName: "worker-a", Incarnation: 1, Reason: "enroll"}}}}})
	var stdout, stderr bytes.Buffer
	if rc := Main([]string{"plan", "-inventory", in, "-o", out}, &stdout, &stderr); rc != 0 {
		t.Fatalf("plan: exit %d, stderr %s", rc, stderr.String())
	}
	start := time.Now()
	rc := Main([]string{"add-block", "-plan", out, "-record", "lab.10.77.0.11", "-witness-source", "kamailio", "-kubeconfig", kubeconfig}, &stdout, &stderr)
	if d := time.Since(start); rc != 0 || d > 10*time.Second {
		t.Errorf("add-block of 101 blocks: exit %d after %v, want 0 within 10s; stderr %s", rc, d, stderr.String())
	}
}

// TestMainAddressPartitions gives a record its ranges and releases one.
func TestMainAddressPartitions(t *testing.T) {
	d := t.TempDir()
	out := filepath.Join(d, "plan.json")
	var stdout, stderr bytes.Buffer
	if rc := Main([]string{"plan", "-inventory", inventory(t, d), "-o", out}, &stdout, &stderr); rc != 0 {
		t.Fatalf("plan: exit %d, stderr %s", rc, stderr.String())
	}
	const rec = "lab.10.77.0.11"
	c := &fakeClient{created: []*plan.Record{{Name: rec, Realm: "lab", LocalIP: "10.77.0.11", IPFamily: "IPv4",
		Owners: []plan.Owner{{MachineUUID: machine, NodeName: "worker-a", Incarnation: 1, Reason: "enroll"}}}}}
	connect(t, c)
	parts := fakePartitions{}
	old := newPartitions
	t.Cleanup(func() { newPartitions = old })
	newPartitions = func(string) (plan.Partitions, error) { return parts, nil }

	add := []string{"add-block", "-plan", out, "-record", rec, "-witness-source", "none"}
	if rc := Main(append(add, "-revocation-ref", "ingress-1"), &stdout, &stderr); rc != 2 {
		t.Errorf("-revocation-ref alone: exit %d, want 2", rc)
	}
	// Another record had the ports of the first block.
	parts[rec] = &v1alpha1.AddressPartition{ObjectMeta: metav1.ObjectMeta{Name: rec}, Spec: v1alpha1.AddressPartitionSpec{
		Ranges: []v1alpha1.AddressRange{{First: 20000, Last: 20255, Record: "lab.10.77.0.12", Retired: true}}}}
	add = append(add, "-address-partitions")
	if rc := Main(add, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "-revocation-ref") {
		t.Errorf("without -revocation-ref: exit %d, stderr %s", rc, stderr.String())
	}
	if rc := Main(append(add, "-revocation-ref", "ingress-1"), &stdout, &stderr); rc != 0 {
		t.Fatalf("add-block: exit %d, stderr %s", rc, stderr.String())
	}
	got := parts[rec].Spec.Ranges
	if len(got) != 5 || got[1].Record != rec || got[1].RevocationRef != "ingress-1" || got[2].RevocationRef != "" {
		t.Errorf("ranges %+v, want one for each of the 4 blocks, the first with the reference", got)
	}

	c.created[0].Blocks = c.updated[0].Blocks
	release := []string{"release-range", "-record", rec, "-advertised-ip", "10.77.0.11", "-first", "20000"}
	if rc := Main(release, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "still has block") {
		t.Errorf("release-range of a block in use: exit %d, stderr %s", rc, stderr.String())
	}
	if rc := Main(release[:5], &stdout, &stderr); rc != 2 {
		t.Errorf("no -first: exit %d, want 2", rc)
	}
}

// fakePartitions holds AddressPartitions by name.
type fakePartitions map[string]*v1alpha1.AddressPartition

func (f fakePartitions) Get(_ context.Context, name string) (*v1alpha1.AddressPartition, error) {
	if f[name] == nil {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "addresspartitions"}, name)
	}
	return f[name].DeepCopy(), nil
}

func (f fakePartitions) Create(_ context.Context, ap *v1alpha1.AddressPartition) (*v1alpha1.AddressPartition, error) {
	f[ap.Name] = ap.DeepCopy()
	return ap, nil
}

func (f fakePartitions) Update(ctx context.Context, ap *v1alpha1.AddressPartition) (*v1alpha1.AddressPartition, error) {
	return f.Create(ctx, ap)
}

// ackedSets makes a store of SetAuthorities the cluster's, in which the
// Kamailio executor acknowledges each set as it is created.
func ackedSets(t *testing.T) fakeSets {
	f := fakeSets{}
	old := newSets
	t.Cleanup(func() { newSets = old })
	newSets = func(string) (plan.Sets, error) { return f, nil }
	return f
}

type fakeSets map[string]*v1alpha1.SetAuthority

func (f fakeSets) Get(_ context.Context, name string) (*v1alpha1.SetAuthority, error) {
	if f[name] == nil {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "setauthorities"}, name)
	}
	return f[name].DeepCopy(), nil
}

func (f fakeSets) Create(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	f[sa.Name] = sa.DeepCopy()
	f[sa.Name].Status = acked(sa.Spec.Revision)
	return sa, nil
}

func (f fakeSets) Update(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	f[sa.Name] = sa.DeepCopy()
	f[sa.Name].Status = acked(sa.Spec.Revision)
	return sa, nil
}

// acked is the executor's acknowledgement of revision rev.
func acked(rev int64) v1alpha1.SetAuthorityStatus {
	return v1alpha1.SetAuthorityStatus{Revision: rev, Incarnation: "tok-1", ReadBack: "Matched", Time: "2026-12-14T00:00:00Z"}
}

func (f fakeSets) List(context.Context, metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	l := &v1alpha1.SetAuthorityList{}
	for _, sa := range f {
		l.Items = append(l.Items, *sa.DeepCopy())
	}
	return l, nil
}
