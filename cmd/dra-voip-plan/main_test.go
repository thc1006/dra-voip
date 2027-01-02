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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const machine = "6f1c2a4e-9b3d-4e8a-a1f0-2c5d7e9b0a13"

type fakeClient struct {
	created, updated []*plan.Record
	gone             []string // EnrollReport messages
}

func (f *fakeClient) Get(_ context.Context, name string) (*plan.Record, error) {
	if len(f.created) == 0 {
		return nil, plan.ErrNotFound
	}
	r := *f.created[0]
	r.Owners, r.Blocks, r.Conflicts = slices.Clone(r.Owners), slices.Clone(r.Blocks), 2
	return &r, nil
}
func (f *fakeClient) List(context.Context) ([]*plan.Record, error) { return f.created, nil }
func (f *fakeClient) Update(_ context.Context, r *plan.Record) error {
	f.updated = append(f.updated, r)
	return nil
}
func (f *fakeClient) Create(_ context.Context, r *plan.Record) error {
	f.created = append(f.created, r)
	return nil
}
func (f *fakeClient) SystemUUID(context.Context, string) (string, error) { return machine, nil }
func (f *fakeClient) Reports(context.Context, string, string) ([]string, error) {
	return append([]string{endpoint.ReenrollReport("lab.10.77.0.11", machine, 3)}, f.gone...), nil
}
func (f *fakeClient) Claims(context.Context, string, []string) ([]string, []string, error) {
	return []string{"uid-1"}, nil, nil
}
func (f *fakeClient) Relays(context.Context) ([]v1alpha1.RelayEpoch, error) { return nil, nil }

// connect makes c the cluster and returns the kubeconfig of the last
// connection.
func connect(t *testing.T, c plan.Client) *string {
	old := newClient
	t.Cleanup(func() { newClient = old })
	kubeconfig := new(string)
	newClient = func(k string) (plan.Client, error) {
		*kubeconfig = k
		if c == nil {
			t.Error("connected to the cluster")
			return nil, errors.New("no client")
		}
		return c, nil
	}
	return kubeconfig
}

func TestKubeconfigFlag(t *testing.T) {
	c := &fakeClient{created: []*plan.Record{{Name: "lab.10.77.0.11",
		Owners: []plan.Owner{{MachineUUID: machine, NodeName: "w1", Incarnation: 1, Reason: "enroll"}}}}}
	for _, args := range [][]string{
		{"enroll", "-realm", "lab", "-ip", "10.77.0.12", "-node", "w2", "-machine-uuid-from", "file", "-source", uuidFile(t, machine), "-statement", "a new address"},
		{"reenroll", "-realm", "lab", "-ip", "10.77.0.11", "-node", "w1", "-machine-uuid", machine, "-incarnation", "3"},
	} {
		kubeconfig := connect(t, c)
		var stdout, stderr bytes.Buffer
		if rc := Main(append(args, "-kubeconfig", "/k"), &stdout, &stderr); rc != 0 || *kubeconfig != "/k" {
			t.Errorf("%s: exit %d, kubeconfig %q, stderr %q; want 0 and /k", args[0], rc, *kubeconfig, stderr.String())
		}
	}
}

