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
	"fmt"
	"log/slog"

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
	if in.Kind != IntentGrant {
		return fmt.Errorf("intent %s is not a grant", in.Kind)
	}
	uid, err := UIDKey(in.Body.ClaimUID)
	if err != nil {
		return err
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
// commits, the block's after. Bytes that differ are corrupt: it returns
// none of them and logs a warning.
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
		v := getValue(l.tx, path, k)
		if v == nil {
			return GrantFiles{}, &ValueError{Corrupt, append(path, k), "no stored file"}
		}
		_, payload, err := Open(path, k, v)
		if err != nil {
			return GrantFiles{}, err
		}
		if got := sha256Hex(payload); got != c.want {
			err := &ValueError{Corrupt, append(path, k), fmt.Sprintf("SHA-256 %s, recorded %s", got, c.want)}
			slog.Warn("stored grant file differs from its recorded SHA-256, not writing it", "claimUID", uid, "err", err)
			return GrantFiles{}, err
		}
		*c.dst = append([]byte(nil), payload...)
	}
	return f, nil
}

// CommitGrantFiles is the files' part of committing grant txn to
// Prepared: it rereads both stored files and checks them, and the files
// read back from disk, against the intent, then writes their SHA-256 and
// cdiID into the intent's block. The caller's transaction must not commit
// if it fails.
func (l *LocalTx) CommitGrantFiles(r string, txn ids.TxnID, cdiID string, readBack GrantFiles) error {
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
	if sha256Hex(readBack.Endpoint) != in.EndpointSHA256 || sha256Hex(readBack.CDI) != in.CDISHA256 {
		return fmt.Errorf("files of %s read back differ from the stored ones", in.Body.ClaimUID)
	}
	return l.ChangeBlock(r, in.Body.Block, func(b *BlockRecord) error {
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
	inUse, err := l.uidInUse(r, uid)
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

// uidInUse reports whether uid holds a block of record r, or has an
// epoch that has not ended or a grant intent that was not abandoned.
func (l *LocalTx) uidInUse(r, uid string) (bool, error) {
	if b := bucketAt(l.tx, bs("rec", r, "blocks")); b != nil {
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var blk BlockRecord
			if err := openJSON(bs("rec", r, "blocks"), k, v, KindBlock, &blk); err != nil || blk.ClaimUID == uid {
				return err == nil, err
			}
		}
	}
	if b := bucketAt(l.tx, bs("rec", r, "epochs")); b != nil {
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var e Epoch
			if err := openJSON(bs("rec", r, "epochs"), k, v, KindEpoch, &e); err != nil || e.ClaimUID == uid && e.End == "" {
				return err == nil, err
			}
		}
	}
	if b := bucketAt(l.tx, bs("rec", r, "intents")); b != nil {
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var in Intent
			if err := openJSON(bs("rec", r, "intents"), k, v, KindIntent, &in); err != nil {
				return false, err
			}
			if in.Kind != IntentGrant || in.Body.ClaimUID != uid {
				continue
			}
			if abandoned, err := l.Abandoned(r, ids.TxnID(k)); err != nil || !abandoned {
				return err == nil, err
			}
		}
	}
	return false, nil
}
