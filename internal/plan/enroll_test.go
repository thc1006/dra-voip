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

package plan

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const (
	uuidA = "6f1c2a4e-9b3d-4e8a-a1f0-2c5d7e9b0a13"
	uuidB = "0d9e8f7a-6b5c-4d3e-8f2a-1b0c9d8e7f6a"
)

var errDown = errors.New("the API server is down")

// fakeClient keeps records in memory; meddle, when set, runs before each
// write as another writer would.
type fakeClient struct {
	records map[string]*Record
	system  map[string]string
	rv      int
	creates int
	updates int
	meddle  func(*fakeClient)
	lost    int // this many updates take effect but fail
	// Claims returns uids and pods and records its arguments in claimsOf.
	uids, pods, claimsOf []string
	reports              map[string][]string // ReenrollNeeded messages by node
	relays               []v1alpha1.RelayEpoch
	// Call number downAt, from 1, of the method down fails with errDown.
	down   string
	downAt int
}

func newFake() *fakeClient {
	return &fakeClient{records: map[string]*Record{}, system: map[string]string{"w1": uuidA}}
}

func clone(r *Record) *Record {
	c := *r
	c.Finalizers = slices.Clone(r.Finalizers)
	c.Owners = slices.Clone(r.Owners)
	c.Blocks = slices.Clone(r.Blocks)
	return &c
}

func (f *fakeClient) put(r *Record) {
	f.rv++
	r.ResourceVersion = strconv.Itoa(f.rv)
	f.records[r.Name] = clone(r)
}

func (f *fakeClient) fails(method string) error {
	if method != f.down {
		return nil
	}
	if f.downAt--; f.downAt != 0 {
		return nil
	}
	return errDown
}

func (f *fakeClient) Get(_ context.Context, name string) (*Record, error) {
	if err := f.fails("Get"); err != nil {
		return nil, err
	}
	r, ok := f.records[name]
	if !ok {
		return nil, ErrNotFound
	}
	return clone(r), nil
}

func (f *fakeClient) List(context.Context) ([]*Record, error) {
	if err := f.fails("List"); err != nil {
		return nil, err
	}
	var rs []*Record
	for _, name := range slices.Sorted(maps.Keys(f.records)) {
		rs = append(rs, clone(f.records[name]))
	}
	return rs, nil
}

func (f *fakeClient) Create(_ context.Context, r *Record) error {
	if err := f.fails("Create"); err != nil {
		return err
	}
	f.creates++
	if f.meddle != nil {
		f.meddle(f)
	}
	if _, ok := f.records[r.Name]; ok {
		return ErrExists
	}
	f.put(clone(r))
	return nil
}

func (f *fakeClient) Update(_ context.Context, r *Record) error {
	if err := f.fails("Update"); err != nil {
		return err
	}
	f.updates++
	if f.meddle != nil {
		f.meddle(f)
	}
	old, ok := f.records[r.Name]
	if !ok || old.ResourceVersion != r.ResourceVersion {
		return ErrConflict
	}
	n := clone(old)
	n.Owners, n.ConflictAck, n.Blocks = slices.Clone(r.Owners), r.ConflictAck, slices.Clone(r.Blocks)
	f.put(n)
	if f.lost > 0 {
		f.lost--
		return errors.New("reply lost")
	}
	return nil
}

func (f *fakeClient) Claims(_ context.Context, node string, blocks []string) ([]string, []string, error) {
	if err := f.fails("Claims"); err != nil {
		return nil, nil, err
	}
	f.claimsOf = append(f.claimsOf, node+" "+strings.Join(blocks, ","))
	return f.uids, f.pods, nil
}

func (f *fakeClient) Relays(context.Context) ([]v1alpha1.RelayEpoch, error) {
	return f.relays, f.fails("Relays")
}

func (f *fakeClient) SystemUUID(_ context.Context, node string) (string, error) {
	if err := f.fails("SystemUUID"); err != nil {
		return "", err
	}
	return f.system[node], nil
}

func (f *fakeClient) Reports(_ context.Context, node, reason string) ([]string, error) {
	if err := f.fails("Reports"); err != nil {
		return nil, err
	}
	if reason != endpoint.ReenrollReason {
		return nil, nil
	}
	if node != "" {
		return f.reports[node], nil
	}
	var all []string
	for _, n := range slices.Sorted(maps.Keys(f.reports)) {
		all = append(all, f.reports[n]...)
	}
	return all, nil
}

