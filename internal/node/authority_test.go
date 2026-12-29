//go:build linux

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

package node

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// otherAuthority is the authority this build refuses.
var otherAuthority = map[endpoint.Authority]endpoint.Authority{endpoint.AuthorityDRA: endpoint.AuthorityBaseline,
	endpoint.AuthorityBaseline: endpoint.AuthorityDRA}[endpoint.BuildAuthority]

// addBlockOf adds to tn's record an Available block of authority a, with
// Kamailio set set and ports of its own, and returns its name.
func addBlockOf(t *testing.T, tn *testNode, a endpoint.Authority, set int) string {
	t.Helper()
	b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: "lab", LocalIP: "10.77.0.11", AdvertisedIP: "10.77.0.11",
		MediaFirst: int64(20000 + 256*set), MediaLast: int64(20255 + 256*set),
		GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: "10.77.0.11", Port: int64(25000 + set)},
		RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: int64(26000 + set)},
		KamailioSetID: int64(set), Authority: string(a)})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error { return tx.AddBlock(testRecord, tn.available(b)) }); err != nil {
		t.Fatal(err)
	}
	return endpoint.DeviceName(b)
}

// A block of the other authority is neither published nor prepared, and
// publish sends a BlockOtherAuthority Event for it unless it is Retired;
// the baseline build publishes none.
func TestOtherAuthorityRefused(t *testing.T) {
	tn := newTestNode(t)
	own, other := addBlockOf(t, tn, endpoint.BuildAuthority, 2), addBlockOf(t, tn, otherAuthority, 3)
	var got []publish.Entry
	if err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) (err error) { got, _, _, err = tn.entries(tx, onAnyHost); return err }); err != nil {
		t.Fatal(err)
	}
	published := func(name string) bool {
		return slices.ContainsFunc(got, func(e publish.Entry) bool { return e.Name == name })
	}
	wantOwn := endpoint.BuildAuthority == endpoint.AuthorityDRA
	if published(own) != wantOwn || published(other) {
		t.Errorf("entries %+v: %s of %s published %v, want %v; %s of %s published %v, want false",
			got, own, endpoint.BuildAuthority, published(own), wantOwn, other, otherAuthority, published(other))
	}
	retired := addBlockOf(t, tn, otherAuthority, 4)
	if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, retired, func(b *state.BlockRecord) error {
			b.State, b.RetiredFrom, b.RetiredClean = "Retired", "Available", true
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	pb, kube := publisher(t, tn, &devicesPlugin{})
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
		t.Fatal(err)
	}
	want := 0
	if wantOwn {
		want = 1
	}
	if events := tn.nodeEvents(t, BlockOtherAuthority); len(events) != want || want == 1 && !strings.Contains(events[0], other) {
		t.Errorf("%s Events %q, want %d naming %s", BlockOtherAuthority, events, want, other)
	}
	c := testClaim(testUID)
	c.Status.Allocation.Devices.Results[0].Device = other
	if _, err := tn.prepareClaim(t, c); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), BlockOtherAuthority) {
		t.Errorf("Prepare of %s = %v, want %s", other, err, BlockOtherAuthority)
	}
	// A check that asks for a retry must not come first.
	tn.Addresses = func() ([]netip.Addr, error) { return nil, nil }
	if _, err := tn.prepareClaim(t, c); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), BlockOtherAuthority) {
		t.Errorf("Prepare of %s with its localIP absent = %v, want %s", other, err, BlockOtherAuthority)
	}
}

// AuthorizeStart starts a Prepared block of the build's authority, and
// refuses one of the other authority without an intent or an epoch.
func TestAuthorizeOtherAuthority(t *testing.T) {
	for _, c := range []struct {
		authority endpoint.Authority
		want      string
	}{{endpoint.BuildAuthority, authority.OK}, {otherAuthority, authority.NotPrepared}} {
		tn := newTestNode(t)
		block := addBlockOf(t, tn, c.authority, 2)
		if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			if _, err := tx.AddClaim(state.Granted, testUID, state.ClaimEntry{Record: testRecord, Block: block, Source: state.SourcePrepare}); err != nil {
				return err
			}
			return tx.ChangeBlock(testRecord, block, func(b *state.BlockRecord) error {
				b.State, b.ClaimUID, b.PodUID = "Prepared", testUID, testPod
				return nil
			})
		}); err != nil {
			t.Fatal(err)
		}
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25002", ownSocket(t))}
		r := tn.authorize(t)
		if r.Result != c.want || r.Result != authority.OK && !strings.Contains(r.Detail, BlockOtherAuthority) {
			t.Errorf("start of a block of %s: reply %+v, want %s", c.authority, r, c.want)
		}
		if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			b, _, err := tx.Block(testRecord, block)
			open, ierr := tx.Intents(testRecord)
			if refused := b.State == "Prepared" && b.Epoch == (ids.EpochID{}); refused != (c.want != authority.OK) || len(open) != 0 {
				t.Errorf("block of %s is %s with epoch %v and intents %+v", c.authority, b.State, b.Epoch, open)
			}
			return errors.Join(err, ierr)
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// The collision check covers blocks of both authorities: a held block of
// the other authority on the same ports keeps this build's block from
// being granted, and an Available one does not.
func TestOverlapAcrossAuthorities(t *testing.T) {
	for _, held := range []bool{true, false} {
		tn := newTestNode(t)
		own, other := addBlockOf(t, tn, endpoint.BuildAuthority, 2), addBlockOf(t, tn, otherAuthority, 2)
		tn.api.eo.Spec.Blocks = append(tn.api.eo.Spec.Blocks, v1alpha1.BlockEntry{Name: own})
		if held {
			err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return tx.ChangeBlock(testRecord, other, func(b *state.BlockRecord) error {
					b.State, b.ClaimUID = "Starting", testPod
					return nil
				})
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		c := testClaim(testUID)
		c.Status.Allocation.Devices.Results[0].Device = own
		res, err := tn.PrepareResourceClaims(t.Context(), []*resourceapi.ResourceClaim{c})
		if err != nil {
			t.Fatal(err)
		}
		err = res[c.UID].Err
		if refused := errors.Is(err, reconcile.ErrRetry) && strings.Contains(err.Error(), "overlaps"); refused != held || !refused && err != nil {
			t.Errorf("%s of %s held %v: Prepare of %s = %v, want refused %v", other, otherAuthority, held, own, err, held)
		}
	}
}
