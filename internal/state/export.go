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
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"runtime/debug"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

// exportHead is the first line of an export.
type exportHead struct {
	Format   string `json:"format"`
	Version  int    `json:"version"`
	PageSize int    `json:"pageSize"`
	Verify   Report `json:"verify"`
}

// exportLine is a value of an export. Payload is the stored bytes as a
// string, or in hex when Hex is set: always for binary payloads and for
// a crc32c that does not match. Decoded is the decoded JSON payload,
// canonical and not the stored bytes.
type exportLine struct {
	Path           []string `json:"path"` // hex
	Key            string   `json:"key"`  // hex
	Kind           Kind     `json:"kind"`
	PayloadVersion uint16   `json:"payloadVersion"`
	Encoding       Encoding `json:"encoding"`
	CRC32C         bool     `json:"crc32c"`
	SHA256         string   `json:"sha256"`
	Payload        string   `json:"payload"`
	Hex            bool     `json:"hex,omitempty"`
	Decoded        any      `json:"decoded,omitempty"`
	Error          string   `json:"error,omitempty"`
}

// Export writes the state database at path, a copy no node has open, to
// w as JSON Lines: a head with the page size and the report of Verify,
// then each value in bbolt's order, whether or not it opens.
func Export(ctx context.Context, w io.Writer, path, productUUID string) (err error) {
	head := exportHead{Format: "dra-voip-state-export", Version: 1, Verify: Verify(ctx, path, productUUID, 0)}
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("export stopped at a panic: %v", p)
		}
	}()
	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true, Timeout: OpenTimeout, OpenFile: openOwned})
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	head.PageSize = db.Info().PageSize
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(head); err != nil {
		return err
	}
	var walk func(b *bolt.Bucket, path [][]byte) error
	walk = func(b *bolt.Bucket, path [][]byte) error {
		return b.ForEach(func(k, v []byte) error {
			if v == nil {
				return walk(b.Bucket(k), append(path[:len(path):len(path)], k))
			}
			return enc.Encode(exported(path, k, v))
		})
	}
	return db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error { return walk(b, [][]byte{name}) })
	})
}

// exported is the line of the value v at key in the buckets of path.
func exported(path [][]byte, key, v []byte) exportLine {
	l := exportLine{Key: hex.EncodeToString(key)}
	for _, p := range path {
		l.Path = append(l.Path, hex.EncodeToString(p))
	}
	payload := v
	if n := len(v) - EnvelopeLen; n >= 0 && uint64(binary.BigEndian.Uint32(v[8:])) == uint64(n) {
		l.Kind, l.PayloadVersion, l.Encoding = Kind(v[3]), binary.BigEndian.Uint16(v[4:]), Encoding(v[6])
		payload = v[headerLen : headerLen+n]
		l.CRC32C = bytes.Equal(v[headerLen+n:], binary.BigEndian.AppendUint32(nil, checksum(path, key, v[:headerLen+n])))
	}
	sum := sha256.Sum256(payload)
	l.SHA256 = hex.EncodeToString(sum[:])
	l.Payload = string(payload)
	if !l.CRC32C || l.Encoding == Binary || !utf8.Valid(payload) {
		l.Payload, l.Hex = hex.EncodeToString(payload), true
	}
	h, _, err := Open(path, key, v)
	if err != nil {
		l.Error = err.Error()
		return l
	}
	if h.Encoding == JSON {
		d := decoders[h.Kind]()
		if err := openJSON(path, key, v, h.Kind, d); err != nil {
			l.Error = err.Error()
			return l
		}
		l.Decoded = d
	}
	return l
}