// report makes o's node report o's machine UUID and incarnation.
func (f *fakeClient) report(o ReenrollOptions) {
	if f.reports == nil {
		f.reports = map[string][]string{}
	}
	f.reports[o.Node] = append(f.reports[o.Node], endpoint.ReenrollReport(o.Realm+"."+o.LocalIP, o.MachineUUID, o.Incarnation))
}

func opts(uuid string) EnrollOptions {
	return EnrollOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "w1", MachineUUID: uuid, Statement: "a new address"}
}

func TestEnrollChecksMachine(t *testing.T) {
	for _, tc := range []struct {
		name, uuid, system string
		ok                 bool
	}{
		{"agrees", uuidA, uuidA, true},
		{"differs", uuidA, uuidB, false},
		{"node has no systemUUID", uuidA, "", false},
		{"node reports uppercase", uuidA, strings.ToUpper(uuidA), false},
		{"both uppercase", strings.ToUpper(uuidA), strings.ToUpper(uuidA), false},
		{"not a UUID", "lab-w1", "lab-w1", false},
	} {
		c := newFake()
		c.system["w1"], c.system["w2"] = tc.system, tc.uuid
		err := Enroll(t.Context(), c, opts(tc.uuid))
		if (err == nil) != tc.ok || c.creates != len(c.records) || (c.creates == 1) != tc.ok {
			t.Errorf("%s: err %v, %d creates", tc.name, err, c.creates)
		}
	}
}

// localNotUTC sets time.Local to a zone other than UTC, so that a time
// written in local time cannot pass for UTC.
func localNotUTC(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("UTC+8", 8*3600)
	t.Cleanup(func() { time.Local = old })
}

func TestEnrollRecord(t *testing.T) {
	localNotUTC(t)
	for _, inc := range []int64{0, 1, 3} {
		c := newFake()
		o := opts(uuidA)
		o.Incarnation = inc
		if inc > 0 {
			c.reports = map[string][]string{"w1": {endpoint.EnrollReport("lab.10.77.0.11", uuidA, inc)}}
		}
		before := time.Now()
		if err := Enroll(t.Context(), c, o); err != nil {
			t.Fatal(err)
		}
		after := time.Now()
		r := c.records["lab.10.77.0.11"]
		if r == nil || r.Realm != "lab" || r.LocalIP != "10.77.0.11" || r.IPFamily != "IPv4" ||
			!slices.Equal(r.Finalizers, []string{Finalizer}) || r.ConflictAck != 0 || len(r.Owners) != 1 {
			t.Fatalf("incarnation %d: record %+v", inc, r)
		}
		want := Owner{MachineUUID: uuidA, NodeName: "w1", Incarnation: 1, Reason: "enroll", FencingRef: "a new address"}
		if inc > 0 {
			want.Incarnation, want.Reason = inc, "reenroll"
		}
		got := r.Owners[0]
		at, err := time.Parse(time.RFC3339Nano, got.At)
		if err != nil || at.Before(before) || at.After(after) || !strings.HasSuffix(got.At, "Z") {
			t.Errorf("incarnation %d: at %q", inc, got.At)
		}
		got.At = ""
		if !reflect.DeepEqual(got, want) {
			t.Errorf("incarnation %d: owner %+v, want %+v", inc, got, want)
		}
	}
	o := opts(uuidA)
	o.Incarnation = -1
	if err := Enroll(t.Context(), newFake(), o); err == nil {
		t.Error("incarnation -1 accepted")
	}
}

// Only an enroll with the incarnation that a node reports does without the
// statement.
func TestEnrollNeedsStatement(t *testing.T) {
	for _, inc := range []int64{0, 3} {
		c := newFake()
		c.reports = map[string][]string{"w1": {endpoint.EnrollReport("lab.10.77.0.12", uuidA, 3)}}
		o := opts(uuidA)
		o.Incarnation, o.Statement = inc, ""
		if inc > 0 {
			o.LocalIP = "10.77.0.12"
		}
		err := Enroll(t.Context(), c, o)
		if ok := inc > 0; (err == nil) != ok || (c.creates == 1) != ok {
			t.Errorf("incarnation %d: %v, %d creates; want ok %t", inc, err, c.creates, ok)
		}
		if inc == 0 && (err == nil || !strings.Contains(err.Error(), "needs the statement")) {
			t.Errorf("incarnation 0: %v, want an error that asks for the statement", err)
		}
	}
}

