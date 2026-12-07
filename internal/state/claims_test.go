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

package state

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

const (
	testBootID = "3f1d2c4b-5a69-4e7f-8a9b-0c1d2e3f4a5b"
	testRecord = "lab.10.77.0.11"
	testDevice = "ep-0123456789abcdef01234567"
)

var testGrant = ClaimEntry{Record: testRecord, Block: testDevice, Time: 1765065600000000000, Source: SourcePrepare}

// putHistory stores one boot and one entry in each claim bucket, an odd
// UID among the revoked ones.
func putHistory(tx *bolt.Tx) error {
	if err := putBoot(tx, testBootID, Boot{Nonce: ids.Nonce{0xb0}, FirstSeen: 1765065600000000001}); err != nil {
		return err
	}
	for _, c := range []struct {
		bucket ClaimBucket
		uid    string
		e      ClaimEntry
	}{
		{Granted, testUID, testGrant},
		{Revoked, testUID, ClaimEntry{testRecord, testDevice, 1765065600000000002, SourceUnprepare}},
		{Revoked, "odd uid", ClaimEntry{"", "", 1765065600000000003, SourceUnprepare}},
		{Retired, "0b6c1b0e-6a39-4f5e-9d6c-2f1e8a7b4c3e", ClaimEntry{testRecord, "", 1765065600000000004, SourceOwners}},
	} {
		if _, err := addClaim(tx, c.bucket, c.uid, c.e); err != nil {
			return err
		}
	}
	return nil
}

func TestBootsAndClaims(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		if err := putCounts(tx, Counts{}); err != nil {
			return err
		}
		return putHistory(tx)
	})
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		// The first sighting of a boot and the first entry of a UID stay.
		if err := putBoot(tx, testBootID, Boot{Nonce: ids.Nonce{0xb1}, FirstSeen: 9}); err != nil {
			return err
		}
		added, err := addClaim(tx, Granted, testUID, ClaimEntry{testRecord, testDevice, 9, SourcePrepare})
		if added {
			t.Error("a second grant of a UID was added")
		}
		return err
	})
	if err := db.View(func(tx *bolt.Tx) error {
		b, ok, err := readBoot(tx, testBootID)
		if !ok || b.Nonce != (ids.Nonce{0xb0}) || b.FirstSeen != 1765065600000000001 {
			t.Errorf("readBoot = %+v, %v, %v", b, ok, err)
		}
		e, ok, err := readClaim(tx, Granted, testUID)
		if !ok || e != testGrant {
			t.Errorf("readClaim = %+v, %v, %v", e, ok, err)
		}
		if _, ok, err := readClaim(tx, Granted, "odd uid"); ok || err != nil {
			t.Errorf("an odd UID is granted: %v", err)
		}
		c, err := readCounts(tx)
		if err != nil {
			return err
		}
		if c.Boots != 1 || c.Granted != 1 || c.Revoked != 2 || c.Retired != 1 {
			t.Errorf("counts %+v", c)
		}
		return verifyCounts(tx)
	}); err != nil {
		t.Error(err)
	}
}

