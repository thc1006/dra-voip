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

package g1

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const unknownUID = "5c1a7e0b-2f3d-4c8e-9a6b-1d0e3f7a2b94"

// Keys of state.db values, as Unknown keys them; the UIDs' keys are 0x01
// and the UUID's bytes.
const (
	revokedKey = "claims.revoked 015c1a7e0b2f3d4c8e9a6b1d0e3f7a2b94"
	grantedKey = "claims.granted 01f5b3c794f7124e859d2006e56fdc8009"
	countsKey  = "meta 636f756e7473"
	genKey     = "rec/demo.10.89.3.2 67656e"
	blockKey   = "rec/demo.10.89.3.2/blocks 65702d32"
	widKey     = "rec/demo.10.89.3.2/wid 0000000000000001"
)

// revokedUnknown is an Unknown as D06 measures it when dra-voip-node
// revokes the UID, with a heartbeat between the two reads.
func revokedUnknown() Unknown {
	eo := func(writeID string) *v1alpha1.EndpointOwnership {
		return &v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "demo.10.89.3.2"},
			Status: v1alpha1.EndpointOwnershipStatus{Generation: 2, WriteID: writeID}}
	}
	slice := []resourceapi.ResourceSliceSpec{{Driver: "dra.voip", Devices: []resourceapi.Device{{Name: "ep-2313342264abdeea97916573",
		Taints: []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: "Starting", Effect: resourceapi.DeviceTaintEffectNoSchedule}}}}}}
	return Unknown{UID: unknownUID, Block: "ep-2313342264abdeea97916573", Reply: []byte(`{"claims":{"` + unknownUID + `":{}}}`),
		State: [2]map[string][]byte{
			{grantedKey: []byte(`{"record":"demo.10.89.3.2"}`), countsKey: []byte(`{"claims.granted":1,"claims.revoked":0}`),
				genKey: []byte(`{"localGen":2,"nextSeq":3}`), blockKey: []byte(`{"state":"Starting"}`), widKey: []byte("a")},
			{grantedKey: []byte(`{"record":"demo.10.89.3.2"}`), countsKey: []byte(`{"claims.granted":1,"claims.revoked":1}`),
				genKey: []byte(`{"localGen":2,"nextSeq":4}`), blockKey: []byte(`{"state":"Starting"}`), widKey: []byte("ab"),
				revokedKey: []byte(`{"record":"","source":"Unprepare"}`)},
		},
		Files:  [2]map[string]string{{"/var/run/cdi/x.json": "aa"}, {"/var/run/cdi/x.json": "aa"}},
		Record: [2]*v1alpha1.EndpointOwnership{eo("01"), eo("02")},
		Slices: [2][]resourceapi.ResourceSliceSpec{slice, slice},
	}
}

const rpcFailed = `{"rpcError":"rpc error: code = Internal desc = state.db is closed"}`

func TestD06Verdict(t *testing.T) {
	u := revokedUnknown()
	u.Reply = []byte(rpcFailed)
	if got := verdict(NoopUnprepare(u)); got != "FAIL" {
		t.Errorf("RPC error: %s, want FAIL", got)
	}
	if r := NoopUnprepare(u).Reasons; !strings.Contains(string(r[0]), "state.db is closed") {
		t.Errorf("RPC error: reasons %q", r)
	}
	for _, reply := range []string{"", rpcFailed[:10]} {
		u.Reply = []byte(reply)
		if got := verdict(NoopUnprepare(u)); got != "INVALID" {
			t.Errorf("the reply %q: %s, want INVALID", reply, got)
		}
	}
}