// While a node reports a record, an enroll without an incarnation creates
// nothing, whichever node reports it, and names the incarnation. Nor does it
// when the Events cannot be listed.
func TestEnrollReportedGone(t *testing.T) {
	for _, tc := range []struct {
		name, node, record string
		ok                 bool
	}{
		{"another node", "w2", "lab.10.77.0.11", false},
		{"the same node", "w1", "lab.10.77.0.11", false},
		{"another record", "w2", "lab.10.77.0.12", true},
	} {
		c := newFake()
		c.reports = map[string][]string{tc.node: {endpoint.EnrollReport("lab.10.77.0.99", uuidB, 1), endpoint.EnrollReport(tc.record, uuidB, 3)}}
		err := Enroll(t.Context(), c, opts(uuidA))
		if (err == nil) != tc.ok || (c.creates == 1) != tc.ok {
			t.Errorf("%s: err %v, %d creates; want ok %t", tc.name, err, c.creates, tc.ok)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), "incarnation 3")) {
			t.Errorf("%s: error %v does not name incarnation 3", tc.name, err)
		}
	}
	c := newFake()
	c.down, c.downAt = "Reports", 1
	if err := Enroll(t.Context(), c, opts(uuidA)); !errors.Is(err, errDown) || c.creates != 0 {
		t.Errorf("Events not listed: err %v, %d creates; want %v and none", err, c.creates, errDown)
	}
}

// Enroll gives a record an incarnation only when its node reported it
// gone with that incarnation, and creates nothing otherwise.
func TestEnrollChecksReport(t *testing.T) {
	for _, tc := range []struct {
		name, report string
		ok           bool
	}{
		{"reported", endpoint.EnrollReport("lab.10.77.0.11", uuidA, 3), true},
		{"another incarnation", endpoint.EnrollReport("lab.10.77.0.11", uuidA, 2), false},
		{"another record", endpoint.EnrollReport("lab.10.77.0.12", uuidA, 3), false},
		{"an older owner", endpoint.ReenrollReport("lab.10.77.0.11", uuidA, 3), false},
	} {
		c := newFake()
		c.reports = map[string][]string{"w1": {tc.report}}
		o := opts(uuidA)
		o.Incarnation = 3
		err := Enroll(t.Context(), c, o)
		if (err == nil) != tc.ok || (c.creates == 1) != tc.ok {
			t.Errorf("%s: err %v, %d creates", tc.name, err, c.creates)
		}
	}
}

// Run again after its create succeeded unseen, an enroll with an
// incarnation succeeds once the node's reports are gone, as they are
// when the node serves the record and its Events expire. It writes
// nothing, and fails unless the record's one owner is the one it makes.
func TestEnrollAgainWithoutReport(t *testing.T) {
	mine := Owner{MachineUUID: uuidA, NodeName: "w1", Incarnation: 3, Reason: "reenroll"}
	changed := func(change func(*Owner)) []Owner {
		o := mine
		change(&o)
		return []Owner{o}
	}
	for _, tc := range []struct {
		name        string
		owners      []Owner
		incarnation int64
		ok          bool
	}{
		{"the same owner", []Owner{mine}, 3, true},
		{"another incarnation", []Owner{mine}, 4, false},
		{"another machine", changed(func(o *Owner) { o.MachineUUID = uuidB }), 3, false},
		{"another node", changed(func(o *Owner) { o.NodeName = "w2" }), 3, false},
		{"a later owner", []Owner{mine, {MachineUUID: uuidB, NodeName: "w3", Incarnation: 4, Reason: "transfer", FencingRef: "t-1"}}, 3, false},
	} {
		c := newFake()
		c.put(&Record{Name: "lab.10.77.0.11", Owners: tc.owners})
		o := opts(uuidA)
		o.Incarnation = tc.incarnation
		if err := Enroll(t.Context(), c, o); (err == nil) != tc.ok || c.creates != 0 || c.updates != 0 {
			t.Errorf("%s: err %v, %d creates, %d updates; want ok %t and no write", tc.name, err, c.creates, c.updates, tc.ok)
		}
	}
}