func uuidFile(t *testing.T, uuid string) string {
	p := filepath.Join(t.TempDir(), "product_uuid")
	if err := os.WriteFile(p, []byte(uuid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// with returns a copy of args whose i-th element is v.
func with(args []string, i int, v string) []string {
	a := append([]string(nil), args...)
	a[i] = v
	return a
}

func TestMainUnknownSubcommand(t *testing.T) {
	connect(t, nil)
	file := uuidFile(t, machine)
	enroll := []string{"enroll", "-realm", "lab", "-ip", "10.77.0.11", "-node", "w1", "-machine-uuid-from", "file", "-source", file}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "usage: dra-voip-plan"},
		{[]string{"frobnicate"}, `unknown subcommand "frobnicate"`},
		{[]string{"-realm", "lab"}, `unknown subcommand "-realm"`},
		{enroll[:len(enroll)-2], "-source is required"},
		{enroll[:3], "-ip is required"},
		{append(enroll, "extra"), `unexpected argument "extra"`},
		{append(enroll, "-bogus"), "-bogus"},
		{append(enroll, "-incarnation", "-1"), "-incarnation -1 is negative"},
		{with(enroll, 4, "127.0.0.1"), `-ip "127.0.0.1": undecided/P-5`},
		{with(enroll, 4, "010.77.0.11"), `-ip "010.77.0.11"`},
		{with(enroll, 2, "Lab"), `-realm "Lab": undecided/D-16`},
		{[]string{"reenroll", "-realm", "lab", "-ip", "10.77.0.11", "-node", "w1", "-incarnation", "2"}, "-machine-uuid is required"},
		{[]string{"reenroll", "-realm", "lab", "-ip", "10.77.0.11", "-node", "w1", "-machine-uuid", machine}, "-incarnation 0 is below 1"},
		{[]string{"reenroll", "-realm", "lab", "-ip", "127.0.0.1", "-node", "w1", "-machine-uuid", machine, "-incarnation", "2"}, `-ip "127.0.0.1": undecided/P-5`},
		{[]string{"reenroll", "-realm", "lab.x", "-ip", "10.77.0.11", "-node", "w1", "-machine-uuid", machine, "-incarnation", "2"}, `-realm "lab.x": undecided/D-16`},
	} {
		var stdout, stderr bytes.Buffer
		rc := Main(tc.args, &stdout, &stderr)
		if rc != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) ||
			!strings.Contains(stderr.String(), "usage: dra-voip-plan") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", tc.args, rc, stdout.String(), stderr.String())
		}
	}
}

func TestMainEnroll(t *testing.T) {
	c := &fakeClient{gone: []string{endpoint.EnrollReport("lab.10.77.0.11", machine, 4)}}
	connect(t, c)
	var stdout, stderr bytes.Buffer
	args := []string{"enroll", "-realm", "lab", "-ip", "10.77.0.11", "-node", "w1",
		"-machine-uuid-from", "file", "-source", uuidFile(t, machine), "-incarnation", "4"}
	if rc := Main(args, &stdout, &stderr); rc != 0 || stdout.String() != "enrolled lab.10.77.0.11\n" || stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", rc, stdout.String(), stderr.String())
	}
	if len(c.created) != 1 {
		t.Fatalf("%d records created", len(c.created))
	}
	r, o := c.created[0], c.created[0].Owners[0]
	if r.Realm != "lab" || r.LocalIP != "10.77.0.11" || o.NodeName != "w1" || o.MachineUUID != machine ||
		o.Incarnation != 4 || o.Reason != "reenroll" {
		t.Errorf("record %+v", r)
	}

	args[len(args)-3] = uuidFile(t, "0d9e8f7a-6b5c-4d3e-8f2a-1b0c9d8e7f6a")
	stdout.Reset()
	if rc := Main(args, &stdout, &stderr); rc != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "systemUUID") {
		t.Errorf("other machine: exit %d, stdout %q, stderr %q", rc, stdout.String(), stderr.String())
	}
	if len(c.created) != 1 {
		t.Errorf("%d records created", len(c.created))
	}
}

// Without an incarnation, the record keeps the statement.
func TestMainEnrollStatement(t *testing.T) {
	c := &fakeClient{}
	connect(t, c)
	var stdout, stderr bytes.Buffer
	args := []string{"enroll", "-realm", "lab", "-ip", "10.77.0.12", "-node", "w1", "-machine-uuid-from", "file", "-source", uuidFile(t, machine)}
	if rc := Main(args, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "needs the statement") || len(c.created) != 0 {
		t.Errorf("no -statement: exit %d, stderr %q, %d records created", rc, stderr.String(), len(c.created))
	}
	if rc := Main(append(args, "-statement", "a new address"), &stdout, &stderr); rc != 0 || len(c.created) != 1 {
		t.Fatalf("exit %d, stderr %q, %d records created", rc, stderr.String(), len(c.created))
	}
	if o := c.created[0].Owners[0]; o.Reason != "enroll" || o.Incarnation != 1 || o.FencingRef != "a new address" {
		t.Errorf("owner %+v", o)
	}
}