func TestNoopUnprepare(t *testing.T) {
	// before gives relay-1's block one taint in the slices before.
	before := func(key, value string, effect resourceapi.DeviceTaintEffect) func(*Unknown) {
		return func(u *Unknown) {
			u.Slices[0] = []resourceapi.ResourceSliceSpec{{Driver: "dra.voip", Devices: []resourceapi.Device{{Name: u.Block,
				Taints: []resourceapi.DeviceTaint{{Key: key, Value: value, Effect: effect}}}}}}
		}
	}
	for _, c := range []struct {
		name   string
		change func(u *Unknown)
		want   runjson.JudgmentResult
	}{
		{"revoked, with a heartbeat", func(*Unknown) {}, "holds"},
		{"error", func(u *Unknown) { u.Reply = []byte(`{"claims":{"` + unknownUID + `":{"error":"EIO"}}}`) }, "fail"},
		{"RPC error", func(u *Unknown) { u.Reply = []byte(rpcFailed) }, "fail"},
		{"RPC error, UID a claim's", func(u *Unknown) { u.Reply, u.Known = []byte(rpcFailed), true }, "void"},
		{"reply without the claim", func(u *Unknown) { u.Reply = []byte(`{}`) }, "fail"},
		{"no revocation", func(u *Unknown) { delete(u.State[1], revokedKey) }, "fail"},
		{"block changed", func(u *Unknown) { u.State[1][blockKey] = []byte(`{"state":"Cleaning"}`) }, "fail"},
		{"grant removed", func(u *Unknown) { delete(u.State[1], grantedKey) }, "fail"},
		{"localGen moved", func(u *Unknown) { u.State[1][genKey] = []byte(`{"localGen":3,"nextSeq":4}`) }, "fail"},
		{"two counts moved", func(u *Unknown) { u.State[1][countsKey] = []byte(`{"claims.granted":0,"claims.revoked":1}`) }, "fail"},
		{"file removed", func(u *Unknown) { u.Files[1] = map[string]string{} }, "fail"},
		{"record changed", func(u *Unknown) { u.Record[1].Status.Generation = 3 }, "fail"},
		{"slice taint changed", func(u *Unknown) {
			u.Slices[1] = []resourceapi.ResourceSliceSpec{{Driver: "dra.voip", Devices: []resourceapi.Device{{Name: "ep-2313342264abdeea97916573",
				Taints: []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: "Cleaning", Effect: resourceapi.DeviceTaintEffectNoSchedule}}}}}}
		}, "fail"},
		{"block tainted after the read before", func(u *Unknown) {
			u.Slices[0] = []resourceapi.ResourceSliceSpec{{Driver: "dra.voip", Devices: []resourceapi.Device{{Name: "ep-2313342264abdeea97916573"}}}}
		}, "void"},
		{"block Prepared before, Starting after", before("dra.voip/state", "Prepared", resourceapi.DeviceTaintEffectNoSchedule), "void"},
		{"block with an unrelated taint before", before("example.com/x", "Starting", resourceapi.DeviceTaintEffectNoSchedule), "void"},
		{"block Starting with another effect before", before("dra.voip/state", "Starting", resourceapi.DeviceTaintEffectNoExecute), "void"},
		{"file removed, block not yet tainted before", func(u *Unknown) {
			u.Slices[0], u.Files[1] = []resourceapi.ResourceSliceSpec{{Driver: "dra.voip"}}, map[string]string{}
		}, "fail"},
		{"UID a claim's", func(u *Unknown) { u.Known = true }, "void"},
		{"UID in state.db", func(u *Unknown) { u.State[0][revokedKey] = []byte(`{}`) }, "void"},
		{"no reply", func(u *Unknown) { u.Reply = nil }, "void"},
		{"no claim files before", func(u *Unknown) { u.Files = [2]map[string]string{{}, {}} }, "void"},
		{"record not read", func(u *Unknown) { u.Record[1] = nil }, "void"},
	} {
		u := revokedUnknown()
		c.change(&u)
		if got := NoopUnprepare(u); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

func TestRetryableUnprepare(t *testing.T) {
	failed := []byte(`{"claims":{"` + unknownUID + `":{"error":"fault at unprepare/revoke-write: input/output error"}}}`)
	for _, c := range []struct {
		name  string
		reply []byte
		hits  int
		want  runjson.JudgmentResult
	}{
		{"error", failed, 1, "holds"},
		{"success", []byte(`{"claims":{"` + unknownUID + `":{}}}`), 1, "fail"},
		{"fault did not fire", failed, 0, "void"},
		{"no reply", nil, 1, "void"},
		{"RPC error", []byte(rpcFailed), 1, "void"},
		{"a reply cut short", failed[:10], 1, "void"},
	} {
		u := revokedUnknown()
		u.Reply, u.Hits = c.reply, c.hits
		delete(u.State[1], revokedKey)
		if got := RetryableUnprepare(u); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

func TestStateValues(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.db")
	db, err := bolt.Open(file, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	gen := []byte(`{"localGen":2,"nextSeq":3}`)
	err = db.Update(func(tx *bolt.Tx) error {
		meta, err := tx.CreateBucket([]byte("meta"))
		if err != nil {
			return err
		}
		rec, err := tx.CreateBucket([]byte("rec"))
		if err != nil {
			return err
		}
		r, err := rec.CreateBucket([]byte("demo.10.89.3.2"))
		if err != nil {
			return err
		}
		path := [][]byte{[]byte("rec"), []byte("demo.10.89.3.2")}
		return errors.Join(meta.Put([]byte("x"), []byte("raw")),
			r.Put([]byte("gen"), state.Seal(path, []byte("gen"), state.Header{Kind: state.KindGen, Version: 1, Encoding: state.JSON}, gen)))
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	got, err := stateValues(file)
	want := map[string][]byte{"meta 78": []byte("raw"), genKey: gen}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("stateValues: %q, %v; want %q", got, err, want)
	}
}

func TestStateValuesCorrupt(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.db")
	db, err := bolt.Open(file, 0o600, &bolt.Options{PageSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucket([]byte("meta"))
		if err != nil {
			return err
		}
		return b.Put([]byte("x"), bytes.Repeat([]byte("v"), 100))
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// Every page after the two meta pages.
	copy(b[2*4096:], bytes.Repeat([]byte{0xff}, len(b)))
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := stateValues(file); err == nil {
		t.Errorf("stateValues of a file with its pages overwritten: %q, want an error", got)
	}
}