func TestEnrollRVChanged(t *testing.T) {
	mine := Owner{MachineUUID: uuidA, NodeName: "w1", Incarnation: 1, Reason: "enroll", At: "2026-12-07T00:00:00Z"}
	for _, tc := range []struct {
		name   string
		change func(*Owner)
		owners int
		ok     bool
	}{
		{"created by the same enroll", func(*Owner) {}, 1, true},
		{"created for another machine", func(o *Owner) { o.MachineUUID = uuidB }, 1, false},
		{"created for another node", func(o *Owner) { o.NodeName = "w2" }, 1, false},
		{"created with another incarnation", func(o *Owner) { o.Incarnation = 2 }, 1, false},
		{"created by a reenroll", func(o *Owner) { o.Reason = "reenroll" }, 1, false},
		{"created and transferred", func(*Owner) {}, 2, false},
		{"created with no owner", func(*Owner) {}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := mine
			tc.change(&o)
			owners := slices.Repeat([]Owner{o}, min(tc.owners, 1))
			if tc.owners == 2 {
				owners = append(owners, Owner{MachineUUID: uuidB, NodeName: "w3", Incarnation: 2, Reason: "transfer", FencingRef: "t-1"})
			}
			meantime := &Record{Name: "lab.10.77.0.11", Owners: owners}
			c := newFake()
			c.meddle = func(f *fakeClient) {
				if f.records[meantime.Name] == nil {
					f.put(clone(meantime))
				}
			}
			err := Enroll(t.Context(), c, opts(uuidA))
			if (err == nil) != tc.ok || c.creates != 1 || c.updates != 0 {
				t.Fatalf("err %v, %d creates, %d updates", err, c.creates, c.updates)
			}
			if tc.owners > 0 && !tc.ok && !strings.Contains(err.Error(), "node "+owners[len(owners)-1].NodeName) {
				t.Errorf("error %q does not name the owner found", err)
			}
			if got := c.records[meantime.Name].Owners; !reflect.DeepEqual(got, meantime.Owners) {
				t.Errorf("record changed to %+v", got)
			}
		})
	}
}

const eo = "lab.10.77.0.11"

// enrolled stores a record whose owners are A on w1, then B on w2 by
// transfer.
func enrolled(c *fakeClient, conflicts int64) {
	c.put(&Record{Name: eo, ConflictAck: 1, Conflicts: conflicts, Owners: []Owner{
		{MachineUUID: uuidA, NodeName: "w1", Incarnation: 1, Reason: "enroll"},
		{MachineUUID: uuidB, NodeName: "w2", Incarnation: 2, Reason: "transfer", FencingRef: "t-1"},
	}})
}

func reported(uuid, node string, inc int64) ReenrollOptions {
	return ReenrollOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: node, MachineUUID: uuid, Incarnation: inc, FencingRef: "t-2"}
}

// A reenroll takes a record from another machine only with the reference of
// that machine's fencing, and names the machine otherwise.
func TestReenrollNeedsFencingRef(t *testing.T) {
	for _, tc := range []struct {
		name, uuid, node, ref string
		ok                    bool
	}{
		{"another machine", uuidA, "w1", "", false},
		{"another machine on the same node", uuidA, "w2", "", false},
		{"another machine, fenced", uuidA, "w1", "t-2", true},
		{"the same machine", uuidB, "w2", "", true},
	} {
		c := newFake()
		c.system = map[string]string{tc.node: tc.uuid}
		enrolled(c, 3)
		o := reported(tc.uuid, tc.node, 5)
		o.FencingRef = tc.ref
		c.report(o)
		_, err := Reenroll(t.Context(), c, o)
		r := c.records[eo]
		if (err == nil) != tc.ok || (c.updates == 1) != tc.ok || tc.ok && r.Owners[2].FencingRef != tc.ref {
			t.Errorf("%s: %v, %d updates, owners %+v; want ok %t", tc.name, err, c.updates, r.Owners, tc.ok)
		}
		if want := "node w2 (machine " + uuidB + ", incarnation 2)"; !tc.ok && (err == nil || !strings.Contains(err.Error(), want) || r.ConflictAck != 1) {
			t.Errorf("%s: %v, conflictAck %d; want an error with %q and 1", tc.name, err, r.ConflictAck, want)
		}
	}
}