func TestMainReenroll(t *testing.T) {
	c := &fakeClient{created: []*plan.Record{{Name: "lab.10.77.0.11", ConflictAck: 1,
		Owners: []plan.Owner{{MachineUUID: machine, NodeName: "w1", Incarnation: 1, Reason: "enroll"}}}}}
	connect(t, c)
	var stdout, stderr bytes.Buffer
	args := []string{"reenroll", "-realm", "lab", "-ip", "10.77.0.11", "-node", "w1", "-machine-uuid", machine, "-incarnation", "3"}
	want := "reenrolled lab.10.77.0.11: appended node w1 at incarnation 3; conflictAck 1 to 2 (1 conflicts acknowledged)\n"
	if rc := Main(args, &stdout, &stderr); rc != 0 || stdout.String() != want || stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", rc, stdout.String(), stderr.String())
	}
	if len(c.updated) != 1 || len(c.updated[0].Owners) != 2 || c.updated[0].ConflictAck != 2 {
		t.Fatalf("updates %+v", c.updated)
	}
	if o := c.updated[0].Owners[1]; o.MachineUUID != machine || o.NodeName != "w1" || o.Incarnation != 3 || o.Reason != "reenroll" {
		t.Errorf("owner %+v", o)
	}

	args[len(args)-1] = "1"
	stdout.Reset()
	if rc := Main(args, &stdout, &stderr); rc != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "later incarnation") {
		t.Errorf("incarnation 1: exit %d, stdout %q, stderr %q", rc, stdout.String(), stderr.String())
	}
}

// On another machine than the last owner's, the record keeps the fencing
// reference.
func TestMainReenrollFencingRef(t *testing.T) {
	c := &fakeClient{created: []*plan.Record{{Name: "lab.10.77.0.11",
		Owners: []plan.Owner{{MachineUUID: "another", NodeName: "w2", Incarnation: 1, Reason: "enroll"}}}}}
	connect(t, c)
	var stdout, stderr bytes.Buffer
	args := []string{"reenroll", "-realm", "lab", "-ip", "10.77.0.11", "-node", "w1", "-machine-uuid", machine, "-incarnation", "3"}
	if rc := Main(args, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "needs the reference") || len(c.updated) != 0 {
		t.Errorf("no -fencing-ref: exit %d, stderr %q, %d updates", rc, stderr.String(), len(c.updated))
	}
	if rc := Main(append(args, "-fencing-ref", "case-1"), &stdout, &stderr); rc != 0 || len(c.updated) != 1 {
		t.Fatalf("exit %d, stderr %q, %d updates", rc, stderr.String(), len(c.updated))
	}
	if o := c.updated[0].Owners[1]; o.FencingRef != "case-1" {
		t.Errorf("owner %+v, want the fencing reference case-1", o)
	}
}

func TestMainRetireAndAck(t *testing.T) {
	c := &fakeClient{created: []*plan.Record{{Name: "lab.10.77.0.11", ConflictAck: 1, Blocks: []v1alpha1.BlockEntry{{Name: "ep-1"}}}}}
	connect(t, c)
	var stdout, stderr bytes.Buffer
	if rc := Main([]string{"retire", "-record", "lab.10.77.0.11", "-block", "ep-1", "-witness-source", "none"}, &stdout, &stderr); rc != 0 ||
		stdout.String() != "retired block ep-1 of lab.10.77.0.11\n" || len(c.updated) != 1 || !c.updated[0].Blocks[0].Retired {
		t.Errorf("retire: exit %d, stdout %q, stderr %q, updates %+v", rc, stdout.String(), stderr.String(), c.updated)
	}
	stdout.Reset()
	want := "lab.10.77.0.11: conflictAck 1 to 2 (1 conflicts acknowledged)\n"
	if rc := Main([]string{"ack-conflicts", "-record", "lab.10.77.0.11"}, &stdout, &stderr); rc != 0 || stdout.String() != want ||
		len(c.updated) != 2 || c.updated[1].ConflictAck != 2 {
		t.Errorf("ack-conflicts: exit %d, stdout %q, stderr %q", rc, stdout.String(), stderr.String())
	}
}

