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
	"strings"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

// Meta is what the meta bucket holds besides the counts.
type Meta struct {
	Schema          uint32
	DBID            ids.DBID
	ProductUUID     string
	WriterMaxSchema uint32
}

type productUUID struct {
	ProductUUID string `json:"productUUID" max:"36"`
}

func (p *productUUID) checkFields() error { return lowerUUID("productUUID", p.ProductUUID) }

// lowerUUID checks a UUID the node reads from the kernel: lowercase
// canonical, as hostcheck returns it.
func lowerUUID(field, s string) error {
	if u, err := uuid.Parse(s); err != nil || u.String() != s {
		return fmt.Errorf("%s %q is not a lowercase UUID", field, s)
	}
	return nil
}

// Marker records one archived database.
type Marker struct {
	Path   string   `json:"path" max:"4096"`
	SHA256 string   `json:"sha256" max:"64"` // "unreadable" when reading stopped at ReadTo
	ReadTo uint64   `json:"readTo"`
	Size   uint64   `json:"size"`
	Reason string   `json:"reason" max:"256"`
	BootID string   `json:"bootID" max:"36"`
	Time   int64    `json:"time"`
	DBID   ids.DBID `json:"dbID"`
	Inode  uint64   `json:"inode"`
	FSID   [2]int32 `json:"fsid"` // statfs f_fsid, for forensics only
}

func (m *Marker) checkFields() error {
	if m.SHA256 == "unreadable" {
		if m.ReadTo >= m.Size {
			return fmt.Errorf("unreadable after all %d bytes", m.Size)
		}
	} else if m.ReadTo != m.Size || !hex64(m.SHA256) {
		return fmt.Errorf("sha256 %q after %d of %d bytes", m.SHA256, m.ReadTo, m.Size)
	}
	if err := lowerUUID("bootID", m.BootID); err != nil {
		return err
	}
	if m.Path == "" || m.Reason == "" {
		return errors.New("no path or reason")
	}
	return nil
}

func hex64(s string) bool { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }

// putMeta writes the meta bucket's keys, and empty counts when there are
// none yet.
func putMeta(tx *bolt.Tx, m Meta) error {
	b, err := tx.CreateBucketIfNotExists(metaPath[0])
	if err != nil {
		return err
	}
	pu, err := sealChecked(metaPath, []byte("productUUID"), KindProductUUID, &productUUID{m.ProductUUID})
	if err != nil {
		return err
	}
	for key, v := range map[string][]byte{
		"schema":          Seal(metaPath, []byte("schema"), Header{KindSchema, payloadV1, Binary}, binary.BigEndian.AppendUint32(nil, m.Schema)),
		"dbID":            Seal(metaPath, []byte("dbID"), Header{KindDBID, payloadV1, Binary}, m.DBID[:]),
		"writerMaxSchema": Seal(metaPath, []byte("writerMaxSchema"), Header{KindWriterMaxSchema, payloadV1, Binary}, binary.BigEndian.AppendUint32(nil, m.WriterMaxSchema)),
		"productUUID":     pu,
	} {
		if err := b.Put([]byte(key), v); err != nil {
			return err
		}
	}
	if b.Get([]byte("counts")) != nil {
		return nil
	}
	return putCounts(tx, Counts{})
}

// readMeta reads the meta bucket's keys besides the counts.
func readMeta(tx *bolt.Tx) (Meta, error) {
	var m Meta
	schema, err := readMetaBinary(tx, "schema")
	if err != nil {
		return Meta{}, err
	}
	m.Schema = binary.BigEndian.Uint32(schema)
	dbID, err := readMetaBinary(tx, "dbID")
	if err != nil {
		return Meta{}, err
	}
	m.DBID = ids.DBID(dbID)
	writerMax, err := readMetaBinary(tx, "writerMaxSchema")
	if err != nil {
		return Meta{}, err
	}
	m.WriterMaxSchema = binary.BigEndian.Uint32(writerMax)
	var pu productUUID
	k := []byte("productUUID")
	err = openJSON(metaPath, k, getValue(tx, metaPath, k), KindProductUUID, &pu)
	m.ProductUUID = pu.ProductUUID
	return m, err
}

// readMetaBinary opens a binary meta value; its kind fixes its length.
func readMetaBinary(tx *bolt.Tx, key string) ([]byte, error) {
	_, payload, err := Open(metaPath, []byte(key), getValue(tx, metaPath, []byte(key)))
	return payload, err
}

// Marker returns the newest marker, of the database this one replaced.
func (l *LocalTx) Marker() (Marker, bool, error) {
	var m Marker
	k, v := l.tx.Bucket([]byte("markers")).Cursor().Last()
	if k == nil {
		return m, false, nil
	}
	return m, true, openJSON(bs("markers"), k, v, KindMarker, &m)
}

// putMarker adds a marker under the next sequence number.
func putMarker(tx *bolt.Tx, m Marker) (uint64, error) {
	var seq uint64 = 1
	if b := bucketAt(tx, bs("markers")); b != nil {
		if k, _ := b.Cursor().Last(); k != nil {
			seq = binary.BigEndian.Uint64(k) + 1
		}
	}
	return seq, putJSON(tx, bs("markers"), binary.BigEndian.AppendUint64(nil, seq), KindMarker, &m)
}
