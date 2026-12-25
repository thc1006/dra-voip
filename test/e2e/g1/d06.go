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
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
	resourceapi "k8s.io/api/resource/v1"
	drapb "k8s.io/kubelet/pkg/apis/dra/v1"

	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Unknown is what D06 measured around the Unprepare of a claim UID that
// no claim has: the reply the prepare tool printed, and before and after
// the Unprepare the node's state.db values (keyed by their bucket path
// joined with "/", a space and the key in hex), the SHA-256 of each file
// under its CDI and claims directories by path, or "socket", its
// EndpointOwnership and the specs of its ResourceSlices. Known is
// whether a claim had the UID before, Block is relay-1's block, Hits the
// number of times the fault fired.
type Unknown struct {
	UID    string
	Known  bool
	Block  string
	Reply  []byte
	State  [2]map[string][]byte
	Files  [2]map[string]string
	Record [2]*v1alpha1.EndpointOwnership
	Slices [2][]resourceapi.ResourceSliceSpec
	Hits   int
}

// NoopUnprepare judges d06-noop-success: the Unprepare succeeds, adds
// the revocation of the UID to state.db and changes nothing else. The
// slices are judged only if they published relay-1's block with the
// taint dra.voip/state=Starting:NoSchedule before, as OwnEffects judges
// relay-2's device.
func NoopUnprepare(u Unknown) Observation {
	c := check{kind: "d06-noop-success"}
	if !u.measured(&c) {
		return c.done()
	}
	if len(u.Files[0]) == 0 || u.Record[0] == nil || u.Record[1] == nil || len(u.Slices[0]) == 0 || len(u.Slices[1]) == 0 {
		c.voidf("observation-requirement", "before or after the Unprepare: %d claim files, records %t and %t, %d and %d slices",
			len(u.Files[0]), u.Record[0] != nil, u.Record[1] != nil, len(u.Slices[0]), len(u.Slices[1]))
	}
	var published []resourceapi.ResourceSlice
	for _, spec := range u.Slices[0] {
		published = append(published, resourceapi.ResourceSlice{Spec: spec})
	}
	starting := publishedState(published, u.Block) == "Starting"
	if !starting {
		c.voidf("precondition", "relay-1's block %s was not published as Starting before the Unprepare", u.Block)
	}
	if why := u.failed(); why != "" {
		c.fail("the Unprepare of %s %s", u.UID, why)
	}
	if d := stateChanges(u.State[0], u.State[1], u.UID); len(d) > 0 {
		c.fail("state.db changed beyond the revocation of %s: %s", u.UID, strings.Join(d, ", "))
	}
	if !maps.Equal(u.Files[0], u.Files[1]) {
		c.fail("the claim files changed: %v, then %v", u.Files[0], u.Files[1])
	}
	if u.Record[0] != nil && u.Record[1] != nil {
		// A heartbeat writes a new writeID every 10 s, and nothing else.
		before, after := *u.Record[0], *u.Record[1]
		before.Status.WriteID, after.Status.WriteID = "", ""
		if !reflect.DeepEqual(before.Spec, after.Spec) || !reflect.DeepEqual(before.Status, after.Status) {
			c.fail("the record %s changed other than its writeID", before.Name)
		}
	}
	if starting && !reflect.DeepEqual(u.Slices[0], u.Slices[1]) {
		c.fail("the node's slices changed")
	}
	return c.done()
}

// RetryableUnprepare judges d06-retryable-on-store-failure: when the
// revocation cannot be written, the Unprepare does not succeed, so
// kubelet calls it again.
func RetryableUnprepare(u Unknown) Observation {
	c := check{kind: "d06-retryable-on-store-failure"}
	if !u.measured(&c) {
		return c.done()
	}
	switch rpc := u.rpcError(); {
	case u.Hits == 0:
		c.voidf("precondition", "the fault at %s did not fire", "unprepare/revoke-write")
	case rpc != "":
		c.voidf("observation-requirement", "dra-voip-node gave no answer for the claim: %s", rpc)
	case u.failed() == "":
		c.fail("the Unprepare of %s succeeded, though its revocation could not be written", u.UID)
	}
	return c.done()
}

