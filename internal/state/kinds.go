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
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Record kinds. 0x20 to 0x22 are reserved: never used and never reused.
const (
	KindSchema          Kind = 0x01
	KindProductUUID     Kind = 0x02
	KindMarker          Kind = 0x03
	KindCounts          Kind = 0x04
	KindBoot            Kind = 0x05
	KindGranted         Kind = 0x06
	KindRevoked         Kind = 0x07
	KindRetired         Kind = 0x08
	KindDBID            Kind = 0x09
	KindWriterMaxSchema Kind = 0x0A
	KindGen             Kind = 0x10
	KindBlock           Kind = 0x11
	KindIntent          Kind = 0x12
	KindAbandoned       Kind = 0x13
	KindWID             Kind = 0x14
	KindEpoch           Kind = 0x15
	KindEvent           Kind = 0x16
	KindSync            Kind = 0x17
	KindFile            Kind = 0x18
	KindAttempt         Kind = 0x19
	KindClaimEpoch      Kind = 0x1A
)

// WIDChunk is N, the most writeIDs in one wid value.
const WIDChunk = 504

// size is the exact payload size of a binary kind and the limit of the
// others; a wid payload is whole writeIDs.
var kinds = map[Kind]struct {
	enc  Encoding
	size int
}{
	KindSchema: {Binary, 4}, KindProductUUID: {JSON, 16 << 10}, KindMarker: {JSON, 16 << 10},
	KindCounts: {JSON, 16 << 10}, KindBoot: {Binary, 24}, KindGranted: {JSON, 16 << 10},
	KindRevoked: {JSON, 16 << 10}, KindRetired: {JSON, 16 << 10}, KindDBID: {Binary, 16},
	KindWriterMaxSchema: {Binary, 4}, KindGen: {JSON, 16 << 10}, KindBlock: {JSON, 16 << 10},
	KindIntent: {JSON, 16 << 10}, KindAbandoned: {Binary, 8}, KindWID: {Binary, 8 * WIDChunk},
	KindEpoch: {JSON, 16 << 10}, KindEvent: {JSON, 16 << 10}, KindSync: {JSON, 16 << 10},
	KindFile: {Raw, 64 << 10}, KindAttempt: {Binary, 16}, KindClaimEpoch: {Binary, 0},
}

// metaKinds are the keys of meta in every supported schema.
var metaKinds = map[string]Kind{
	"schema": KindSchema, "dbID": KindDBID, "productUUID": KindProductUUID,
	"counts": KindCounts, "writerMaxSchema": KindWriterMaxSchema,
}

// checkKind says why a value of h with an n-byte payload may not be at key
// in the buckets of path.
func checkKind(path [][]byte, key []byte, h Header, n int) error {
	want, err := expect(path, key)
	if err != nil {
		return err
	}
	k := kinds[want]
	switch {
	case h.Kind != want:
		return fmt.Errorf("kind %#x where %#x belongs", h.Kind, want)
	case h.Encoding != k.enc:
		return fmt.Errorf("encoding %#x for kind %#x", h.Encoding, want)
	case want == KindWID && n%8 != 0, k.enc == Binary && want != KindWID && n != k.size, n > k.size:
		return fmt.Errorf("%d-byte payload for kind %#x", n, want)
	}
	return nil
}

// expect returns the kind the format puts at key in the buckets of path.
// archive/<incarnation>/<record> holds what rec/<record> holds.
func expect(path [][]byte, key []byte) (Kind, error) {
	if len(path) >= 3 && string(path[0]) == "archive" {
		if len(path[1]) != 8 {
			return 0, fmt.Errorf("%d-byte incarnation", len(path[1]))
		}
		path = append([][]byte{[]byte("rec")}, path[2:]...)
	}
	if len(path) >= 2 && string(path[0]) == "rec" && !RecordName(string(path[1])) {
		return 0, fmt.Errorf("record name %q", path[1])
	}
	switch {
	case len(path) == 2 && string(path[0]) == "rec" && string(key) == "gen":
		return KindGen, nil
	case len(path) == 3 && string(path[0]) == "rec":
		return recordKind(string(path[2]), key)
	case len(path) != 1:
	case string(path[0]) == "meta":
		if k, ok := metaKinds[string(key)]; ok {
			return k, nil
		}
	case string(path[0]) == "markers":
		return KindMarker, keyLen(key, 8)
	case string(path[0]) == "boots":
		return KindBoot, keyLen(key, 16)
	case string(path[0]) == "claims.granted":
		return KindGranted, grantedKey(key)
	case string(path[0]) == "claims.revoked":
		_, err := UIDFromKey(key)
		return KindRevoked, err
	case string(path[0]) == "claims.retired":
		_, err := UIDFromKey(key)
		return KindRetired, err
	}
	return 0, errors.New("no value belongs here")
}