func TestReenrollWritesConflictAck(t *testing.T) {
	localNotUTC(t)
	for _, tc := range []struct {
		name string
		o    ReenrollOptions
		ok   bool
	}{
		{"a later incarnation", reported(uuidA, "w1", 5), true},
		{"the last owner, a transfer, again", reported(uuidB, "w2", 2), false},
		{"an earlier incarnation", reported(uuidA, "w1", 1), false},
		{"the same incarnation on another node", reported(uuidB, "w1", 2), false},
		{"the same incarnation of another machine", reported(uuidA, "w2", 2), false},
		{"incarnation 0", reported(uuidB, "w2", 0), false},
	} {
		c := newFake()
		c.system = map[string]string{tc.o.Node: tc.o.MachineUUID}
		c.report(tc.o)
		enrolled(c, 3)
		before := time.Now()
		a, err := Reenroll(t.Context(), c, tc.o)
		r := c.records[eo]
		if (err == nil) != tc.ok || c.updates != len(r.Owners)-2 || (len(r.Owners) == 3) != tc.ok ||
			tc.ok && a != (Ack{Appended: true, From: 1, To: 3}) {
			t.Fatalf("%s: err %v, ack %+v, %d updates, owners %+v", tc.name, err, a, c.updates, r.Owners)
		}
		if !tc.ok {
			continue
		}
		got := r.Owners[2]
		at, err := time.Parse(time.RFC3339Nano, got.At)
		if err != nil || at.Before(before) || !strings.HasSuffix(got.At, "Z") {
			t.Errorf("%s: at %q", tc.name, got.At)
		}
		got.At = ""
		want := Owner{MachineUUID: tc.o.MachineUUID, NodeName: tc.o.Node, Incarnation: tc.o.Incarnation, Reason: "reenroll", FencingRef: "t-2"}
		if !reflect.DeepEqual(got, want) || r.ConflictAck != 3 || r.Conflicts != 3 {
			t.Errorf("%s: owner %+v, conflictAck %d of %d", tc.name, got, r.ConflictAck, r.Conflicts)
		}
	}
}

func TestReenrollRefusesBeforeWriting(t *testing.T) {
	c := newFake()
	c.system["w2"] = uuidA
	enrolled(c, 3)
	c.put(&Record{Name: "lab.10.77.0.13"})
	for _, o := range []ReenrollOptions{
		reported(uuidB, "w2", 3),
		reported("lab-w1", "w1", 3),
		{Realm: "lab", LocalIP: "10.77.0.12", Node: "w1", MachineUUID: uuidA, Incarnation: 3},
		{Realm: "lab", LocalIP: "10.77.0.13", Node: "w1", MachineUUID: uuidA, Incarnation: 0},
	} {
		if _, err := Reenroll(t.Context(), c, o); err == nil || c.updates != 0 {
			t.Errorf("%+v: err %v, %d updates", o, err, c.updates)
		}
	}
}

func TestReenrollRVChanged(t *testing.T) {
	for _, tc := range []struct {
		name    string
		meddle  func(*Record)
		ok      bool
		owners  int
		ack     int64
		updates int
	}{
		{"status written", func(*Record) {}, true, 3, 3, 2},
		{"conflict added", func(r *Record) { r.Conflicts++ }, false, 2, 1, 1},
		{"transferred", func(r *Record) {
			r.Owners = append(r.Owners, Owner{MachineUUID: uuidB, NodeName: "w2", Incarnation: 6, Reason: "transfer", FencingRef: "t-2"})
		}, false, 3, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFake()
			c.report(reported(uuidA, "w1", 5))
			enrolled(c, 3)
			c.meddle = func(f *fakeClient) {
				if f.updates == 1 {
					r := clone(f.records[eo])
					tc.meddle(r)
					f.put(r)
				}
			}
			_, err := Reenroll(t.Context(), c, reported(uuidA, "w1", 5))
			r := c.records[eo]
			if (err == nil) != tc.ok || c.updates != tc.updates || len(r.Owners) != tc.owners || r.ConflictAck != tc.ack {
				t.Fatalf("err %v, %d updates, conflictAck %d, owners %+v", err, c.updates, r.ConflictAck, r.Owners)
			}
			if last := r.Owners[len(r.Owners)-1]; tc.ok && (last.Incarnation != 5 || last.Reason != "reenroll") {
				t.Errorf("last owner %+v", last)
			}
		})
	}
}

func TestReenrollAgainAppendsNothing(t *testing.T) {
	for _, lost := range []int{0, 1} {
		c := newFake()
		c.report(reported(uuidA, "w1", 5))
		enrolled(c, 3)
		c.lost = lost
		_, err1 := Reenroll(t.Context(), c, reported(uuidA, "w1", 5))
		a, err2 := Reenroll(t.Context(), c, reported(uuidA, "w1", 5))
		r := c.records[eo]
		if (err1 == nil) != (lost == 0) || err2 != nil || a != (Ack{From: 3, To: 3}) || c.updates != 1 ||
			len(r.Owners) != 3 || r.ConflictAck != 3 {
			t.Errorf("lost %d: errors %v, %v, second ack %+v, %d updates, owners %+v", lost, err1, err2, a, c.updates, r.Owners)
		}
	}
}