// measured voids c, and reports false, when the UID was known or the
// reply is missing or cut or a state.db read is missing.
func (u Unknown) measured(c *check) bool {
	key, err := state.UIDKey(u.UID)
	known := u.Known || err != nil
	for _, b := range []string{"claims.granted", "claims.revoked", "claims.retired"} {
		_, ok := u.State[0][b+" "+hex.EncodeToString(key)]
		known = known || ok
	}
	if known {
		c.voidf("precondition", "claim UID %s was known before its Unprepare", u.UID)
	}
	if !json.Valid(u.Reply) || len(u.State[0]) == 0 || len(u.State[1]) == 0 {
		c.voidf("observation-requirement", "the reply %q, state.db of %d and %d values", u.Reply, len(u.State[0]), len(u.State[1]))
	}
	return len(c.void) == 0
}

// rpcError is the error of the Unprepare's RPC that the tool printed in
// place of a reply, or "".
func (u Unknown) rpcError() string {
	var r struct{ RPCError string }
	_ = json.Unmarshal(u.Reply, &r)
	return r.RPCError
}

// failed says why the reply is not a success for the UID, or "".
func (u Unknown) failed() string {
	if rpc := u.rpcError(); rpc != "" {
		return "failed: " + rpc
	}
	var r drapb.NodeUnprepareResourcesResponse
	if err := json.Unmarshal(u.Reply, &r); err != nil {
		return "has no reply: " + err.Error()
	}
	switch c := r.Claims[u.UID]; {
	case c == nil:
		return "has a reply without the claim"
	case c.Error != "":
		return "gives the error " + c.Error
	}
	return ""
}

// stateChanges lists the state.db values that differ between before and
// after, other than the revocation of uid, which must be added, and what
// a heartbeat writes: the nextSeq of a record's gen and its wid chunks.
func stateChanges(before, after map[string][]byte, uid string) []string {
	key, _ := state.UIDKey(uid)
	revoked := "claims.revoked " + hex.EncodeToString(key)
	var out []string
	if _, ok := after[revoked]; !ok {
		out = append(out, revoked+" missing")
	}
	keys := slices.Collect(maps.Keys(before))
	for k := range after {
		if _, ok := before[k]; !ok {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		b, inBefore := before[k]
		a, inAfter := after[k]
		path, _, _ := strings.Cut(k, " ")
		wid := strings.HasPrefix(path, "rec/") && strings.HasSuffix(path, "/wid")
		switch {
		case !inAfter:
			out = append(out, k+" removed")
		case wid, k == revoked && !inBefore, bytes.Equal(a, b):
		case k == "meta "+hex.EncodeToString([]byte("counts")) && sameBut(b, a, "claims.revoked", 1):
		case strings.HasPrefix(path, "rec/") && strings.HasSuffix(k, " "+hex.EncodeToString([]byte("gen"))) && sameBut(b, a, "nextSeq", -1):
		default:
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// sameBut reports whether the JSON objects b and a are the same but for
// field, which grows by step, or by any amount when step is -1.
func sameBut(b, a []byte, field string, step float64) bool {
	var mb, ma map[string]any
	if json.Unmarshal(b, &mb) != nil || json.Unmarshal(a, &ma) != nil {
		return false
	}
	nb, okb := mb[field].(float64)
	na, oka := ma[field].(float64)
	delete(mb, field)
	delete(ma, field)
	grew := na == nb+step || (step == -1 && na >= nb)
	return okb && oka && grew && reflect.DeepEqual(mb, ma)
}

// stateValues returns the values of the state database in file by their
// bucket path joined with "/", a space and the key in hex: the payload
// of each value that opens, the stored bytes of any other. A file that
// bbolt panics on, as on a corrupted page, gives an error.
func stateValues(file string) (_ map[string][]byte, err error) {
	db, err := bolt.Open(file, 0o600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	defer func() {
		if p := recover(); p != nil {
			err = errors.Join(fmt.Errorf("%s: %v", file, p), db.Close())
		}
	}()
	out := map[string][]byte{}
	var walk func(b *bolt.Bucket, path [][]byte) error
	walk = func(b *bolt.Bucket, path [][]byte) error {
		return b.ForEach(func(k, v []byte) error {
			if v == nil {
				return walk(b.Bucket(k), append(path[:len(path):len(path)], k))
			}
			if _, payload, err := state.Open(path, k, v); err == nil {
				v = payload
			}
			out[string(bytes.Join(path, []byte("/")))+fmt.Sprintf(" %x", k)] = bytes.Clone(v)
			return nil
		})
	}
	err = db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error { return walk(b, [][]byte{name}) })
	})
	return out, errors.Join(err, db.Close())
}
