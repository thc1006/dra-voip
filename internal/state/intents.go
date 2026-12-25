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
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Kinds of relaxation intents.
const (
	IntentInit      = "init"      // reconcile rows 6 and 7
	IntentGrant     = "grant"     // Prepare
	IntentAuthorize = "authorize" // AuthorizeStart
	IntentRelax     = "relax"     // any other relaxation
)

// IntentKinds are the kinds an intent can have.
var IntentKinds = []string{IntentInit, IntentGrant, IntentAuthorize, IntentRelax}

// How far an intent's CAS got.
const (
	IntentWritten   = "Written"   // not sent
	IntentSent      = "Sent"      // sent, outcome unknown
	IntentConfirmed = "Confirmed" // took effect, not yet committed here
)

// IntentBody is what a relaxation changes: the block, its next state,
// holder and epoch, and the caller an authorization is for.
type IntentBody struct {
	Block        string      `json:"block" max:"27"`
	ToState      string      `json:"toState" max:"16"`
	ClaimUID     string      `json:"claimUID" max:"36"`
	PodUID       string      `json:"podUID" max:"36"`
	Epoch        ids.EpochID `json:"epoch"`
	CallerPID    uint32      `json:"callerPID"`
	CallerStart  uint64      `json:"callerStart"` // start time in clock ticks after boot
	CallerBootID string      `json:"callerBootID" max:"36"`
	Proto        uint8       `json:"proto" added:"true"` // the relay protocol of an AuthorizeStart
}

// Intent is a relaxation written before its CAS. Its attempts are counted
// here; their writeIDs are in attempts. A grant keeps the SHA-256 of the
// two files stored for it.
type Intent struct {
	Kind           string     `json:"kind" max:"16"`
	TargetGen      uint64     `json:"targetGen"`
	Body           IntentBody `json:"body"`
	BaseRV         string     `json:"baseRV" max:"64"`
	Witness        ids.Nonce  `json:"witness"`
	Attempts       uint32     `json:"attempts"`
	State          string     `json:"state" max:"16"`
	EndpointSHA256 string     `json:"endpointSHA256" max:"64"`
	CDISHA256      string     `json:"cdiSHA256" max:"64"`
}