func TestMainRetireDisablesSet(t *testing.T) {
	block := v1alpha1.BlockEntry{Name: "ep-1", KamailioSetID: 7, Retired: true,
		GateIngress: v1alpha1.ListenerSpec{Transport: "UDP", BindIP: "10.77.0.11", Port: 25001}}
	c := &fakeClient{created: []*plan.Record{{Name: "lab.10.77.0.11", Blocks: []v1alpha1.BlockEntry{block}}}}
	connect(t, c)
	sets := ackedSets(t)
	sets["set-7"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:10.77.0.11:25001", Revision: 1}}
	args := []string{"retire", "-record", "lab.10.77.0.11", "-block", "ep-1", "-witness-source", "kamailio"}
	var stdout, stderr bytes.Buffer
	want := "was retired already: block ep-1 of lab.10.77.0.11\n" +
		"the set of block ep-1 stays enabled until its node reports the block Retired; run retire again then\n"
	if rc := Main(args, &stdout, &stderr); rc != 0 || stdout.String() != want || sets["set-7"].Spec.Disabled {
		t.Errorf("not Retired: exit %d, stdout %q, stderr %q; want %q and the set enabled", rc, stdout.String(), stderr.String(), want)
	}

	c.created[0].RetiredClean = map[string]bool{"ep-1": true}
	stdout.Reset()
	want = "was retired already: block ep-1 of lab.10.77.0.11\ndisabled the set of block ep-1\n"
	if rc := Main(args, &stdout, &stderr); rc != 0 || stdout.String() != want || !sets["set-7"].Spec.Disabled {
		t.Errorf("Retired: exit %d, stdout %q, stderr %q; want %q and the set disabled", rc, stdout.String(), stderr.String(), want)
	}
	stdout.Reset()
	want = "was retired already: block ep-1 of lab.10.77.0.11\nthe set of block ep-1 was disabled already\n"
	if rc := Main(args, &stdout, &stderr); rc != 0 || stdout.String() != want {
		t.Errorf("again: exit %d, stdout %q, stderr %q; want %q", rc, stdout.String(), stderr.String(), want)
	}
	if rc := Main(args[:5], &stdout, &stderr); rc != 2 {
		t.Errorf("no -witness-source: exit %d, want 2", rc)
	}
}

func TestMainTransfer(t *testing.T) {
	c := &fakeClient{created: []*plan.Record{{Name: "lab.10.77.0.11",
		Owners: []plan.Owner{{MachineUUID: machine, NodeName: "w1", Incarnation: 3, Reason: "reenroll"}}}}}
	connect(t, c)
	var stdout, stderr bytes.Buffer
	args := []string{"transfer", "-realm", "lab", "-ip", "10.77.0.11", "-node", "w1", "-machine-uuid", machine, "-statement", "no other copy"}
	want := "transferred lab.10.77.0.11 to node w1; conflictAck 0 to 2 (2 conflicts acknowledged)\n"
	if rc := Main(args, &stdout, &stderr); rc != 0 || stdout.String() != want {
		t.Fatalf("exit %d, stdout %q, stderr %q", rc, stdout.String(), stderr.String())
	}
	if o := c.updated[0].Owners[1]; o.Reason != "transfer" || o.FencingRef != "no other copy" || o.RetiredClaimUIDs[0] != "uid-1" {
		t.Errorf("owner %+v", o)
	}
	if rc := Main(args[:len(args)-2], &stdout, &stderr); rc != 2 {
		t.Errorf("no -statement: exit %d, want 2", rc)
	}
}

// fakeReleases holds the HolderReleases by name.
type fakeReleases map[string]*v1alpha1.HolderRelease

func (f fakeReleases) Create(_ context.Context, hr *v1alpha1.HolderRelease) (*v1alpha1.HolderRelease, error) {
	if f[hr.Name] != nil {
		return nil, apierrors.NewAlreadyExists(schema.GroupResource{Group: "dra.voip", Resource: "holderreleases"}, hr.Name)
	}
	f[hr.Name] = hr
	return hr, nil
}

func (f fakeReleases) Get(_ context.Context, name string) (*v1alpha1.HolderRelease, error) {
	return f[name], nil
}

func TestMainClearHolder(t *testing.T) {
	f := fakeReleases{}
	old := newReleases
	t.Cleanup(func() { newReleases = old })
	newReleases = func(string) (releases, error) { return f, nil }
	const block, uid = "ep-0cb72c033ccec166614dd336", "5f0c3c2e-7c1e-4bb4-9d7e-3a0e1b2c4d5e"
	args := []string{"clear-holder", "-node", "worker-a", "-block", block, "-claim-uid", uid}
	name := v1alpha1.HolderReleaseName("worker-a", block, uid)
	noResult := "HolderRelease " + name + " asks dra-voip-node on worker-a to clear claim " + uid + " from block " + block + "; no result yet\n"
	for _, c := range []struct {
		name   string
		status v1alpha1.HolderReleaseStatus
		rc     int
		want   string
	}{
		{"created", v1alpha1.HolderReleaseStatus{}, 0, noResult},
		{"found again", v1alpha1.HolderReleaseStatus{}, 0, noResult},
		{"cleared", v1alpha1.HolderReleaseStatus{Result: "Cleared"}, 0, "HolderRelease " + name +
			": dra-voip-node on worker-a cleared claim " + uid + " from block " + block + "\n"},
		{"refused", v1alpha1.HolderReleaseStatus{Result: "Refused", Reason: "the claim is still in the API"}, 1,
			"dra-voip-plan clear-holder: HolderRelease " + name + ": Refused: the claim is still in the API; delete it to ask again\n"},
	} {
		if hr := f[name]; hr != nil {
			hr.Status = c.status
		}
		var stdout, stderr bytes.Buffer
		rc := Main(args, &stdout, &stderr)
		if got := stdout.String() + stderr.String(); rc != c.rc || got != c.want {
			t.Errorf("%s: exit %d, output %q; want %d, %q", c.name, rc, got, c.rc, c.want)
		}
	}
	if hr := f[name]; len(f) != 1 || hr.Spec != (v1alpha1.HolderReleaseSpec{Node: "worker-a", Block: block, ClaimUID: uid}) {
		t.Errorf("requests %+v", f)
	}

	f[name].Spec.ClaimUID = "other"
	var stdout, stderr bytes.Buffer
	if rc := Main(args, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "asks for claim other") {
		t.Errorf("another claim's request: exit %d, stdout %q, stderr %q", rc, stdout.String(), stderr.String())
	}
	if rc := Main(args[:5], &stdout, &stderr); rc != 2 || !strings.Contains(stderr.String(), "-claim-uid is required") {
		t.Errorf("no -claim-uid: exit %d, stderr %q", rc, stderr.String())
	}
	stderr.Reset()
	if rc := Main(with(args, 4, "ep-1"), &stdout, &stderr); rc != 2 || !strings.Contains(stderr.String(), `-block "ep-1" is not a device name`) {
		t.Errorf("bad -block: exit %d, stderr %q", rc, stderr.String())
	}
	if len(f) != 1 {
		t.Errorf("%d requests after the usage errors, want 1", len(f))
	}
}