func recordKind(bucket string, key []byte) (Kind, error) {
	switch bucket {
	case "blocks":
		return KindBlock, nil
	case "intents":
		return KindIntent, keyLen(key, 16)
	case "attempts":
		return KindAttempt, keyLen(key, 20)
	case "abandoned":
		return KindAbandoned, keyLen(key, 16)
	case "wid":
		return KindWID, keyLen(key, 8)
	case "epochs":
		return KindEpoch, keyLen(key, 16)
	case "events":
		return KindEvent, keyLen(key, 16)
	case "sync":
		return KindSync, keyLen(key, 8)
	case "files":
		if len(key) < 1 || key[len(key)-1] != FileEndpoint && key[len(key)-1] != FileCDI {
			return KindFile, fmt.Errorf("file key %x", key)
		}
		return KindFile, grantedKey(key[:len(key)-1])
	case "claimepochs":
		// The claim's UID key, then the epoch.
		if err := keyLen(key, 17+16); err != nil {
			return KindClaimEpoch, err
		}
		return KindClaimEpoch, grantedKey(key[:17])
	}
	return 0, fmt.Errorf("no bucket %q in a record", bucket)
}

// File kinds, the last byte of a files key.
const (
	FileEndpoint byte = 0x01 // endpoint.json
	FileCDI      byte = 0x02 // the CDI spec
)

func keyLen(key []byte, n int) error {
	if len(key) != n {
		return fmt.Errorf("%d-byte key, want %d", len(key), n)
	}
	return nil
}

// grantedKey checks the key of a granted UID: only the canonical form is
// ever granted.
func grantedKey(key []byte) error {
	if len(key) != 17 || key[0] != 0x01 {
		return fmt.Errorf("granted UID key %x", key)
	}
	return nil
}

// UIDKey is the key of a Claim UID: 0x01 and 16 bytes when uuid.Parse and
// String agree on the UID, which is then lowercase canonical; otherwise
// 0x02 and the UID itself. Either way the key gives back the same string.
func UIDKey(uid string) ([]byte, error) {
	if u, err := uuid.Parse(uid); err == nil && u.String() == uid {
		return append([]byte{0x01}, u[:]...), nil
	}
	if err := oddUID(uid); err != nil {
		return nil, err
	}
	return append([]byte{0x02}, uid...), nil
}

// UIDFromKey returns the UID of a key from UIDKey.
func UIDFromKey(key []byte) (string, error) {
	switch {
	case len(key) == 17 && key[0] == 0x01:
		return uuid.UUID(key[1:]).String(), nil
	case len(key) > 0 && key[0] == 0x02:
		uid := string(key[1:])
		if u, err := uuid.Parse(uid); err == nil && u.String() == uid {
			return "", fmt.Errorf("canonical UID %s under 0x02", uid)
		}
		return uid, oddUID(uid)
	}
	return "", fmt.Errorf("UID key %x", key)
}

// oddUID checks a UID that is not canonical: valid UTF-8 of 1 to 128
// bytes with no C0 control and no U+FFFD.
func oddUID(uid string) error {
	if len(uid) < 1 || len(uid) > 128 || !utf8.ValidString(uid) {
		return fmt.Errorf("UID %q is not 1 to 128 bytes of UTF-8", uid)
	}
	for _, r := range uid {
		if r < 0x20 || r == utf8.RuneError {
			return fmt.Errorf("UID %q holds %U", uid, r)
		}
	}
	return nil
}