// Run again, a reenroll fails on what came since the first run, and does not
// acknowledge it.
func TestReenrollRerunAcksNothingNew(t *testing.T) {
	later := endpoint.ReenrollReport(eo, uuidB, 7)
	for name, tc := range map[string]struct {
		since func(*fakeClient)
		want  string
	}{
		"a conflict": {func(c *fakeClient) { c.records[eo].Conflicts++ }, "1 conflicts since"},
		"an OlderOwner conflict": {func(c *fakeClient) {
			c.records[eo].Conflicts++
			c.records[eo].OlderOwner = []v1alpha1.Conflict{{NodeName: "w3", MachineUUID: uuidB}}
		}, "OlderOwner conflict of node w3 since: reenroll it on that node"},
		"a report": {func(c *fakeClient) { c.reports["w2"] = []string{later} }, later},
		"both": {func(c *fakeClient) {
			c.records[eo].Conflicts++
			c.reports["w2"] = []string{later}
		}, later},
	} {
		c := newFake()
		enrolled(c, 3)
		o := reported(uuidA, "w1", 5)
		c.report(o)
		if _, err := Reenroll(t.Context(), c, o); err != nil {
			t.Fatal(err)
		}
		tc.since(c)
		_, err := Reenroll(t.Context(), c, o)
		if r := c.records[eo]; err == nil || !strings.Contains(err.Error(), tc.want) || c.updates != 1 || r.ConflictAck != 3 {
			t.Errorf("%s since: %v, %d updates, conflictAck %d; want an error with %q, 1 update, conflictAck 3",
				name, err, c.updates, r.ConflictAck, tc.want)
		}
	}
}

// A reenroll acknowledges the OlderOwner conflicts of its own machine, and
// writes nothing while another machine has one open.
func TestReenrollOlderOwner(t *testing.T) {
	own := v1alpha1.Conflict{NodeName: "w1", MachineUUID: uuidA}
	for _, tc := range []struct {
		name string
		open []v1alpha1.Conflict
		ok   bool
	}{
		{"its own", []v1alpha1.Conflict{own, own}, true},
		{"its own and another node's", []v1alpha1.Conflict{own, {NodeName: "w3", MachineUUID: uuidB}}, false},
		{"another machine of its node", []v1alpha1.Conflict{{NodeName: "w1", MachineUUID: uuidB}}, false},
	} {
		c := newFake()
		enrolled(c, 3)
		c.records[eo].OlderOwner = tc.open
		o := reported(uuidA, "w1", 5)
		c.report(o)
		a, err := Reenroll(t.Context(), c, o)
		if r := c.records[eo]; a.Appended != tc.ok || (r.ConflictAck == 3) != tc.ok || (c.updates == 1) != tc.ok {
			t.Errorf("%s: %+v, %v, conflictAck %d, %d updates; want ok %t", tc.name, a, err, r.ConflictAck, c.updates, tc.ok)
		}
		if want := "OlderOwner conflict of another machine, " + uuidB; !tc.ok && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want an error with %q", tc.name, err, want)
		}
	}
}

// Reenroll appends only an owner its node reported in a ReenrollNeeded
// Event, and writes nothing otherwise.
func TestReenrollChecksReport(t *testing.T) {
	o := reported(uuidA, "w1", 5)
	for _, tc := range []struct {
		name   string
		report ReenrollOptions
		ok     bool
	}{
		{"reported", o, true},
		{"another incarnation", reported(uuidA, "w1", 4), false},
		{"another node", reported(uuidA, "w2", 5), false},
		{"another record", ReenrollOptions{Realm: "lab", LocalIP: "10.77.0.12", Node: "w1", MachineUUID: uuidA, Incarnation: 5}, false},
	} {
		c := newFake()
		c.report(tc.report)
		enrolled(c, 3)
		_, err := Reenroll(t.Context(), c, o)
		if (err == nil) != tc.ok || len(c.records[eo].Owners) != 2+c.updates || tc.ok != (c.updates == 1) {
			t.Errorf("%s: err %v, %d updates, owners %+v", tc.name, err, c.updates, c.records[eo].Owners)
		}
	}
}

