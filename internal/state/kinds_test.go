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
	"bytes"
	"strings"
	"testing"
)

const testUID = "0b6c1b0e-6a39-4f5e-9d6c-2f1e8a7b4c3d"

func uidKey(t testing.TB, uid string) []byte {
	t.Helper()
	k, err := UIDKey(uid)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestKindsAtTheirPaths(t *testing.T) {
	inc := string([]byte{0, 0, 0, 0, 0, 0, 0, 7})
	r := "lab.10.77.0.11"
	n16, n8 := strings.Repeat("\x01", 16), strings.Repeat("\x02", 8)
	uid := string(uidKey(t, testUID))
	for _, tc := range []struct {
		path []string
		key  string
		kind Kind
	}{
		{[]string{"meta"}, "schema", KindSchema},
		{[]string{"meta"}, "productUUID", KindProductUUID},
		{[]string{"meta"}, "counts", KindCounts},
		{[]string{"meta"}, "dbID", KindDBID},
		{[]string{"meta"}, "writerMaxSchema", KindWriterMaxSchema},
		{[]string{"markers"}, n8, KindMarker},
		{[]string{"boots"}, n16, KindBoot},
		{[]string{"claims.granted"}, uid, KindGranted},
		{[]string{"claims.revoked"}, uid, KindRevoked},
		{[]string{"claims.retired"}, uid, KindRetired},
		{[]string{"rec", r}, "gen", KindGen},
		{[]string{"rec", r, "blocks"}, "ep-0123456789abcdef01234567", KindBlock},
		{[]string{"rec", r, "intents"}, n16, KindIntent},
		{[]string{"rec", r, "abandoned"}, n16, KindAbandoned},
		{[]string{"rec", r, "wid"}, n8, KindWID},
		{[]string{"rec", r, "epochs"}, n16, KindEpoch},
		{[]string{"rec", r, "events"}, n16, KindEvent},
		{[]string{"rec", r, "sync"}, n8, KindSync},
		{[]string{"rec", r, "files"}, uid + "\x02", KindFile},
		{[]string{"rec", r, "attempts"}, n16 + "\x00\x00\x00\x01", KindAttempt},
		{[]string{"rec", r, "claimepochs"}, uid + n16, KindClaimEpoch},
		{[]string{"archive", inc, r}, "gen", KindGen},
		{[]string{"archive", inc, r, "attempts"}, n16 + "\x00\x00\x00\x01", KindAttempt},
		{[]string{"archive", inc, r, "claimepochs"}, uid + n16, KindClaimEpoch},
	} {
		path := bs(tc.path...)
		for k := range 256 {
			h := Header{Kind(k), 1, kinds[tc.kind].enc}
			_, _, err := Open(path, []byte(tc.key), Seal(path, []byte(tc.key), h, make([]byte, kinds[tc.kind].size)))
			if Kind(k) == tc.kind && err != nil {
				t.Errorf("kind %#x at %q: %v", k, tc.path, err)
			}
			if Kind(k) != tc.kind && verdict(err) != Unreadable {
				t.Errorf("kind %#x where %#x belongs, at %q: %v, want unreadable", k, tc.kind, tc.path, err)
			}
		}
	}
}

func TestValueShapes(t *testing.T) {
	r := "lab.10.77.0.11"
	k16 := strings.Repeat("\x01", 16)
	for _, tc := range []struct {
		name    string
		path    []string
		key     string
		h       Header
		payload int
		ok      bool
	}{
		{"JSON at 16 KiB", []string{"rec", r, "blocks"}, "ep-x", Header{KindBlock, 1, JSON}, 16 << 10, true},
		{"JSON over 16 KiB", []string{"rec", r, "blocks"}, "ep-x", Header{KindBlock, 1, JSON}, 16<<10 + 1, false},
		{"file at 64 KiB", []string{"rec", r, "files"}, string(uidKey(t, testUID)) + "\x01", Header{KindFile, 1, Raw}, 64 << 10, true},
		{"file over 64 KiB", []string{"rec", r, "files"}, string(uidKey(t, testUID)) + "\x01", Header{KindFile, 1, Raw}, 64<<10 + 1, false},
		{"wid of N", []string{"rec", r, "wid"}, "12345678", Header{KindWID, 1, Binary}, 8 * WIDChunk, true},
		{"wid over N", []string{"rec", r, "wid"}, "12345678", Header{KindWID, 1, Binary}, 8*WIDChunk + 8, false},
		{"wid not whole", []string{"rec", r, "wid"}, "12345678", Header{KindWID, 1, Binary}, 12, false},
		{"attempt is a writeID", []string{"rec", r, "attempts"}, k16 + "\x00\x00\x00\x01", Header{KindAttempt, 1, Binary}, 16, true},
		{"attempt of a key's length", []string{"rec", r, "attempts"}, k16 + "\x00\x00\x00\x01", Header{KindAttempt, 1, Binary}, 20, false},
		{"boot short", []string{"boots"}, k16, Header{KindBoot, 1, Binary}, 23, false},
		{"boot long", []string{"boots"}, k16, Header{KindBoot, 1, Binary}, 25, false},
		{"block encoding", []string{"rec", r, "blocks"}, "ep-x", Header{KindBlock, 1, Binary}, 2, false},
		{"intent key", []string{"rec", r, "intents"}, k16[1:], Header{KindIntent, 1, JSON}, 2, false},
		{"marker key", []string{"markers"}, k16, Header{KindMarker, 1, JSON}, 2, false},
		{"abandoned key", []string{"rec", r, "abandoned"}, k16[1:], Header{KindAbandoned, 1, Binary}, 8, false},
		{"wid key", []string{"rec", r, "wid"}, k16, Header{KindWID, 1, Binary}, 8, false},
		{"epoch key", []string{"rec", r, "epochs"}, k16[1:], Header{KindEpoch, 1, JSON}, 2, false},
		{"sync key", []string{"rec", r, "sync"}, k16, Header{KindSync, 1, JSON}, 2, false},
		{"file of an odd UID", []string{"rec", r, "files"}, "\x02x\x01", Header{KindFile, 1, Raw}, 2, false},
		{"archive incarnation", []string{"archive", "7", r}, "gen", Header{KindGen, 1, JSON}, 2, false},
		{"record bucket", []string{"rec", r, "owners"}, k16, Header{KindIntent, 1, JSON}, 2, false},
		{"meta key", []string{"meta"}, "revlogMerged", Header{KindSchema, 1, Binary}, 4, false},
		{"granted odd UID", []string{"claims.granted"}, "\x02x", Header{KindGranted, 1, JSON}, 2, false},
		{"revoked odd UID", []string{"claims.revoked"}, "\x02x", Header{KindRevoked, 1, JSON}, 2, true},
		{"file kind", []string{"rec", r, "files"}, string(uidKey(t, testUID)) + "\x03", Header{KindFile, 1, Raw}, 2, false},
		{"claim epoch", []string{"rec", r, "claimepochs"}, string(uidKey(t, testUID)) + k16, Header{KindClaimEpoch, 1, Binary}, 0, true},
		{"claim epoch with a payload", []string{"rec", r, "claimepochs"}, string(uidKey(t, testUID)) + k16, Header{KindClaimEpoch, 1, Binary}, 1, false},
		{"claim epoch without an epoch", []string{"rec", r, "claimepochs"}, string(uidKey(t, testUID)), Header{KindClaimEpoch, 1, Binary}, 0, false},
		{"claim epoch of an odd UID", []string{"rec", r, "claimepochs"}, "\x02" + k16 + k16, Header{KindClaimEpoch, 1, Binary}, 0, false},
	} {
		path := bs(tc.path...)
		v := Seal(path, []byte(tc.key), tc.h, make([]byte, tc.payload))
		_, _, err := Open(path, []byte(tc.key), v)
		if tc.ok != (err == nil) || !tc.ok && verdict(err) != Unreadable {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestUIDKey(t *testing.T) {
	canonical := uidKey(t, testUID)
	if len(canonical) != 17 || canonical[0] != 0x01 {
		t.Errorf("UIDKey(%s) = %x", testUID, canonical)
	}
	for _, s := range []string{
		strings.ToUpper(testUID),
		strings.ReplaceAll(testUID, "-", ""),
		"{" + testUID + "}",
		"urn:uuid:" + testUID,
		"x", strings.Repeat("é", 64),
	} {
		k := uidKey(t, s)
		if k[0] != 0x02 || string(k[1:]) != s {
			t.Errorf("UIDKey(%q) = %x, want 0x02 and the string", s, k)
		}
		if got, err := UIDFromKey(k); got != s || err != nil {
			t.Errorf("UIDFromKey(%x) = %q, %v", k, got, err)
		}
	}
	for _, s := range []string{"", strings.Repeat("a", 129), "a\x00b", "a\x1fb", "a�b", "a\xffb"} {
		if k, err := UIDKey(s); err == nil {
			t.Errorf("UIDKey(%q) = %x, want an error", s, k)
		}
	}
	if got, err := UIDFromKey(canonical); got != testUID || err != nil {
		t.Errorf("UIDFromKey(%x) = %q, %v", canonical, got, err)
	}
	for _, k := range [][]byte{canonical[:16], append([]byte{0x02}, testUID...), {0x02}, {0x03, 'x'}, nil} {
		if got, err := UIDFromKey(k); err == nil {
			t.Errorf("UIDFromKey(%x) = %q, want an error", k, got)
		}
	}
	if !bytes.Equal(uidKey(t, testUID)[1:], []byte{0x0b, 0x6c, 0x1b, 0x0e, 0x6a, 0x39, 0x4f, 0x5e, 0x9d, 0x6c, 0x2f, 0x1e, 0x8a, 0x7b, 0x4c, 0x3d}) {
		t.Error("UIDKey does not hold the UUID's 16 bytes in order")
	}
}
