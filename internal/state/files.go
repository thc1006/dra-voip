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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/thc1006/dra-voip/internal/ids"
)

// GrantFiles are the bytes of a grant's endpoint.json and CDI spec. They
// are made once, when the grant intent is written, and every later write
// of either file uses these bytes.
type GrantFiles struct {
	Endpoint []byte
	CDI      []byte
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// WriteGrantIntent writes a grant intent and, in the same transaction,
// the bytes of its two files, with their SHA-256 in the intent. Stored
// files of the UID are never written over.
func (l *LocalTx) WriteGrantIntent(r string, txn ids.TxnID, in Intent, f GrantFiles) error {
	uid, err := UIDKey(in.Body.ClaimUID)
	if err != nil || in.Kind != IntentGrant {
		return errors.Join(err, fmt.Errorf("intent %s for %q is not a grant", in.Kind, in.Body.ClaimUID))
	}
	path := bs("rec", r, "files")
	for kind, b := range map[byte][]byte{FileEndpoint: f.Endpoint, FileCDI: f.CDI} {
		key := append(uid[:len(uid):len(uid)], kind)
		if getValue(l.tx, path, key) != nil {
			return fmt.Errorf("files of %s are stored already", in.Body.ClaimUID)
		}
		if err := put(l.tx, path, key, Seal(path, key, Header{KindFile, payloadV1, Raw}, b)); err != nil {
			return err
		}
	}
	in.EndpointSHA256, in.CDISHA256 = sha256Hex(f.Endpoint), sha256Hex(f.CDI)
	return l.writeIntent(r, txn, in)
}

// GrantFilesFor returns the stored files of uid after checking them
// against the SHA-256 recorded for them: the intent's before the grant
// commits, the block's after. Bytes that differ are corrupt and are
// never written back.
func (l *LocalTx) GrantFilesFor(r, uid, endpointSHA256, cdiSHA256 string) (GrantFiles, error) {
	key, err := UIDKey(uid)
	if err != nil {
		return GrantFiles{}, err
	}
	path := bs("rec", r, "files")
	var f GrantFiles
	for _, c := range []struct {
		kind byte
		want string
		dst  *[]byte
	}{{FileEndpoint, endpointSHA256, &f.Endpoint}, {FileCDI, cdiSHA256, &f.CDI}} {
		k := append(key[:len(key):len(key)], c.kind)
		_, payload, err := Open(path, k, getValue(l.tx, path, k))
		if err != nil {
			return GrantFiles{}, err
		}
		if got := sha256Hex(payload); got != c.want {
			return GrantFiles{}, &ValueError{Corrupt, append(path, k), fmt.Sprintf("SHA-256 %s, recorded %s", got, c.want)}
		}
		*c.dst = append([]byte(nil), payload...)
	}
	return f, nil
}

// CommitGrantFiles is the files' part of committing grant txn to
// Prepared: it rereads both files, checks them against the intent, and
// writes their SHA-256 and cdiID into block. The caller's transaction
// must not commit if it fails.
func (l *LocalTx) CommitGrantFiles(r string, txn ids.TxnID, block, cdiID string) error {
	in, ok, err := l.Intent(r, txn)
	if err != nil {
		return err
	}
	if !ok || in.Kind != IntentGrant {
		return fmt.Errorf("no grant intent %v in %s", txn, r)
	}
	if _, err := l.GrantFilesFor(r, in.Body.ClaimUID, in.EndpointSHA256, in.CDISHA256); err != nil {
		return err
	}
	return l.ChangeBlock(r, block, func(b *BlockRecord) error {
		b.EndpointSHA256, b.CDISHA256, b.CDIID = in.EndpointSHA256, in.CDISHA256, cdiID
		return nil
	})
}

// DeleteGrantFiles removes the stored files of uid when the UID has no
// holder, no authorized epoch that has not ended, and no grant intent
// that was not abandoned, the rule for orphaned files too. It reports
// whether it removed them.
func (l *LocalTx) DeleteGrantFiles(r, uid string) (bool, error) {
	key, err := UIDKey(uid)
	if err != nil {
		return false, err
	}
	inUse := false
	check := func(bucket string, f func(k, v []byte) (bool, error)) error {
		path := bs("rec", r, bucket)
		b := bucketAt(l.tx, path)
		if b == nil || inUse {
			return nil
		}
		return b.ForEach(func(k, v []byte) (err error) {
			if !inUse {
				inUse, err = f(k, v)
			}
			return err
		})
	}
	err = errors.Join(
		check("blocks", func(k, v []byte) (bool, error) {
			var b BlockRecord
			err := openJSON(bs("rec", r, "blocks"), k, v, KindBlock, &b)
			return b.ClaimUID == uid, err
		}),
		check("epochs", func(k, v []byte) (bool, error) {
			var e Epoch
			err := openJSON(bs("rec", r, "epochs"), k, v, KindEpoch, &e)
			return e.ClaimUID == uid && e.End == "", err
		}),
		check("intents", func(k, v []byte) (bool, error) {
			var in Intent
			err := openJSON(bs("rec", r, "intents"), k, v, KindIntent, &in)
			if err != nil || in.Kind != IntentGrant || in.Body.ClaimUID != uid {
				return false, err
			}
			abandoned, err := l.Abandoned(r, ids.TxnID(k))
			return !abandoned, err
		}),
	)
	if err != nil || inUse {
		return false, err
	}
	path := bs("rec", r, "files")
	for _, kind := range []byte{FileEndpoint, FileCDI} {
		if err := del(l.tx, path, append(key[:len(key):len(key)], kind)); err != nil {
			return false, err
		}
	}
	return true, nil
}