func TestReenrollRefusesFreshEnroll(t *testing.T) {
	c := newFake()
	c.put(&Record{Name: eo, Owners: []Owner{{MachineUUID: uuidA, NodeName: "w1", Incarnation: 1, Reason: "enroll"}}})
	if _, err := Reenroll(t.Context(), c, reported(uuidA, "w1", 1)); err == nil || c.updates != 0 || len(c.records[eo].Owners) != 1 {
		t.Errorf("err %v, %d updates, owners %+v", err, c.updates, c.records[eo].Owners)
	}
}

// While a node reports a record at a later incarnation than the one enroll
// and reenroll give it, or transfer takes it from, or at the same one for
// another machine, they write nothing and quote the report.
func TestLaterReport(t *testing.T) {
	const uuidC = "11111111-2222-4333-8444-555555555555"
	o := reported(uuidA, "w1", 5)
	for name, tc := range map[string]struct {
		uuid string // of the write, or of the last owner of a transfer
		inc  int64
		run  func(*fakeClient) error
	}{
		"enroll": {uuidA, 5, func(c *fakeClient) error {
			delete(c.records, eo)
			again := opts(uuidA)
			again.Incarnation = 5
			return Enroll(t.Context(), c, again)
		}},
		"reenroll": {uuidA, 5, func(c *fakeClient) error {
			_, err := Reenroll(t.Context(), c, o)
			return err
		}},
		"transfer": {uuidB, 2, func(c *fakeClient) error {
			_, err := Transfer(t.Context(), c, TransferOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "w1", MachineUUID: uuidA, FencingRef: "t-2", Statement: "no other copy"})
			return err
		}},
	} {
		for _, report := range []func(string, string, int64) string{endpoint.ReenrollReport, endpoint.EnrollReport} {
			for _, r := range []struct {
				record, uuid string
				inc          int64
				ok           bool
			}{{eo, tc.uuid, tc.inc, true}, {eo, tc.uuid, tc.inc + 1, false}, {eo, uuidC, tc.inc - 1, true},
				{eo, uuidC, tc.inc, false}, {eo, uuidC, tc.inc + 1, false}, {"lab.10.77.0.12", uuidC, tc.inc + 1, true}} {
				c := newFake()
				enrolled(c, 3)
				if name != "transfer" {
					c.reports = map[string][]string{"w1": {endpoint.ReenrollReport(eo, uuidA, 5), endpoint.EnrollReport(eo, uuidA, 5)}}
				} else {
					c.reports = map[string][]string{}
				}
				latest := report(r.record, r.uuid, r.inc)
				c.reports["w0"] = []string{latest}
				err := tc.run(c)
				if (err == nil) != r.ok || (c.creates+c.updates == 1) != r.ok {
					t.Errorf("%s, report %q: %v after %d writes; want ok %t", name, latest, err, c.creates+c.updates, r.ok)
				}
				if !r.ok && (err == nil || !strings.Contains(err.Error(), latest)) {
					t.Errorf("%s: %v, want an error that quotes %q", name, err, latest)
				}
			}
		}
	}
}

// Of several reports, the one with the highest incarnation is quoted.
func TestLatestReport(t *testing.T) {
	c := newFake()
	c.reports = map[string][]string{"w1": {endpoint.EnrollReport(eo, uuidB, 3), endpoint.EnrollReport(eo, uuidB, 4), endpoint.EnrollReport(eo, uuidB, 2)}}
	if err := Enroll(t.Context(), c, opts(uuidA)); err == nil || !strings.Contains(err.Error(), "incarnation 4") {
		t.Errorf("Enroll: %v, want an error with incarnation 4", err)
	}
}

