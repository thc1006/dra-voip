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
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

// Boot is the first sighting of one boot of the machine.
type Boot struct {
	Nonce     ids.Nonce
	FirstSeen int64 // Unix ns
}

// putBoot stores the first sighting of bootID, a lowercase UUID; a boot
// already stored keeps its own.
func putBoot(tx *bolt.Tx, bootID string, b Boot) error {
	if err := lowerUUID("boot_id", bootID); err != nil {
		return err
	}
	path, key := bs("boots"), uuid.MustParse(bootID)
	if getValue(tx, path, key[:]) != nil {
		return nil
	}
	payload := binary.BigEndian.AppendUint64(b.Nonce[:], uint64(b.FirstSeen))
	return put(tx, path, key[:], Seal(path, key[:], Header{KindBoot, payloadV1, Binary}, payload))
}

// readBoot returns the first sighting of bootID.
func readBoot(tx *bolt.Tx, bootID string) (Boot, bool, error) {
	u, err := uuid.Parse(bootID)
	if err != nil {
		return Boot{}, false, err
	}
	path := bs("boots")
	v := getValue(tx, path, u[:])
	if v == nil {
		return Boot{}, false, nil
	}
	_, payload, err := Open(path, u[:], v)
	if err != nil {
		return Boot{}, false, err
	}
	b := Boot{Nonce: ids.Nonce(payload[:16]), FirstSeen: int64(binary.BigEndian.Uint64(payload[16:]))}
	return b, true, nil
}

// ClaimBucket is one of the permanent records of Claim UIDs.
type ClaimBucket int

const (
	Granted ClaimBucket = iota
	Revoked
	Retired
)

var claimBuckets = []struct {
	name    string
	kind    Kind
	sources []string
}{
	Granted: {"claims.granted", KindGranted, []string{SourcePrepare}},
	Revoked: {"claims.revoked", KindRevoked, []string{SourceUnprepare, SourceClearHolder}},
	Retired: {"claims.retired", KindRetired, []string{SourceOwners}},
}

// Where a claim entry comes from.
const (
	SourcePrepare     = "Prepare"
	SourceUnprepare   = "Unprepare"
	SourceClearHolder = "clear-holder"
	SourceOwners      = "owners" // an owners entry's retiredClaimUIDs
)

// ClaimEntry is what the node keeps of a Claim UID: the record and block
// it belonged to, when, and where the entry came from. A UID revoked or
// retired without the node knowing it has no record or block.
type ClaimEntry struct {
	Record string `json:"record" max:"79"`
	Block  string `json:"block" max:"27"`
	Time   int64  `json:"time"` // Unix ns
	Source string `json:"source" max:"16"`
}

// The entry of each bucket, with that bucket's rules.
type (
	grantedEntry ClaimEntry
	revokedEntry ClaimEntry
	retiredEntry ClaimEntry
)

func (e *grantedEntry) checkFields() error { return (*ClaimEntry)(e).check(Granted) }
func (e *revokedEntry) checkFields() error { return (*ClaimEntry)(e).check(Revoked) }
func (e *retiredEntry) checkFields() error { return (*ClaimEntry)(e).check(Retired) }

// in returns e as the entry type of bucket.
func (e *ClaimEntry) in(bucket ClaimBucket) any {
	switch bucket {
	case Granted:
		return (*grantedEntry)(e)
	case Revoked:
		return (*revokedEntry)(e)
	}
	return (*retiredEntry)(e)
}

func (e *ClaimEntry) check(bucket ClaimBucket) error {
	switch {
	case !slices.Contains(claimBuckets[bucket].sources, e.Source):
		return fmt.Errorf("source %q in %s", e.Source, claimBuckets[bucket].name)
	case e.Record != "" && !RecordName(e.Record):
		return fmt.Errorf("record %q", e.Record)
	case e.Block != "" && (e.Record == "" || !deviceName.MatchString(e.Block)):
		return fmt.Errorf("block %q of record %q", e.Block, e.Record)
	case bucket == Granted && e.Block == "":
		return errors.New("a grant with no block")
	}
	return nil
}

var (
	deviceName = regexp.MustCompile(`^ep-[0-9a-f]{24}$`)
	realm      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
)

// RecordName reports whether s names an ownership record:
// <realm>.<localIP>. netip takes IPv4 only in canonical dotted decimal.
func RecordName(s string) bool {
	r, ip, ok := strings.Cut(s, ".")
	a, err := netip.ParseAddr(ip)
	return ok && realm.MatchString(r) && err == nil && a.Is4()
}

// addClaim stores e for uid in bucket unless the UID is there already,
// and reports whether it did. Entries are never changed or removed.
func addClaim(tx *bolt.Tx, bucket ClaimBucket, uid string, e ClaimEntry) (bool, error) {
	key, err := UIDKey(uid)
	if err != nil {
		return false, err
	}
	path, b := bs(claimBuckets[bucket].name), claimBuckets[bucket]
	if getValue(tx, path, key) != nil {
		return false, nil
	}
	v, err := sealChecked(path, key, b.kind, e.in(bucket))
	if err != nil {
		return false, err
	}
	return true, put(tx, path, key, v)
}

// readClaim returns the entry of uid in bucket.
func readClaim(tx *bolt.Tx, bucket ClaimBucket, uid string) (ClaimEntry, bool, error) {
	key, err := UIDKey(uid)
	if err != nil {
		return ClaimEntry{}, false, err
	}
	path := bs(claimBuckets[bucket].name)
	v := getValue(tx, path, key)
	if v == nil {
		return ClaimEntry{}, false, nil
	}
	var e ClaimEntry
	err = openJSON(path, key, v, claimBuckets[bucket].kind, e.in(bucket))
	return e, err == nil, err
}

// AddClaim stores e for uid in bucket unless the UID is there already,
// and reports whether it did.
func (l *LocalTx) AddClaim(bucket ClaimBucket, uid string, e ClaimEntry) (bool, error) {
	return addClaim(l.tx, bucket, uid, e)
}

// Claim returns the entry of uid in bucket.
func (l *LocalTx) Claim(bucket ClaimBucket, uid string) (ClaimEntry, bool, error) {
	return readClaim(l.tx, bucket, uid)
}