func (in *Intent) checkFields() error {
	b := in.Body
	switch {
	case !slices.Contains(IntentKinds, in.Kind):
		return fmt.Errorf("intent kind %q", in.Kind)
	case !slices.Contains([]string{IntentWritten, IntentSent, IntentConfirmed}, in.State):
		return fmt.Errorf("intent state %q", in.State)
	case in.Kind == IntentGrant && (!hex64(in.EndpointSHA256) || !hex64(in.CDISHA256)),
		in.Kind != IntentGrant && (in.EndpointSHA256 != "" || in.CDISHA256 != ""):
		return errors.New("only a grant has its two files' SHA-256")
	case in.Kind == IntentGrant && b.ClaimUID == "":
		return errors.New("a grant with no holder")
	case in.Kind == IntentInit && (b.Block != "" || b.ToState != ""):
		return errors.New("an init intent names a block")
	case in.Kind != IntentInit && (b.Block == "" || b.ToState == ""):
		return fmt.Errorf("a %s intent names no block or state", in.Kind)
	case b.Block != "" && !endpoint.IsDeviceName(b.Block), b.ToState != "" && !slices.Contains(BlockStates, b.ToState):
		return fmt.Errorf("block %q to %q", b.Block, b.ToState)
	}
	for field, s := range map[string]string{"claimUID": b.ClaimUID, "podUID": b.PodUID, "callerBootID": b.CallerBootID} {
		if s != "" {
			if err := lowerUUID(field, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// Change is one tightening of a block, written here before it is synced.
type Change struct {
	Block    string `json:"block" max:"27"`
	ToState  string `json:"toState" max:"16"`
	ClaimUID string `json:"claimUID" max:"36"`
	Reason   string `json:"reason" max:"64"`
}

func intentPath(r string) [][]byte { return bs("rec", r, "intents") }

// WriteIntent stores a new intent under txn, which must be new and not
// abandoned. A grant goes through WriteGrantIntent, with its files.
func (l *LocalTx) WriteIntent(r string, txn ids.TxnID, in Intent) error {
	if in.Kind == IntentGrant {
		return fmt.Errorf("grant intent %v without its files", txn)
	}
	return l.writeIntent(r, txn, in)
}

func (l *LocalTx) writeIntent(r string, txn ids.TxnID, in Intent) error {
	used := getValue(l.tx, intentPath(r), txn[:]) != nil || getValue(l.tx, bs("rec", r, "abandoned"), txn[:]) != nil
	if b := bucketAt(l.tx, bs("rec", r, "attempts")); b != nil {
		k, _ := b.Cursor().Seek(txn[:])
		used = used || bytes.HasPrefix(k, txn[:])
	}
	if used {
		return fmt.Errorf("txnID %v is in use", txn)
	}
	in.Attempts = 0
	return putJSON(l.tx, intentPath(r), txn[:], KindIntent, &in)
}

// Intent reads the intent of txn.
func (l *LocalTx) Intent(r string, txn ids.TxnID) (Intent, bool, error) {
	var in Intent
	ok, err := getJSON(l.tx, intentPath(r), txn[:], KindIntent, &in)
	return in, ok, err
}

// TxnIntent is an intent with its txnID.
type TxnIntent struct {
	TxnID ids.TxnID
	Intent
}

// Intents returns every intent of record r not yet committed, abandoned
// ones too, in txnID order. A value that does not open or decode fails the
// whole list.
func (l *LocalTx) Intents(r string) ([]TxnIntent, error) {
	b := bucketAt(l.tx, intentPath(r))
	if b == nil {
		return nil, nil
	}
	var out []TxnIntent
	c := b.Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var in Intent
		if err := openJSON(intentPath(r), k, v, KindIntent, &in); err != nil {
			return nil, err
		}
		out = append(out, TxnIntent{ids.TxnID(k), in})
	}
	return out, nil
}

// ChangeIntent reads the intent of txn, lets f change it, and writes it.
// Its kind, attempt count and files stay.
func (l *LocalTx) ChangeIntent(r string, txn ids.TxnID, f func(*Intent) error) error {
	in, ok, err := l.Intent(r, txn)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no intent %v in %s", txn, r)
	}
	kept := in
	if err := f(&in); err != nil {
		return err
	}
	in.Kind, in.Attempts, in.EndpointSHA256, in.CDISHA256 = kept.Kind, kept.Attempts, kept.EndpointSHA256, kept.CDISHA256
	return putJSON(l.tx, intentPath(r), txn[:], KindIntent, &in)
}

// AddAttempt records the writeID of the next attempt of txn and counts it
// in the intent. It returns the attempt's number, from 1.
func (l *LocalTx) AddAttempt(r string, txn ids.TxnID, w ids.WriteID) (uint32, error) {
	in, ok, err := l.Intent(r, txn)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("no intent %v in %s", txn, r)
	}
	in.Attempts++
	path, key := bs("rec", r, "attempts"), binary.BigEndian.AppendUint32(txn[:], in.Attempts)
	if getValue(l.tx, path, key) != nil {
		return 0, fmt.Errorf("attempt %d of %v is stored already", in.Attempts, txn)
	}
	if err := put(l.tx, path, key, Seal(path, key, Header{KindAttempt, payloadV1, Binary}, w[:])); err != nil {
		return 0, err
	}
	return in.Attempts, putJSON(l.tx, intentPath(r), txn[:], KindIntent, &in)
}

// Attempts returns the writeIDs of the attempts of txn, in order.
func (l *LocalTx) Attempts(r string, txn ids.TxnID) ([]ids.WriteID, error) {
	var ws []ids.WriteID
	path := bs("rec", r, "attempts")
	b := bucketAt(l.tx, path)
	if b == nil {
		return nil, nil
	}
	c := b.Cursor()
	for k, v := c.Seek(txn[:]); len(k) == 20 && ids.TxnID(k[:16]) == txn; k, v = c.Next() {
		_, payload, err := Open(path, k, v)
		if err != nil {
			return nil, err
		}
		ws = append(ws, ids.WriteID(payload))
	}
	return ws, nil
}

// Abandon records txn as abandoned at Unix ns at. The intent itself stays
// until it is deleted.
func (l *LocalTx) Abandon(r string, txn ids.TxnID, at int64) error {
	path := bs("rec", r, "abandoned")
	if getValue(l.tx, path, txn[:]) != nil {
		return nil
	}
	return put(l.tx, path, txn[:], Seal(path, txn[:], Header{KindAbandoned, payloadV1, Binary}, binary.BigEndian.AppendUint64(nil, uint64(at))))
}

// Abandoned reports whether txn was abandoned.
func (l *LocalTx) Abandoned(r string, txn ids.TxnID) (bool, error) {
	path := bs("rec", r, "abandoned")
	v := getValue(l.tx, path, txn[:])
	if v == nil {
		return false, nil
	}
	_, _, err := Open(path, txn[:], v)
	return err == nil, err
}

// DeleteIntent removes the intent of txn once it is committed. Its
// attempts and any abandonment stay.
func (l *LocalTx) DeleteIntent(r string, txn ids.TxnID) error {
	return del(l.tx, intentPath(r), txn[:])
}