// While a relay runs on a block that no record has, only an enroll with the
// incarnation that a node reports creates a record.
func TestEnrollRelayUnlisted(t *testing.T) {
	for _, tc := range []struct {
		name, block, phase string
		inc                int64
		ok                 bool
	}{
		{"in no record", "ep-gone", "Serving", 0, false},
		{"in no record, ended", "ep-gone", "Ended", 0, true},
		{"in a record", labA1, "Serving", 0, true},
		{"in no record, with an incarnation", "ep-gone", "Serving", 3, true},
	} {
		c := newFake()
		c.put(&Record{Name: "lab.10.77.0.12", Owners: []Owner{{MachineUUID: uuidB, NodeName: "w3", Incarnation: 1, Reason: "enroll"}},
			Blocks: []v1alpha1.BlockEntry{{Name: labA1}}})
		re := v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Node: "w3", Block: tc.block}}
		re.Status.Node.Phase = tc.phase
		c.relays = []v1alpha1.RelayEpoch{re}
		o := opts(uuidA)
		if tc.inc > 0 {
			o.Incarnation = tc.inc
			c.reports = map[string][]string{"w1": {endpoint.EnrollReport(eo, uuidA, tc.inc)}}
		}
		err := Enroll(t.Context(), c, o)
		if (err == nil) != tc.ok || (c.creates == 1) != tc.ok {
			t.Errorf("%s: %v, %d creates; want ok %t", tc.name, err, c.creates, tc.ok)
		}
		if want := "node w3 has a relay on block " + tc.block + ", which no record has"; !tc.ok && (err == nil || !strings.HasSuffix(err.Error(), want)) {
			t.Errorf("%s: %v, want an error that ends with %q", tc.name, err, want)
		}
	}
}

// enroll, reenroll and transfer return the error of a failed check or
// write, and write no owner.
func TestOwnerCallFails(t *testing.T) {
	o := ReenrollOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "worker-b", MachineUUID: uuidB, Incarnation: 2, FencingRef: fencing}
	again := EnrollOptions{Realm: o.Realm, LocalIP: o.LocalIP, Node: o.Node, MachineUUID: o.MachineUUID, Incarnation: o.Incarnation}
	first := again
	first.Incarnation, first.Statement = 0, "a new address"
	enroll := func(o EnrollOptions) func(*fakeClient) error {
		return func(f *fakeClient) error {
			delete(f.records, recA)
			return Enroll(t.Context(), f, o)
		}
	}
	for name, tc := range map[string]struct {
		run     func(*fakeClient) error
		methods []string
	}{
		"enroll":                     {enroll(first), []string{"SystemUUID", "List", "Relays", "Reports", "Create"}},
		"enroll with an incarnation": {enroll(again), []string{"Reports"}},
		"reenroll": {func(f *fakeClient) error {
			f.report(o)
			_, err := Reenroll(t.Context(), f, o)
			return err
		}, []string{"SystemUUID", "List", "Get", "Reports", "Update"}},
		"transfer": {func(f *fakeClient) error {
			_, err := Transfer(t.Context(), f, toB(fencing))
			return err
		}, []string{"SystemUUID", "List", "Get", "Reports", "Claims", "Update"}},
	} {
		for _, m := range tc.methods {
			f := transferCluster(t)
			f.down, f.downAt = m, 1
			if err := tc.run(f); !errors.Is(err, errDown) || f.creates+f.updates != 0 {
				t.Errorf("%s, %s fails: %v after %d writes; want %v and none", name, m, err, f.creates+f.updates, errDown)
			}
		}
	}
}

// A node serves one record, so enroll, reenroll and transfer refuse to
// give it a second, before they write. Reenroll and transfer would
// otherwise take the record of 10.77.0.11 over from w2.
func TestSecondRecordRefused(t *testing.T) {
	for name, run := range map[string]func(*fakeClient) error{
		"enroll": func(c *fakeClient) error { return Enroll(t.Context(), c, opts(uuidA)) },
		"reenroll": func(c *fakeClient) error {
			_, err := Reenroll(t.Context(), c, ReenrollOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "w1", MachineUUID: uuidA, Incarnation: 2})
			return err
		},
		"transfer": func(c *fakeClient) error {
			_, err := Transfer(t.Context(), c, TransferOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "w1", MachineUUID: uuidA, Statement: "no other copy"})
			return err
		},
	} {
		c := newFake()
		c.put(&Record{Name: "lab.10.77.0.12", Owners: []Owner{{MachineUUID: uuidB, NodeName: "w3", Incarnation: 1, Reason: "enroll"}}})
		c.put(&Record{Name: "lab.10.77.0.31", Owners: []Owner{{MachineUUID: uuidA, NodeName: "w1", Incarnation: 1, Reason: "enroll"}}})
		if name != "enroll" {
			c.put(&Record{Name: "lab.10.77.0.11", Owners: []Owner{{MachineUUID: uuidA, NodeName: "w2", Incarnation: 1, Reason: "enroll"}}})
		}
		err := run(c)
		if want := "node w1 owns 2 records; one is supported"; err == nil || err.Error() != want || c.creates+c.updates != 0 {
			t.Errorf("%s: %v after %d writes; want %q and none", name, err, c.creates+c.updates, want)
		}
	}
}