// The node reads the boots in its own transactions: the nonce of this boot
// and the nonces of earlier ones.
func TestBootsList(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	earlier := "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	list := func() ([]BootEntry, error) {
		var got []BootEntry
		err := db.View(func(tx *bolt.Tx) (err error) { got, err = (&LocalTx{tx}).Boots(); return err })
		return got, err
	}
	if got, err := list(); len(got) != 0 || err != nil {
		t.Errorf("no boots: %v, %v", got, err)
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		if err := tx.AddBoot(testBootID, Boot{ids.Nonce{0xb0}, 2}); err != nil {
			return err
		}
		if err := tx.AddBoot(earlier, Boot{ids.Nonce{0xa0}, 1}); err != nil {
			return err
		}
		return tx.AddBoot(testBootID, Boot{ids.Nonce{0xb1}, 3})
	})
	want := []BootEntry{{earlier, Boot{ids.Nonce{0xa0}, 1}}, {testBootID, Boot{ids.Nonce{0xb0}, 2}}}
	if got, err := list(); !slices.Equal(got, want) || err != nil {
		t.Errorf("Boots = %v, %v; want %v", got, err, want)
	}
	if err := db.View(func(tx *bolt.Tx) error {
		b, ok, err := (&LocalTx{tx}).Boot(testBootID)
		if !ok || b != want[1].Boot {
			t.Errorf("Boot = %+v, %v, %v", b, ok, err)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	u := uuid.MustParse(testBootID)
	flipStored(t, db, bs("boots"), u[:])
	if got, err := list(); verdict(err) != Corrupt || got != nil {
		t.Errorf("with a corrupt boot: %v, %v, want corrupt", got, err)
	}
}

func TestClaimEntryRules(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	for _, tc := range []struct {
		name   string
		bucket ClaimBucket
		uid    string
		e      ClaimEntry
	}{
		{"granted odd UID", Granted, "odd uid", testGrant},
		{"granted without block", Granted, testUID, ClaimEntry{testRecord, "", 1, SourcePrepare}},
		{"granted by Unprepare", Granted, testUID, ClaimEntry{testRecord, testDevice, 1, SourceUnprepare}},
		{"revoked by Prepare", Revoked, testUID, ClaimEntry{testRecord, testDevice, 1, SourcePrepare}},
		{"retired by Unprepare", Retired, testUID, ClaimEntry{testRecord, "", 1, SourceUnprepare}},
		{"record", Revoked, testUID, ClaimEntry{"lab.10.77.0.011", testDevice, 1, SourceUnprepare}},
		{"record realm", Revoked, testUID, ClaimEntry{"Lab.10.77.0.11", testDevice, 1, SourceUnprepare}},
		{"device", Revoked, testUID, ClaimEntry{testRecord, "ep-0123456789ABCDEF01234567", 1, SourceUnprepare}},
		{"block without record", Revoked, testUID, ClaimEntry{"", testDevice, 1, SourceUnprepare}},
		{"control UID", Revoked, "a\x01", ClaimEntry{testRecord, testDevice, 1, SourceUnprepare}},
	} {
		if err := db.Update(func(tx *bolt.Tx) error { _, err := addClaim(tx, tc.bucket, tc.uid, tc.e); return err }); err == nil {
			t.Errorf("%s: stored", tc.name)
		}
	}
	if err := db.Update(func(tx *bolt.Tx) error { return putBoot(tx, "3F1D2C4B-5A69-4E7F-8A9B-0C1D2E3F4A5B", Boot{}) }); err == nil {
		t.Error("putBoot took an uppercase boot_id")
	}
}

// One key less or one more in boots and in each claim bucket is corrupt.
func TestHistoryCounts(t *testing.T) {
	for _, bucket := range []string{"boots", "claims.granted", "claims.revoked", "claims.retired"} {
		for _, more := range []bool{false, true} {
			db := testDB(t)
			mustUpdate(t, db, func(tx *bolt.Tx) error {
				if err := putCounts(tx, Counts{}); err != nil {
					return err
				}
				return putHistory(tx)
			})
			mustUpdate(t, db, func(tx *bolt.Tx) error {
				b := tx.Bucket([]byte(bucket))
				k, v := b.Cursor().First()
				if !more {
					return b.Delete(k)
				}
				k = append([]byte{k[0]}, k[1:]...)
				k[len(k)-1] ^= 1
				return b.Put(k, reseal(bs(bucket), k, v))
			})
			if err := db.View(verifyCounts); verdict(err) != Corrupt {
				t.Errorf("%s, one more %v: %v, want corrupt", bucket, more, err)
			}
		}
	}
}

// The payload types so far, each from its zero value through the writer
// and back through the strict reader.
func TestPayloadTypesZeroRoundTrip(t *testing.T) {
	checkZeroRoundTrip(t, productUUID{})
	checkZeroRoundTrip(t, Counts{})
	checkZeroRoundTrip(t, Marker{})
	checkZeroRoundTrip(t, grantedEntry{})
	checkZeroRoundTrip(t, revokedEntry{})
	checkZeroRoundTrip(t, retiredEntry{})
}

func TestRecordName(t *testing.T) {
	for s, want := range map[string]bool{
		testRecord: true, "a.192.0.2.1": true, "lab.10.77.0.011": false, "lab.::ffff:10.77.0.11": false,
		"lab.2001:db8::1": false, "lab": false, ".10.77.0.11": false, "-lab.10.77.0.11": false,
		"lab.0.0.0.0": false,
	} {
		if RecordName(s) != want {
			t.Errorf("RecordName(%q) = %v", s, !want)
		}
	}
}

// OpenAny decodes each kind into its own type, with that type's checks.
func TestOpenAny(t *testing.T) {
	for _, v := range goldenValues(t) {
		if _, _, err := OpenAny(v.path, v.key, v.value); err != nil {
			t.Errorf("%s: %v", v.name, err)
		}
	}
	for k := range kinds {
		if (kinds[k].enc == JSON) != (decoders[k] != nil) {
			t.Errorf("kind %#x: a JSON kind needs a decoder, and only a JSON kind", k)
		}
	}
	path, key := bs("claims.granted"), uidKey(t, testUID)
	bad := Seal(path, key, Header{KindGranted, 1, JSON}, []byte(`{"record":"","block":"","time":0,"source":"Unprepare"}`))
	if _, _, err := OpenAny(path, key, bad); verdict(err) != Unreadable {
		t.Errorf("a grant by Unprepare: %v, want unreadable", err)
	}
}

// A local transaction records and reads the claim history, as Prepare
// and Unprepare do.
func TestClaimsInLocalTx(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	localUpdate(t, db, func(tx *LocalTx) error {
		added, err := tx.AddClaim(Revoked, testUID, ClaimEntry{Time: 1, Source: SourceUnprepare})
		if !added {
			t.Error("the revocation was not added")
		}
		return err
	})
	localUpdate(t, db, func(tx *LocalTx) error {
		e, ok, err := tx.Claim(Revoked, testUID)
		if !ok || e.Source != SourceUnprepare {
			t.Errorf("Claim = %+v, %v", e, ok)
		}
		if _, ok, _ := tx.Claim(Granted, testUID); ok {
			t.Error("a revoked UID reads as granted")
		}
		return err
	})
}
