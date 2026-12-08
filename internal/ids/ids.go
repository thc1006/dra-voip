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

// Package ids holds the 16-byte IDs of the node's records. Each prints as
// 32 lowercase hex digits and parses only from that form.
package ids

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
)

type (
	// TxnID names a relaxation.
	TxnID [16]byte
	// WriteID is an 8-byte big-endian sequence number and 8 random bytes.
	WriteID [16]byte
	// Nonce is a boot's bootNonce.
	Nonce [16]byte
	// EpochID names a relay epoch.
	EpochID [16]byte
	// EventID names a quarantine event.
	EventID [16]byte
	// DBID names one state database, from its creation on.
	DBID [16]byte
)

func (id TxnID) String() string   { return hex.EncodeToString(id[:]) }
func (id WriteID) String() string { return hex.EncodeToString(id[:]) }
func (id Nonce) String() string   { return hex.EncodeToString(id[:]) }
func (id EpochID) String() string { return hex.EncodeToString(id[:]) }
func (id EventID) String() string { return hex.EncodeToString(id[:]) }
func (id DBID) String() string    { return hex.EncodeToString(id[:]) }

// MarshalText and UnmarshalText use the String form, so an ID is a JSON
// string of 32 lowercase hex digits.
func (id TxnID) MarshalText() ([]byte, error)   { return []byte(id.String()), nil }
func (id WriteID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }
func (id Nonce) MarshalText() ([]byte, error)   { return []byte(id.String()), nil }
func (id EpochID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }
func (id EventID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }
func (id DBID) MarshalText() ([]byte, error)    { return []byte(id.String()), nil }

func (id *TxnID) UnmarshalText(b []byte) (err error)   { *id, err = ParseTxnID(string(b)); return }
func (id *WriteID) UnmarshalText(b []byte) (err error) { *id, err = ParseWriteID(string(b)); return }
func (id *Nonce) UnmarshalText(b []byte) (err error)   { *id, err = ParseNonce(string(b)); return }
func (id *EpochID) UnmarshalText(b []byte) (err error) { *id, err = ParseEpochID(string(b)); return }
func (id *EventID) UnmarshalText(b []byte) (err error) { *id, err = ParseEventID(string(b)); return }
func (id *DBID) UnmarshalText(b []byte) (err error)    { *id, err = ParseDBID(string(b)); return }

// Seq is the sequence number of the write.
func (id WriteID) Seq() uint64 { return binary.BigEndian.Uint64(id[:8]) }

// ParseTxnID and the other Parse functions read what String prints.
func ParseTxnID(s string) (TxnID, error)     { return parse("TxnID", s) }
func ParseWriteID(s string) (WriteID, error) { return parse("WriteID", s) }
func ParseNonce(s string) (Nonce, error)     { return parse("Nonce", s) }
func ParseEpochID(s string) (EpochID, error) { return parse("EpochID", s) }
func ParseEventID(s string) (EventID, error) { return parse("EventID", s) }
func ParseDBID(s string) (DBID, error)       { return parse("DBID", s) }

func parse(kind, s string) ([16]byte, error) {
	var id [16]byte
	// Lowercase only, so that one ID has one spelling.
	ok := len(s) == 32
	for i := 0; ok && i < len(s); i++ {
		c := s[i]
		ok = '0' <= c && c <= '9' || 'a' <= c && c <= 'f'
	}
	if !ok {
		return id, fmt.Errorf("%s %q is not 32 lowercase hex digits", kind, s)
	}
	_, err := hex.Decode(id[:], []byte(s))
	return id, err
}
