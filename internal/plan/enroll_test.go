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
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	uuidA = "6f1c2a4e-9b3d-4e8a-a1f0-2c5d7e9b0a13"
	uuidB = "0d9e8f7a-6b5c-4d3e-8f2a-1b0c9d8e7f6a"
)

// fakeClient keeps records in memory; meddle, when set, runs before each
// write as another writer would.
type fakeClient struct {
	records map[string]*Record
	system  map[string]string
	rv      int
	creates int
	updates int
	meddle  func(*fakeClient)
}

func newFake() *fakeClient {
	return &fakeClient{records: map[string]*Record{}, system: map[string]string{"w1": uuidA}}
}

func clone(r *Record) *Record {
	c := *r
	c.Finalizers = slices.Clone(r.Finalizers)
	c.Owners = slices.Clone(r.Owners)
	return &c
}

func (f *fakeClient) put(r *Record) {
	f.rv++
	r.ResourceVersion = strconv.Itoa(f.rv)
	f.records[r.Name] = clone(r)
}

func (f *fakeClient) Get(_ context.Context, name string) (*Record, error) {
	r, ok := f.records[name]
	if !ok {
		return nil, ErrNotFound
	}
	return clone(r), nil
}

func (f *fakeClient) Create(_ context.Context, r *Record) error {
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
	f.updates++
	if f.meddle != nil {
		f.meddle(f)
	}
	old, ok := f.records[r.Name]
	if !ok || old.ResourceVersion != r.ResourceVersion {
		return ErrConflict
	}
	n := clone(old)
	n.Owners, n.ConflictAck = slices.Clone(r.Owners), r.ConflictAck
	f.put(n)
	return nil
}

func (f *fakeClient) SystemUUID(_ context.Context, node string) (string, error) {
	return f.system[node], nil
}

func opts(uuid string) EnrollOptions {
	return EnrollOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "w1", MachineUUID: uuid}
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
		want := Owner{MachineUUID: uuidA, NodeName: "w1", Incarnation: 1, Reason: "enroll"}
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
